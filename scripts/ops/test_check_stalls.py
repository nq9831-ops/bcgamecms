"""Tests for the read-only scheduler/backlog monitor."""

import argparse
import contextlib
import io
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest import mock

import check_stalls


CHECK_NAMES = [
    "deposit_paid",
    "bet_accepted",
    "notify_pending",
    "notify_processing_expired",
    "notify_dead",
    "recon_entry_open",
    "recon_integrity_open",
]


def make_args(**overrides):
    values = dict(
        schema_deposit="deposit",
        schema_game="game",
        schema_notify="notify",
        schema_recon="recon",
        tenant="",
        deposit_paid_max_age=300,
        bet_accepted_max_age=300,
        notify_backlog_max_age=300,
        recon_open_max_age=86400,
        scheduler_log="",
        scheduler_lookback=900,
        skip_scheduler_log=True,
    )
    values.update(overrides)
    return argparse.Namespace(**values)


def empty_rows():
    return [(name, 0, 0) for name in CHECK_NAMES]


def invoke_main(argv, rows=None):
    stdout, stderr = io.StringIO(), io.StringIO()
    fake_rows = empty_rows() if rows is None else rows
    with mock.patch.dict(os.environ, {"DATABASE_URL": "postgres://secret@example/db"}), mock.patch.object(
        check_stalls, "run_psql", return_value=fake_rows
    ), mock.patch.object(check_stalls.time, "time", return_value=SchedulerLogTests.NOW), contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
        code = check_stalls.main(argv)
    return code, stdout.getvalue(), stderr.getvalue()


class ValidationTests(unittest.TestCase):
    def test_schema_rejects_injection_and_non_identifiers(self):
        for value in ["public; DROP TABLE x", "public--", "a.b", "1abc", "", "abc def", "äbc"]:
            with self.subTest(value=value), self.assertRaises(argparse.ArgumentTypeError):
                check_stalls.validate_schema(value)

    def test_schema_accepts_valid_identifiers(self):
        for value in ["deposit", "_private", "Game2", "_"]:
            with self.subTest(value=value):
                self.assertEqual(check_stalls.validate_schema(value), value)

    def test_positive_seconds_rejects_zero_negative_and_non_integer(self):
        for value in ["0", "-1", "1.5", "abc", ""]:
            with self.subTest(value=value), self.assertRaises(argparse.ArgumentTypeError):
                check_stalls.positive_seconds(value)

    def test_positive_seconds_accepts_integer(self):
        self.assertEqual(check_stalls.positive_seconds("300"), 300)


class QueryTests(unittest.TestCase):
    def test_queries_are_single_select_with_all_checks_and_tenant_variable(self):
        args = make_args(
            schema_deposit="d", schema_game="g", schema_notify="n", schema_recon="r",
            deposit_paid_max_age=11, bet_accepted_max_age=22, notify_backlog_max_age=33,
            recon_open_max_age=44, tenant="tenant'; DROP TABLE bets; --",
        )
        queries = check_stalls.build_queries(args)
        self.assertEqual(len(queries), 1)
        query = queries[0][1]
        for name in CHECK_NAMES:
            self.assertIn(name, query)
        self.assertTrue(query.lstrip().upper().startswith(("SELECT", "WITH")))
        self.assertEqual(query.count(";"), 1)
        self.assertNotIn("\n", query)
        self.assertTrue(query.rstrip().endswith(";"))
        self.assertNotRegex(query.upper(), r"\b(INSERT|UPDATE|DELETE|MERGE|TRUNCATE|CREATE|ALTER|DROP|GRANT|REVOKE|CALL|DO|COPY)\b")
        for expression in ["d.deposit_orders", "g.bets", "n.event_outbox", "r.recon_entries", "r.recon_integrity_findings"]:
            self.assertIn(expression, query)
        for expression in ["COALESCE(paid_at, created_at)", "placed_at", "next_retry_at <= now()", "locked_until < now()", "closed_at IS NULL", "match_result <> 'matched'"]:
            self.assertIn(expression, query)
        self.assertIn("interval '11 seconds'", query)
        self.assertIn("interval '22 seconds'", query)
        self.assertIn("interval '33 seconds'", query)
        self.assertIn("interval '44 seconds'", query)
        self.assertEqual(query.count("tenant_id = :'tenant_id'"), 7)
        self.assertNotIn(args.tenant, query)

    def test_build_queries_validates_every_schema(self):
        for field in ["schema_deposit", "schema_game", "schema_notify", "schema_recon"]:
            with self.subTest(field=field), self.assertRaises(argparse.ArgumentTypeError):
                check_stalls.build_queries(make_args(**{field: "bad;DROP"}))


