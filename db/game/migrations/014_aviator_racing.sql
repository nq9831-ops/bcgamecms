BEGIN;

CREATE TABLE aviator_bets (
  id                      text PRIMARY KEY,
  tenant_id               text NOT NULL,
  user_id                 text NOT NULL,
  round_id                text NOT NULL REFERENCES draws(id) ON DELETE RESTRICT,
  currency                text NOT NULL,
  stake_minor             bigint NOT NULL CHECK (stake_minor > 0),
  idempotency_key         text NOT NULL,
  status                  text NOT NULL CHECK (status IN ('pending', 'placed', 'cashed_out', 'settled', 'voided')),
  cashout_multiplier_bps  bigint CHECK (cashout_multiplier_bps >= 10000),
  payout_minor            bigint NOT NULL DEFAULT 0 CHECK (payout_minor >= 0),
  freeze_confirmed_at     timestamptz,
  freeze_intent_at        timestamptz,
  void_requested_at       timestamptz,
  created_at              timestamptz NOT NULL DEFAULT now(),
  cashed_out_at           timestamptz,
  settled_at              timestamptz,
  refunded_at             timestamptz,
  UNIQUE (tenant_id, idempotency_key),
  CHECK (status <> 'cashed_out' OR cashed_out_at IS NOT NULL),
  CHECK ((status = 'settled') = (settled_at IS NOT NULL)),
  CHECK (status NOT IN ('placed', 'cashed_out', 'settled') OR freeze_confirmed_at IS NOT NULL)
);

CREATE INDEX idx_aviator_bets_round ON aviator_bets (tenant_id, round_id, status);
CREATE INDEX idx_aviator_bets_user ON aviator_bets (tenant_id, user_id, created_at DESC, id DESC);
CREATE INDEX idx_aviator_bets_refunds ON aviator_bets (status, id) WHERE status = 'voided' AND refunded_at IS NULL;

CREATE TABLE racing_bets (
  id                  text PRIMARY KEY,
  tenant_id           text NOT NULL,
  user_id             text NOT NULL,
  round_id            text NOT NULL REFERENCES draws(id) ON DELETE RESTRICT,
  currency            text NOT NULL,
  stake_minor         bigint NOT NULL CHECK (stake_minor > 0),
  idempotency_key     text NOT NULL,
  market              text NOT NULL CHECK (market IN ('win', 'place')),
  selection           text NOT NULL,
  odds_bps            bigint NOT NULL CHECK (odds_bps > 0),
  status              text NOT NULL CHECK (status IN ('pending', 'placed', 'settled', 'voided')),
  payout_minor        bigint NOT NULL DEFAULT 0 CHECK (payout_minor >= 0),
  freeze_confirmed_at timestamptz,
  freeze_intent_at    timestamptz,
  void_requested_at   timestamptz,
  created_at          timestamptz NOT NULL DEFAULT now(),
  settled_at          timestamptz,
  refunded_at         timestamptz,
  UNIQUE (tenant_id, idempotency_key),
  CHECK ((status = 'settled') = (settled_at IS NOT NULL)),
  CHECK (status NOT IN ('placed', 'settled') OR freeze_confirmed_at IS NOT NULL)
);

CREATE INDEX idx_racing_bets_round ON racing_bets (tenant_id, round_id, status);
CREATE INDEX idx_racing_bets_user ON racing_bets (tenant_id, user_id, created_at DESC, id DESC);
CREATE INDEX idx_racing_bets_refunds ON racing_bets (status, id) WHERE status = 'voided' AND refunded_at IS NULL;

-- Fixed before outcome sampling: player-visible odds never depend on the sealed
-- finish order. Probability units use a 100,000,000 denominator.
CREATE TABLE racing_odds (
  draw_id                text NOT NULL REFERENCES draws(id) ON DELETE RESTRICT,
  racer_id               text NOT NULL,
  win_probability_units  bigint NOT NULL CHECK (win_probability_units > 0),
  place_probability_units bigint NOT NULL CHECK (place_probability_units >= win_probability_units AND place_probability_units <= 100000000),
  win_odds_bps           bigint NOT NULL CHECK (win_odds_bps > 0),
  place_odds_bps         bigint NOT NULL CHECK (place_odds_bps > 0),
  PRIMARY KEY (draw_id, racer_id)
);

CREATE FUNCTION reject_racing_odds_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'racing odds snapshots are immutable' USING ERRCODE = '55000';
END;
$$;

CREATE TRIGGER racing_odds_no_update
BEFORE UPDATE ON racing_odds
FOR EACH ROW EXECUTE FUNCTION reject_racing_odds_mutation();

CREATE TRIGGER racing_odds_no_delete
BEFORE DELETE ON racing_odds
FOR EACH ROW EXECUTE FUNCTION reject_racing_odds_mutation();

CREATE TRIGGER racing_odds_no_truncate
BEFORE TRUNCATE ON racing_odds
FOR EACH STATEMENT EXECUTE FUNCTION reject_racing_odds_mutation();

CREATE FUNCTION reject_aviator_bet_terms_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'aviator bet terms are immutable' USING ERRCODE = '55000';
END;
$$;

CREATE TRIGGER aviator_bets_terms_immutable
BEFORE UPDATE OF id, tenant_id, user_id, round_id, currency, stake_minor, idempotency_key
ON aviator_bets
FOR EACH ROW EXECUTE FUNCTION reject_aviator_bet_terms_mutation();

CREATE FUNCTION reject_racing_bet_terms_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'racing bet terms are immutable' USING ERRCODE = '55000';
END;
$$;

CREATE TRIGGER racing_bets_terms_immutable
BEFORE UPDATE OF id, tenant_id, user_id, round_id, currency, stake_minor, idempotency_key, market, selection, odds_bps
ON racing_bets
FOR EACH ROW EXECUTE FUNCTION reject_racing_bet_terms_mutation();

COMMIT;
