#!/usr/bin/env python3
"""Read-only operational stall and scheduler backlog monitor."""

import argparse
from datetime import datetime, timezone
import json
import os
import re
import shlex
import subprocess
import sys
import time
from urllib.parse import unquote, urlsplit


SCHEMA_PATTERN = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*$")
FAILURE_MESSAGES = {"job failed", "job panic recovered"}
# Exact libpq parameter/environment pairs reported by PostgreSQL 17's
# PQconndefaults(). URI-only options without an environment variable are not
# translated through invented variables that libpq would silently ignore.
PG_QUERY_PARAMETERS = {
    "host": "PGHOST",
    "hostaddr": "PGHOSTADDR",
    "port": "PGPORT",
    "dbname": "PGDATABASE",
    "user": "PGUSER",
    "password": "PGPASSWORD",
    "connect_timeout": "PGCONNECT_TIMEOUT",
    "client_encoding": "PGCLIENTENCODING",
    "options": "PGOPTIONS",
    "application_name": "PGAPPNAME",
    "channel_binding": "PGCHANNELBINDING",
    "gssdelegation": "PGGSSDELEGATION",
    "gssencmode": "PGGSSENCMODE",
    "gsslib": "PGGSSLIB",
    "krbsrvname": "PGKRBSRVNAME",
    "passfile": "PGPASSFILE",
    "service": "PGSERVICE",
    "sslmode": "PGSSLMODE",
    "sslnegotiation": "PGSSLNEGOTIATION",
    "sslcompression": "PGSSLCOMPRESSION",
    "sslrootcert": "PGSSLROOTCERT",
    "sslcert": "PGSSLCERT",
    "sslkey": "PGSSLKEY",
    "sslcertmode": "PGSSLCERTMODE",
    "sslcrl": "PGSSLCRL",
    "sslcrldir": "PGSSLCRLDIR",
    "sslsni": "PGSSLSNI",
    "ssl_min_protocol_version": "PGSSLMINPROTOCOLVERSION",
    "ssl_max_protocol_version": "PGSSLMAXPROTOCOLVERSION",
    "target_session_attrs": "PGTARGETSESSIONATTRS",
    "require_auth": "PGREQUIREAUTH",
    "requirepeer": "PGREQUIREPEER",
    "requiressl": "PGREQUIRESSL",
    "load_balance_hosts": "PGLOADBALANCEHOSTS",
}


def parse_uri_query(query: str) -> list[tuple[str, str]]:
    """Parse libpq URI query parameters without form-style plus decoding."""
    parameters = []
    for field in query.split("&"):
        if not field:
            continue
        raw_name, _, raw_value = field.partition("=")
        name = unquote(raw_name).lower()
        value = unquote(raw_value)
        if "\x00" in name or "\x00" in value:
            raise ValueError("NUL in URI query parameter")
        parameters.append((name, value))
    return parameters


def validate_schema(value: str) -> str:
    if not SCHEMA_PATTERN.fullmatch(value):
        raise argparse.ArgumentTypeError("schema must match [A-Za-z_][A-Za-z0-9_]*")
    return value


def positive_seconds(value: str) -> int:
    try:
        seconds = int(value)
    except ValueError as exc:
        raise argparse.ArgumentTypeError("must be a positive integer") from exc
    if seconds <= 0:
        raise argparse.ArgumentTypeError("must be a positive integer")
    return seconds