class PsqlTests(unittest.TestCase):
    def test_psql_command_uses_variable_and_inherits_dsn_from_environment(self):
        completed = subprocess.CompletedProcess([], 0, "deposit_paid\t2\t301\nnotify_dead\t1\t0\n", "")
        with mock.patch.dict(os.environ, {"DATABASE_URL": "postgres://secret@example/db"}), mock.patch.object(
            check_stalls.subprocess, "run", return_value=completed
        ) as run:
            rows = check_stalls.run_psql("SELECT :'tenant_id' AS tenant;", "tenant'quote")
        self.assertEqual(rows, [("deposit_paid", 2, 301.0), ("notify_dead", 1, 0.0)])
        self.assertEqual(run.call_count, 1)
        command = run.call_args.args[0]
        self.assertEqual(command[:6], ["psql", "-X", "-A", "-t", "-F", "\t"])
        self.assertIn("tenant_id=tenant'quote", command)
        self.assertNotIn("-c", command)
        self.assertEqual(run.call_args.kwargs["input"], "SELECT :'tenant_id' AS tenant;")
        self.assertNotIn("DATABASE_URL", command)
        self.assertNotIn("secret", " ".join(command))
        self.assertIn("DATABASE_URL", run.call_args.kwargs["env"])
        self.assertEqual(run.call_args.kwargs["env"]["PGHOST"], "example")
        self.assertEqual(run.call_args.kwargs["env"]["PGUSER"], "secret")
        self.assertEqual(run.call_args.kwargs["env"]["PGDATABASE"], "db")
        self.assertEqual(run.call_args.kwargs["capture_output"], True)
        self.assertEqual(run.call_args.kwargs["text"], True)

    def test_psql_omits_user_and_port_when_uri_omits_them(self):
        completed = subprocess.CompletedProcess([], 0, "", "")
        with mock.patch.dict(os.environ, {"DATABASE_URL": "postgres://example/db"}, clear=True), mock.patch.object(
            check_stalls.subprocess, "run", return_value=completed
        ) as run:
            check_stalls.run_psql("SELECT 1;", "")
        self.assertNotIn("PGUSER", run.call_args.kwargs["env"])
        self.assertNotIn("PGPORT", run.call_args.kwargs["env"])

    def test_psql_preserves_inherited_user_and_port_when_uri_omits_them(self):
        completed = subprocess.CompletedProcess([], 0, "", "")
        environment = {
            "DATABASE_URL": "postgres://example/db",
            "PGUSER": "inherited_user",
            "PGPORT": "6543",
        }
        with mock.patch.dict(os.environ, environment, clear=True), mock.patch.object(
            check_stalls.subprocess, "run", return_value=completed
        ) as run:
            check_stalls.run_psql("SELECT 1;", "")
        self.assertEqual(run.call_args.kwargs["env"]["PGUSER"], "inherited_user")
        self.assertEqual(run.call_args.kwargs["env"]["PGPORT"], "6543")

    def test_psql_maps_supported_uri_parameters_and_preserves_options(self):
        dsn = (
            "postgres://secret@example/db?sslmode=verify-full&sslrootcert=%2Fcerts%2Froot.pem"
            "&sslcert=%2Fcerts%2Fclient.pem&sslkey=%2Fcerts%2Fclient.key&connect_timeout=7"
            "&options=-c%20search_path%3Dmonitor&application_name=ops%20monitor"
            "&target_session_attrs=read-write"
        )
        completed = subprocess.CompletedProcess([], 0, "", "")
        with mock.patch.dict(
            os.environ,
            {"DATABASE_URL": dsn, "PGOPTIONS": "-c statement_timeout=5000"},
            clear=True,
        ), mock.patch.object(check_stalls.subprocess, "run", return_value=completed) as run:
            check_stalls.run_psql("SELECT 1;", "")
        environment = run.call_args.kwargs["env"]
        self.assertEqual(environment["PGSSLMODE"], "verify-full")
        self.assertEqual(environment["PGSSLROOTCERT"], "/certs/root.pem")
        self.assertEqual(environment["PGSSLCERT"], "/certs/client.pem")
        self.assertEqual(environment["PGSSLKEY"], "/certs/client.key")
        self.assertEqual(environment["PGCONNECT_TIMEOUT"], "7")
        self.assertEqual(environment["PGAPPNAME"], "ops monitor")
        self.assertEqual(environment["PGTARGETSESSIONATTRS"], "read-write")
        self.assertEqual(
            environment["PGOPTIONS"],
            "-c statement_timeout=5000 -c search_path=monitor -c default_transaction_read_only=on",
        )

    def test_psql_preserves_literal_plus_in_application_name(self):
        completed = subprocess.CompletedProcess([], 0, "", "")
        with mock.patch.dict(
            os.environ,
            {"DATABASE_URL": "postgres://example/db?application_name=ops+monitor"},
            clear=True,
        ), mock.patch.object(check_stalls.subprocess, "run", return_value=completed) as run:
            check_stalls.run_psql("SELECT 1;", "")
        self.assertEqual(run.call_args.kwargs["env"]["PGAPPNAME"], "ops+monitor")

    def test_psql_decodes_percent_encoded_plus_as_literal_plus(self):
        completed = subprocess.CompletedProcess([], 0, "", "")
        with mock.patch.dict(
            os.environ,
            {"DATABASE_URL": "postgres://example/db?application_name=ops%2Bmonitor"},
            clear=True,
        ), mock.patch.object(check_stalls.subprocess, "run", return_value=completed) as run:
            check_stalls.run_psql("SELECT 1;", "")
        self.assertEqual(run.call_args.kwargs["env"]["PGAPPNAME"], "ops+monitor")

    def test_psql_maps_expanded_libpq_uri_parameters(self):
        parameters = {
            "host": "other-host",
            "hostaddr": "192.0.2.10",
            "port": "6543",
            "dbname": "other-db",
            "user": "other-user",
            "password": "other-secret",
            "connect_timeout": "7",
            "client_encoding": "UTF8",
            "options": "-c search_path=monitor",
            "application_name": "ops monitor",
            "channel_binding": "require",
            "gssdelegation": "1",
            "gssencmode": "require",
            "gsslib": "gssapi",
            "krbsrvname": "postgres",
            "passfile": "/tmp/pgpass",
            "service": "monitor",
            "sslmode": "verify-full",
            "sslnegotiation": "direct",
            "sslrootcert": "/certs/root.pem",
            "sslcert": "/certs/client.pem",
            "sslkey": "/certs/client.key",
            "sslcertmode": "require",
            "sslcompression": "0",
            "sslcrl": "/certs/client.crl",
            "sslcrldir": "/certs/crls",
            "ssl_min_protocol_version": "TLSv1.2",
            "ssl_max_protocol_version": "TLSv1.3",
            "sslsni": "1",
            "target_session_attrs": "read-write",
            "require_auth": "scram-sha-256",
            "requirepeer": "monitor",
            "requiressl": "1",
            "load_balance_hosts": "prefer",
        }
        query = "&".join(f"{name.upper()}={value}" for name, value in parameters.items())
        completed = subprocess.CompletedProcess([], 0, "", "")
        with mock.patch.dict(
            os.environ, {"DATABASE_URL": f"postgres://example/db?{query}"}, clear=True
        ), mock.patch.object(check_stalls.subprocess, "run", return_value=completed) as run:
            check_stalls.run_psql("SELECT 1;", "")
        environment = run.call_args.kwargs["env"]
        for name, expected_environment in {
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
            "sslrootcert": "PGSSLROOTCERT",
            "sslcert": "PGSSLCERT",
            "sslkey": "PGSSLKEY",
            "sslcertmode": "PGSSLCERTMODE",
            "sslcompression": "PGSSLCOMPRESSION",
            "sslcrl": "PGSSLCRL",
            "sslcrldir": "PGSSLCRLDIR",
            "ssl_min_protocol_version": "PGSSLMINPROTOCOLVERSION",
            "ssl_max_protocol_version": "PGSSLMAXPROTOCOLVERSION",
            "sslsni": "PGSSLSNI",
            "target_session_attrs": "PGTARGETSESSIONATTRS",
            "require_auth": "PGREQUIREAUTH",
            "requirepeer": "PGREQUIREPEER",
            "requiressl": "PGREQUIRESSL",
            "load_balance_hosts": "PGLOADBALANCEHOSTS",
        }.items():
            with self.subTest(parameter=name):
                expected = parameters[name]
                if name == "options":
                    expected += " -c default_transaction_read_only=on"
                self.assertEqual(environment[expected_environment], expected)

    def test_psql_query_parser_splits_only_on_ampersand_and_first_equals(self):
        completed = subprocess.CompletedProcess([], 0, "", "")
        dsn = "postgres://example/db?&APPLICATION_NAME=ops=monitor&options=-c%20x%3Dy&&"
        with mock.patch.dict(os.environ, {"DATABASE_URL": dsn}, clear=True), mock.patch.object(
            check_stalls.subprocess, "run", return_value=completed
        ) as run:
            check_stalls.run_psql("SELECT 1;", "")
        environment = run.call_args.kwargs["env"]
        self.assertEqual(environment["PGAPPNAME"], "ops=monitor")
        self.assertEqual(environment["PGOPTIONS"], "-c x=y -c default_transaction_read_only=on")

    def test_psql_rejects_malformed_and_unknown_parameter_names_with_sanitized_errors(self):
        names = ["bad-name", "1bad", "bad.name", "bad%20name", "bad%2Dname", "", "unsupported"]
        for name in names:
            dsn = f"postgres://secret@example/db?{name}=secret-value"
            with self.subTest(name=name), mock.patch.dict(
                os.environ, {"DATABASE_URL": dsn}, clear=True
            ), mock.patch.object(check_stalls.subprocess, "run") as run, self.assertRaisesRegex(
                RuntimeError, "unsupported query parameter"
            ) as raised:
                check_stalls.run_psql("SELECT 1;", "")
            run.assert_not_called()
            self.assertNotIn("secret", str(raised.exception))
            self.assertNotIn(dsn, str(raised.exception))

    def test_psql_rejects_unknown_uri_parameters_with_sanitized_error(self):
        dsn = "postgres://secret@example/db?unsupported=secret"
        with mock.patch.dict(os.environ, {"DATABASE_URL": dsn}, clear=True), mock.patch.object(
            check_stalls.subprocess, "run"
        ) as run, self.assertRaisesRegex(RuntimeError, "unsupported query parameter") as raised:
            check_stalls.run_psql("SELECT 1;", "")
        run.assert_not_called()
        self.assertNotIn("secret", str(raised.exception))
        self.assertNotIn(dsn, str(raised.exception))

    def test_psql_rejects_nul_in_decoded_uri_components(self):
        dsns = [
            "postgres://user%00name@example/db",
            "postgres://user:secret%00password@example/db",
            "postgres://exa%00mple/db",
            "postgres://example/db%00name",
            "postgres://example/db?sslmode=dis%00able",
            "postgres://example/db?ssl%00mode=disable",
        ]
        for dsn in dsns:
            with self.subTest(dsn=dsn), mock.patch.dict(
                os.environ, {"DATABASE_URL": dsn}, clear=True
            ), mock.patch.object(check_stalls.subprocess, "run") as run, self.assertRaisesRegex(
                RuntimeError, "valid PostgreSQL URI"
            ) as raised:
                check_stalls.run_psql("SELECT 1;", "")
            run.assert_not_called()
            self.assertNotIn("secret", str(raised.exception))

    def test_psql_converts_subprocess_value_error_to_sanitized_runtime_error(self):
        with mock.patch.dict(
            os.environ, {"DATABASE_URL": "postgres://secret@example/db"}, clear=True
        ), mock.patch.object(
            check_stalls.subprocess,
            "run",
            side_effect=ValueError("embedded null byte in postgres://secret@example/db"),
        ), self.assertRaises(RuntimeError) as raised:
            check_stalls.run_psql("SELECT 1;", "")
        self.assertIn("psql could not be executed: ValueError", str(raised.exception))
        self.assertNotIn("secret", str(raised.exception))

    def test_psql_errors_are_sanitized(self):
        completed = subprocess.CompletedProcess([], 3, "", "DSN postgres://secret@example/db failed")
        with mock.patch.dict(os.environ, {"DATABASE_URL": "postgres://secret@example/db"}), mock.patch.object(
            check_stalls.subprocess, "run", return_value=completed
        ), self.assertRaises(RuntimeError) as raised:
            check_stalls.run_psql("SELECT 1;", "")
        self.assertNotIn("secret", str(raised.exception))
        self.assertIn("psql", str(raised.exception).lower())

    def test_psql_requires_database_url_without_disclosing_it(self):
        with mock.patch.dict(os.environ, {}, clear=True), self.assertRaises(RuntimeError) as raised:
            check_stalls.run_psql("SELECT 1;", "")
        self.assertIn("DATABASE_URL", str(raised.exception))

    def test_psql_rejects_malformed_rows(self):
        completed = subprocess.CompletedProcess([], 0, "deposit_paid\tnot-a-count\t2\n", "")
        with mock.patch.dict(os.environ, {"DATABASE_URL": "postgres://secret@example/db"}), mock.patch.object(
            check_stalls.subprocess, "run", return_value=completed
        ), self.assertRaises(RuntimeError):
            check_stalls.run_psql("SELECT 1;", "")


