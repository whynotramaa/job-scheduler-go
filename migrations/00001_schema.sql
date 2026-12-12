-- +goose Up
CREATE TYPE job_state AS ENUM ('ready', 'running', 'succeeded', 'dead', 'cancelled');

CREATE TABLE schedules (
  id               BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  name             TEXT        NOT NULL UNIQUE,
  queue            TEXT        NOT NULL DEFAULT 'default',
  kind             TEXT        NOT NULL,
  payload          JSONB       NOT NULL DEFAULT '{}',
  max_attempts     INT         NOT NULL DEFAULT 5 CHECK (max_attempts >= 1),
  interval_seconds INT         NOT NULL CHECK (interval_seconds > 0),
  next_fire_at     TIMESTAMPTZ NOT NULL,
  missed_policy    TEXT        NOT NULL DEFAULT 'fire_once'
                   CHECK (missed_policy IN ('skip', 'fire_once', 'catch_up')),
  enabled          BOOLEAN     NOT NULL DEFAULT TRUE,
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE jobs (
  id               BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  queue            TEXT        NOT NULL DEFAULT 'default',
  kind             TEXT        NOT NULL,
  payload          JSONB       NOT NULL DEFAULT '{}',
  state            job_state   NOT NULL DEFAULT 'ready',
  run_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  attempt          INT         NOT NULL DEFAULT 0,
  max_attempts     INT         NOT NULL DEFAULT 5 CHECK (max_attempts >= 1),
  fence            BIGINT      NOT NULL DEFAULT 0,
  release_count    INT         NOT NULL DEFAULT 0,
  lease_owner      TEXT,
  lease_until      TIMESTAMPTZ,
  idempotency_key  TEXT,
  schedule_id      BIGINT REFERENCES schedules(id) ON DELETE SET NULL,
  fire_at          TIMESTAMPTZ,
  last_error       TEXT,
  result           JSONB,
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  finished_at      TIMESTAMPTZ,

  CONSTRAINT attempt_nonneg          CHECK (attempt >= 0),
  CONSTRAINT attempt_within_bounds   CHECK (attempt <= max_attempts),
  CONSTRAINT running_iff_leased
    CHECK ((state = 'running') = (lease_owner IS NOT NULL AND lease_until IS NOT NULL)),
  CONSTRAINT ready_has_attempts_left CHECK (state <> 'ready' OR attempt < max_attempts),
  CONSTRAINT finished_iff_terminal
    CHECK ((state IN ('succeeded', 'dead', 'cancelled')) = (finished_at IS NOT NULL)),
  CONSTRAINT result_only_on_success  CHECK (result IS NULL OR state = 'succeeded'),
  CONSTRAINT fire_at_needs_schedule  CHECK (fire_at IS NOT NULL OR schedule_id IS NULL)
) WITH (fillfactor = 70);

CREATE TABLE attempts (
  job_id      BIGINT      NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
  fence       BIGINT      NOT NULL CHECK (fence >= 1),
  worker      TEXT        NOT NULL,
  claimed_at  TIMESTAMPTZ NOT NULL,
  outcome     TEXT        CHECK (outcome IN ('succeeded', 'failed', 'released', 'expired')),
  settled_at  TIMESTAMPTZ,
  PRIMARY KEY (job_id, fence),
  CONSTRAINT settled_together CHECK ((outcome IS NULL) = (settled_at IS NULL))
);

CREATE TABLE exec_log (
  seq     BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  job_id  BIGINT      NOT NULL,
  fence   BIGINT      NOT NULL,
  worker  TEXT        NOT NULL,
  event   TEXT        NOT NULL CHECK (event IN ('start', 'settle_rejected')),
  detail  TEXT,
  at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX jobs_idem ON jobs (queue, idempotency_key) WHERE idempotency_key IS NOT NULL;
CREATE UNIQUE INDEX jobs_schedule_slot ON jobs (schedule_id, fire_at);
CREATE INDEX jobs_claim ON jobs (queue, run_at, id) WHERE state = 'ready';
CREATE INDEX jobs_lease ON jobs (lease_until) WHERE state = 'running';
CREATE INDEX jobs_retention ON jobs (finished_at) WHERE state IN ('succeeded', 'cancelled');
CREATE UNIQUE INDEX attempts_one_success ON attempts (job_id) WHERE outcome = 'succeeded';
CREATE UNIQUE INDEX attempts_one_open ON attempts (job_id) WHERE outcome IS NULL;
CREATE INDEX schedules_due ON schedules (next_fire_at) WHERE enabled;

-- +goose StatementBegin
CREATE FUNCTION jobs_enforce() RETURNS trigger AS $$
BEGIN
  IF NEW.id <> OLD.id OR NEW.queue <> OLD.queue OR NEW.kind <> OLD.kind
     OR NEW.created_at <> OLD.created_at THEN
    RAISE EXCEPTION 'immutable job column changed' USING ERRCODE = '23514';
  END IF;

  IF NEW.state <> OLD.state AND (OLD.state, NEW.state) NOT IN (
       ('ready','running'), ('running','succeeded'), ('running','ready'),
       ('running','dead'),  ('ready','cancelled'),  ('dead','ready')) THEN
    RAISE EXCEPTION 'illegal transition % -> %', OLD.state, NEW.state USING ERRCODE = '23514';
  END IF;

  IF OLD.state = 'ready' AND NEW.state = 'running' THEN
    IF NEW.fence <> OLD.fence + 1 THEN
      RAISE EXCEPTION 'claim must bump fence by 1' USING ERRCODE = '23514';
    END IF;
  ELSIF NEW.fence <> OLD.fence THEN
    RAISE EXCEPTION 'fence changed outside claim' USING ERRCODE = '23514';
  END IF;

  RETURN NEW;
END $$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER jobs_enforce BEFORE UPDATE ON jobs FOR EACH ROW EXECUTE FUNCTION jobs_enforce();

-- +goose StatementBegin
CREATE FUNCTION attempts_enforce() RETURNS trigger AS $$
BEGIN
  IF NEW.job_id <> OLD.job_id OR NEW.fence <> OLD.fence OR NEW.worker <> OLD.worker
     OR NEW.claimed_at <> OLD.claimed_at THEN
    RAISE EXCEPTION 'immutable attempt column changed' USING ERRCODE = '23514';
  END IF;
  IF OLD.outcome IS NOT NULL THEN
    RAISE EXCEPTION 'attempt % of job % already settled', OLD.fence, OLD.job_id
      USING ERRCODE = '23514';
  END IF;
  RETURN NEW;
END $$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER attempts_enforce BEFORE UPDATE ON attempts FOR EACH ROW EXECUTE FUNCTION attempts_enforce();

-- +goose Down
SELECT 'forward-only';