def build_queries(args: argparse.Namespace) -> list[tuple[str, str]]:
    deposit = validate_schema(args.schema_deposit)
    game = validate_schema(args.schema_game)
    notify = validate_schema(args.schema_notify)
    recon = validate_schema(args.schema_recon)
    tenant_filter = "(:'tenant_id' = '' OR tenant_id = :'tenant_id')"
    checks = [
        (
            "deposit_paid",
            f"SELECT 'deposit_paid', count(*), COALESCE(floor(extract(epoch FROM (now() - max(COALESCE(paid_at, created_at))))), 0)::bigint "
            f"FROM {deposit}.deposit_orders WHERE status = 3 "
            f"AND COALESCE(paid_at, created_at) < now() - interval '{args.deposit_paid_max_age} seconds' "
            f"AND {tenant_filter}",
        ),
        (
            "bet_accepted",
            "SELECT 'bet_accepted', count(*), COALESCE(floor(extract(epoch FROM (now() - max(placed_at)))), 0)::bigint "
            f"FROM {game}.bets WHERE status = 2 AND placed_at < now() - interval '{args.bet_accepted_max_age} seconds' "
            f"AND {tenant_filter}",
        ),
        (
            "notify_pending",
            "SELECT 'notify_pending', count(*), COALESCE(floor(extract(epoch FROM (now() - max(created_at)))), 0)::bigint "
            f"FROM {notify}.event_outbox WHERE status = 'pending' AND next_retry_at <= now() "
            f"AND created_at < now() - interval '{args.notify_backlog_max_age} seconds' AND {tenant_filter}",
        ),
        (
            "notify_processing_expired",
            "SELECT 'notify_processing_expired', count(*), COALESCE(floor(extract(epoch FROM (now() - max(created_at)))), 0)::bigint "
            f"FROM {notify}.event_outbox WHERE status = 'processing' AND locked_until < now() AND {tenant_filter}",
        ),
        (
            "notify_dead",
            "SELECT 'notify_dead', count(*), COALESCE(floor(extract(epoch FROM (now() - max(created_at)))), 0)::bigint "
            f"FROM {notify}.event_outbox WHERE status = 'dead' AND {tenant_filter}",
        ),
        (
            "recon_entry_open",
            "SELECT 'recon_entry_open', count(*), COALESCE(floor(extract(epoch FROM (now() - max(created_at)))), 0)::bigint "
            f"FROM {recon}.recon_entries WHERE closed_at IS NULL AND match_result <> 'matched' "
            f"AND created_at < now() - interval '{args.recon_open_max_age} seconds' AND {tenant_filter}",
        ),
        (
            "recon_integrity_open",
            "SELECT 'recon_integrity_open', count(*), COALESCE(floor(extract(epoch FROM (now() - max(created_at)))), 0)::bigint "
            f"FROM {recon}.recon_integrity_findings WHERE status = 1 "
            f"AND created_at < now() - interval '{args.recon_open_max_age} seconds' AND {tenant_filter}",
        ),
    ]
    query = " UNION ALL ".join(statement for _, statement in checks) + ";"
    return [("stalls", query)]


def run_psql(query: str, tenant: str) -> list[tuple[str, int, float]]:
    dsn = os.environ.get("DATABASE_URL")
    if not dsn:
        raise RuntimeError("DATABASE_URL is required")
    statement = query.strip()
    if not statement or statement.split(None, 1)[0].upper() not in {"SELECT", "WITH"} or ";" in statement[:-1]:
        raise RuntimeError("only a single SELECT query is allowed")
    environment = os.environ.copy()
    try:
        connection = urlsplit(dsn)
        host = unquote(connection.hostname) if connection.hostname else ""
        username = unquote(connection.username) if connection.username is not None else None
        password = unquote(connection.password) if connection.password is not None else None
        database = unquote(connection.path.strip("/"))
        port = connection.port
        query_parameters = parse_uri_query(connection.query)
        components = [host, database, unquote(connection.fragment)]
        components.extend(value for value in (username, password) if value is not None)
        components.extend(value for pair in query_parameters for value in pair)
        if connection.scheme not in {"postgres", "postgresql"} or not host or not database or any(
            "\x00" in component for component in components
        ):
            raise ValueError
    except ValueError:
        raise RuntimeError("DATABASE_URL must be a valid PostgreSQL URI") from None
    uri_options = {}
    for name, value in query_parameters:
        if not SCHEMA_PATTERN.fullmatch(name) or name not in PG_QUERY_PARAMETERS:
            raise RuntimeError("DATABASE_URL contains an unsupported query parameter")
        uri_options[name] = value
    # libpq does not consume DATABASE_URL; map the URI into its environment
    # interface so credentials never appear in argv or diagnostics. Omitted
    # components retain libpq's normal environment/default resolution.
    environment.update({"PGHOST": host, "PGDATABASE": database})
    if port is not None:
        environment["PGPORT"] = str(port)
    if username is not None:
        environment["PGUSER"] = username
    if password is not None:
        environment["PGPASSWORD"] = password
    for name, value in uri_options.items():
        if name != "options":
            environment[PG_QUERY_PARAMETERS[name]] = value
    option_parts = [environment.get("PGOPTIONS", ""), uri_options.get("options", ""), "-c default_transaction_read_only=on"]
    environment["PGOPTIONS"] = " ".join(part for part in option_parts if part)
    command = ["psql", "-X", "-A", "-t", "-F", "\t", "-v", "ON_ERROR_STOP=1", "-v", f"tenant_id={tenant}"]
    try:
        # PostgreSQL 17 psql does not expand variables in -c SQL. stdin is
        # required for safe :'tenant_id' quoting without interpolating it.
        completed = subprocess.run(
            command,
            input=statement,
            env=environment,
            capture_output=True,
            text=True,
            timeout=30,
            check=False,
        )
    except (OSError, subprocess.TimeoutExpired, ValueError) as exc:
        raise RuntimeError(f"psql could not be executed: {type(exc).__name__}") from None
    if completed.returncode != 0:
        raise RuntimeError(f"psql query failed with exit code {completed.returncode}")
    rows = []
    for line in completed.stdout.splitlines():
        if not line:
            continue
        fields = line.split("\t")
        try:
            if len(fields) != 3 or not fields[0]:
                raise ValueError
            count = int(fields[1])
            age = float(fields[2])
            if count < 0 or age < 0:
                raise ValueError
        except ValueError:
            raise RuntimeError("psql returned a malformed result row") from None
        rows.append((fields[0], count, age))
    return rows