class SchedulerLogTests(unittest.TestCase):
    NOW = 1784548800.0  # 2026-07-20T12:00:00Z

    def write_log(self, directory, content):
        path = Path(directory) / "scheduler.log"
        path.write_text(content, encoding="utf-8")
        return str(path)

    def test_parses_recent_json_failures_and_ignores_old_malformed_and_success(self):
        lines = [
            json.dumps({"time": "2026-07-20T11:59:00Z", "level": "ERROR", "msg": "job failed", "job": "payout", "error": "secret raw error"}),
            json.dumps({"time": "2026-07-20T11:58:00.123456789Z", "level": "ERROR", "msg": "job panic recovered", "job": "recon", "panic_type": "*panic"}),
            json.dumps({"time": "2026-07-20T10:00:00Z", "level": "ERROR", "msg": "job failed", "job": "old"}),
            json.dumps({"time": "2026-07-20T12:00:00Z", "level": "INFO", "msg": "job completed", "job": "healthy"}),
            "not json",
            json.dumps({"time": "not-a-time", "msg": "job failed", "job": "bad-time"}),
            json.dumps({"time": "2026-07-20T11:59:00Z", "msg": "job failed", "job": 123}),
        ]
        with tempfile.TemporaryDirectory() as directory:
            result = check_stalls.parse_scheduler_log(self.write_log(directory, "\n".join(lines)), 900, self.NOW)
        self.assertEqual(result, [
            {"timestamp": "2026-07-20T11:59:00+00:00", "job": "payout"},
            {"timestamp": "2026-07-20T11:58:00.123456+00:00", "job": "recon"},
        ])
        self.assertNotIn("secret", json.dumps(result))

    def test_ignores_valid_json_with_non_string_failure_message(self):
        lines = [
            json.dumps({"time": "2026-07-20T11:59:00Z", "msg": ["job failed"], "job": "bad-list"}),
            json.dumps({"time": "2026-07-20T11:59:00Z", "msg": {"name": "job failed"}, "job": "bad-object"}),
            json.dumps({"time": "2026-07-20T11:58:00Z", "msg": "job failed", "job": "payout"}),
        ]
        with tempfile.TemporaryDirectory() as directory:
            result = check_stalls.parse_scheduler_log(self.write_log(directory, "\n".join(lines)), 900, self.NOW)
        self.assertEqual(result, [{"timestamp": "2026-07-20T11:58:00+00:00", "job": "payout"}])

    def test_parses_slog_text_fallback_without_exposing_error(self):
        text = (
            'time=2026-07-20T11:59:00Z level=ERROR msg="job failed" job=payout error="secret token"\n'
            'time=2026-07-20T11:58:00+00:00 level=ERROR msg="job panic recovered" job="recon daily" panic_type=string\n'
            'time=2026-07-20T11:57:00Z level=INFO msg="job completed" job=payout\n'
        )
        with tempfile.TemporaryDirectory() as directory:
            result = check_stalls.parse_scheduler_log(self.write_log(directory, text), 900, self.NOW)
        self.assertEqual(result, [
            {"timestamp": "2026-07-20T11:59:00+00:00", "job": "payout"},
            {"timestamp": "2026-07-20T11:58:00+00:00", "job": "recon daily"},
        ])
        self.assertNotIn("secret", json.dumps(result))

    def test_parse_scheduler_log_propagates_unreadable_path(self):
        with tempfile.TemporaryDirectory() as directory:
            with self.assertRaises(OSError):
                check_stalls.parse_scheduler_log(str(Path(directory) / "missing.log"), 900, self.NOW)


class EvaluationTests(unittest.TestCase):
    def test_evaluate_rows_emits_ok_and_alert_with_integer_age(self):
        rows = [("deposit_paid", 2, 301.9), ("bet_accepted", 0, 0.0)]
        self.assertEqual(check_stalls.evaluate_rows(rows), [
            "[ALERT] deposit_paid count=2 oldest_age_seconds=301",
            "[OK] bet_accepted count=0",
        ])

    def test_evaluate_rows_keeps_dead_count_independent(self):
        self.assertEqual(check_stalls.evaluate_rows([("notify_dead", 0, 0.0)], dead_count=2), [
            "[ALERT] notify_dead count=2 oldest_age_seconds=0",
        ])


class MainTests(unittest.TestCase):
    def test_healthy_run_returns_zero_and_prints_all_checks(self):
        code, stdout, stderr = invoke_main(["--skip-scheduler-log"])
        self.assertEqual(code, 0)
        self.assertEqual(stderr, "")
        for name in CHECK_NAMES:
            self.assertIn(f"[OK] {name} count=0", stdout)
        self.assertIn("OK: no stalls detected", stdout)

    def test_database_alert_returns_one(self):
        rows = empty_rows()
        rows[0] = ("deposit_paid", 3, 901)
        code, stdout, stderr = invoke_main(["--skip-scheduler-log"], rows)
        self.assertEqual(code, 1)
        self.assertEqual(stderr, "")
        self.assertIn("[ALERT] deposit_paid count=3 oldest_age_seconds=901", stdout)
        self.assertNotIn("OK: no stalls detected", stdout)

    def test_dead_notifications_report_full_count(self):
        rows = empty_rows()
        rows[4] = ("notify_dead", 3, 42)
        code, stdout, stderr = invoke_main(["--skip-scheduler-log"], rows)
        self.assertEqual(code, 1)
        self.assertEqual(stderr, "")
        self.assertIn("[ALERT] notify_dead count=3 oldest_age_seconds=42", stdout)

    def test_scheduler_alert_returns_one_with_latest_failure(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "scheduler.log"
            path.write_text(
                json.dumps({"time": "2026-07-20T11:59:00Z", "msg": "job failed", "job": "payout", "error": "secret"}) + "\n"
                + json.dumps({"time": "2026-07-20T11:58:00Z", "msg": "job panic recovered", "job": "recon"}) + "\n",
                encoding="utf-8",
            )
            code, stdout, stderr = invoke_main(["--scheduler-log", str(path), "--scheduler-lookback", "3600"])
        self.assertEqual(code, 1)
        self.assertIn("[ALERT] scheduler_failure count=2 latest=", stdout)
        self.assertIn("job=payout", stdout)
        self.assertEqual(stderr, "")
        self.assertNotIn("secret", stdout)

    def test_missing_scheduler_log_returns_two_before_querying(self):
        with mock.patch.dict(os.environ, {"DATABASE_URL": "postgres://secret@example/db"}), mock.patch.object(
            check_stalls, "run_psql"
        ) as run, contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()) as stderr:
            code = check_stalls.main([])
        self.assertEqual(code, 2)
        self.assertIn("[ERROR] scheduler log is required (use --scheduler-log or --skip-scheduler-log)", stderr.getvalue())
        run.assert_not_called()

    def test_missing_database_url_returns_two(self):
        with mock.patch.dict(os.environ, {}, clear=True), contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()) as stderr:
            code = check_stalls.main(["--skip-scheduler-log"])
        self.assertEqual(code, 2)
        self.assertIn("[ERROR] DATABASE_URL is required", stderr.getvalue())

    def test_query_error_returns_two_and_hides_dsn(self):
        with mock.patch.dict(os.environ, {"DATABASE_URL": "postgres://secret@example/db"}), mock.patch.object(
            check_stalls, "run_psql", side_effect=RuntimeError("psql failed with postgres://secret@example/db")
        ), contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()) as stderr:
            code = check_stalls.main(["--skip-scheduler-log"])
        self.assertEqual(code, 2)
        self.assertNotIn("secret", stderr.getvalue())
        self.assertIn("[ERROR]", stderr.getvalue())

    def test_subprocess_value_error_returns_two_without_traceback(self):
        with mock.patch.dict(
            os.environ, {"DATABASE_URL": "postgres://secret@example/db"}, clear=True
        ), mock.patch.object(
            check_stalls.subprocess, "run", side_effect=ValueError("embedded null byte")
        ), contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()) as stderr:
            code = check_stalls.main(["--skip-scheduler-log"])
        self.assertEqual(code, 2)
        self.assertIn("[ERROR] psql could not be executed: ValueError", stderr.getvalue())
        self.assertNotIn("Traceback", stderr.getvalue())
        self.assertNotIn("secret", stderr.getvalue())

    def test_missing_scheduler_file_returns_two(self):
        with tempfile.TemporaryDirectory() as directory:
            code, stdout, stderr = invoke_main(["--scheduler-log", str(Path(directory) / "missing.log")])
        self.assertEqual(code, 2)
        self.assertIn("[ERROR]", stderr)

    def test_help_does_not_require_database_url(self):
        with mock.patch.dict(os.environ, {}, clear=True), contextlib.redirect_stdout(io.StringIO()) as stdout:
            with self.assertRaises(SystemExit) as raised:
                check_stalls.main(["--help"])
        self.assertEqual(raised.exception.code, 0)
        self.assertIn("--skip-scheduler-log", stdout.getvalue())


if __name__ == "__main__":
    unittest.main()