def parse_rfc3339(value: str) -> datetime | None:
    if not isinstance(value, str):
        return None
    try:
        parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
    except ValueError:
        return None
    if parsed.tzinfo is None:
        return None
    return parsed.astimezone(timezone.utc)


def scheduler_failure(fields: dict, now: float, lookback_seconds: int) -> dict | None:
    message = fields.get("msg")
    if not isinstance(message, str) or message not in FAILURE_MESSAGES or not isinstance(fields.get("job"), str):
        return None
    timestamp = parse_rfc3339(fields.get("time"))
    if timestamp is None or not now - lookback_seconds <= timestamp.timestamp() <= now:
        return None
    return {"timestamp": timestamp.isoformat(), "job": fields["job"]}


def parse_scheduler_log(path: str, lookback_seconds: int, now: float | None = None) -> list[dict]:
    if now is None:
        now = time.time()
    failures = []
    with open(path, encoding="utf-8", errors="replace") as log:
        for line in log:
            try:
                fields = json.loads(line)
            except (json.JSONDecodeError, TypeError):
                try:
                    tokens = shlex.split(line)
                    fields = {}
                    for token in tokens:
                        key, separator, value = token.partition("=")
                        if separator:
                            fields[key] = value
                except ValueError:
                    continue
            if not isinstance(fields, dict):
                continue
            failure = scheduler_failure(fields, now, lookback_seconds)
            if failure is not None:
                failures.append(failure)
    return failures


def evaluate_rows(rows: list[tuple[str, int, float]], dead_count: int = 0) -> list[str]:
    lines = []
    for name, count, age in rows:
        if name == "notify_dead" and dead_count:
            count = dead_count
        if count > 0:
            lines.append(f"[ALERT] {name} count={count} oldest_age_seconds={int(age)}")
        else:
            lines.append(f"[OK] {name} count=0")
    return lines


def safe_job_name(name: str) -> str:
    return "".join(character if character.isprintable() else "?" for character in name)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--schema-deposit", type=validate_schema, default="deposit")
    parser.add_argument("--schema-game", type=validate_schema, default="game")
    parser.add_argument("--schema-notify", type=validate_schema, default="notify")
    parser.add_argument("--schema-recon", type=validate_schema, default="recon")
    parser.add_argument("--tenant", default="")
    parser.add_argument("--deposit-paid-max-age", type=positive_seconds, default=300)
    parser.add_argument("--bet-accepted-max-age", type=positive_seconds, default=300)
    parser.add_argument("--notify-backlog-max-age", type=positive_seconds, default=300)
    parser.add_argument("--recon-open-max-age", type=positive_seconds, default=86400)
    parser.add_argument("--scheduler-log", default=os.environ.get("SCHEDULER_LOG_FILE", ""))
    parser.add_argument("--scheduler-lookback", type=positive_seconds, default=900)
    parser.add_argument("--skip-scheduler-log", action="store_true")
    args = parser.parse_args(argv)

    if not args.skip_scheduler_log and not args.scheduler_log:
        print("[ERROR] scheduler log is required (use --scheduler-log or --skip-scheduler-log)", file=sys.stderr)
        return 2
    if not os.environ.get("DATABASE_URL"):
        print("[ERROR] DATABASE_URL is required", file=sys.stderr)
        return 2

    try:
        failures = [] if args.skip_scheduler_log else parse_scheduler_log(args.scheduler_log, args.scheduler_lookback)
        queries = build_queries(args)
        rows = []
        for name, query in queries:
            rows.extend(run_psql(query, args.tenant))
    except (OSError, RuntimeError, argparse.ArgumentTypeError) as exc:
        message = str(exc).replace(os.environ.get("DATABASE_URL", ""), "<redacted>")
        print(f"[ERROR] {message}", file=sys.stderr)
        return 2

    lines = evaluate_rows(rows, dead_count=sum(row[1] for row in rows if row[0] == "notify_dead"))
    alerts = 0
    for line in lines:
        print(line)
        alerts += line.startswith("[ALERT]")
    if failures:
        latest = max(failures, key=lambda failure: failure["timestamp"])
        print(f"[ALERT] scheduler_failure count={len(failures)} latest={latest['timestamp']} job={safe_job_name(latest['job'])}")
        alerts += 1
    if not alerts:
        print("OK: no stalls detected")
    return 1 if alerts else 0


if __name__ == "__main__":
    sys.exit(main())
