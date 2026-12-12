# jobsched: Build Brief

> Fault-tolerant distributed job scheduler. Go, PostgreSQL, gRPC, Prometheus, Grafana.
> Working name `jobsched` (module `github.com/whynotramaa/jobsched`). Rename later with one find-and-replace.
> This file is the complete specification. Put it in the repository as `docs/design.md`.

Corrections and deviations made while building are recorded in [`decisions.md`](decisions.md). This file is kept as written, except that the §7 protobuf listing is replaced by a link to the real `.proto` file, which matches it field for field.

---

## 0. Instructions for Claude Code

Read this whole document before writing any code. Then build the entire system it describes.

**Definition of done.** Every item in §17 (Acceptance criteria) passes locally and in CI, and `docker compose up` brings up the full stack with a working dashboard.

**Rules of engagement.**

1. **This brief is the authority.** Do not add features, endpoints, tables, columns or dependencies that it does not ask for.
2. **Where the brief is silent, pick the simplest option that meets §16 (Engineering standards).** Record the choice in `docs/decisions.md`: one entry per decision, with context, the decision and its consequence.
3. **If you find a real contradiction or a correctness bug in this brief, do not quietly route around it.** Fix it in the most conservative way, add a test that shows the bug, and log it in `docs/decisions.md` under "Brief corrections".
4. **Never weaken a database constraint, trigger or invariant to make a test pass.** A failing invariant means the code has a bug.
5. **SQL is part of the spec.** The statements in §6 are normative in their *semantics*. You may change formatting, parameter numbering and Go plumbing. You may not change which rows a statement matches, which columns it sets, or which locks it takes, unless you log a brief correction.
6. **Never invent a number.** README results tables hold measured values only, along with the environment they were measured on.
7. **Keep the build green.** Every commit compiles, passes `make lint` and passes `make test`. Use Conventional Commit messages.

---

## 1. Problem and goals

Applications need to run work later, on a schedule, or off the request path, and that work must survive crashes. Running jobs is the easy part. The hard part is staying correct when workers crash, freeze, lose the network, or come back after their job was handed to someone else.

### 1.1 Goals

1. Every accepted job reaches a terminal state, through worker, scheduler and database restarts.
2. A stale worker (paused, partitioned or presumed dead) can never overwrite the outcome of the attempt that replaced it.
3. A retried settlement whose first try was applied is answered as a success, never as stale.
4. A recurring schedule fires at most once per slot, however many scheduler instances run.
5. The system is observable: queue depth, dispatch delay, retries, lease losses, rejected stale settlements, replays.
6. Every correctness claim is backed by a test that injects faults.

### 1.2 Non-goals

- Web UI. Use the CLI (`jobctl`) and Grafana.
- DAGs or workflow dependencies.
- Multi-region, multi-tenancy, authentication, TLS, billing.
- Any second datastore (Redis, Kafka). PostgreSQL is both the queue and the source of truth.
- Exactly-once external side effects. This is impossible in general (see §2).
- PostgreSQL high availability or point-in-time recovery. The system runs on a single PG node; failover behaviour is documented, not engineered.
- Cancelling a job that is already running. `CancelJob` applies only to `ready` jobs.
- Cron expressions. Schedules use fixed intervals only.
- Per-queue concurrency limits.
- Distributed tracing.

---

## 2. Guarantees

| # | Guarantee | Mechanism |
|---|---|---|
| G1 | **At-least-once execution.** Every accepted job eventually succeeds, or it lands in `dead` after `max_attempts` (or immediately on a permanent error). | Leases, reaper, bounded retries |
| G2 | **Fenced settlement.** Each attempt is identified by `(job_id, fence)`. A job is settled only by its current attempt. Each attempt settles at most once, and no recorded outcome is ever overwritten. | `fence` counter, conditional `UPDATE`, immutable `attempts` rows |
| G3 | **At most one success per job.** | Partial unique index on `attempts` |
| G4 | **Idempotent settlement.** A retried `Complete`/`Fail`/`Release` whose first try was applied returns OK with `replayed = true`. A retry that sends a different outcome for that attempt, or that targets an attempt already settled by someone else, returns `STALE_FENCE`. | `attempts.outcome` lookup |
| G5 | **Single firing per schedule slot.** | `UNIQUE (schedule_id, fire_at)` + `ON CONFLICT DO NOTHING` |
| G6 | **Idempotent submission.** The same `(queue, idempotency_key)` with the same request returns the original job. The same key with a different request is rejected. | Partial unique index + request comparison |
| G7 | **Legal state transitions only.** | Transition trigger + CHECK constraints |

**Not promised.**

- **Exactly-once side effects.** A paused worker and its replacement may both execute the job body. Fencing rejects the stale worker's settlement *in this system*; it cannot un-send an email. Handlers must use the stable `job_id` as an idempotency key toward external systems, and should pass `fence` to any resource that can reject stale writers.
- **Ordering.** Within a queue, jobs are claimed in best-effort `run_at` order; nothing is promised across queues. Priority is expressed by claiming from an ordered list of queues.
- **Hard real-time dispatch.** Dispatch delay is measured and reported, not guaranteed.
- **Idempotency forever.** Idempotency keys are honoured only for as long as the job row exists (the retention period, §6.13).

---

## 3. Architecture

```
                       +-------------------------+
  jobctl / clients --> |    schedulerd  (x N)    |   stateless
  SchedulerService     |  - gRPC API             |
                       |  - reaper loop          |
                       |  - materializer loop    |
                       |  - retention loop       |
                       |  - gauge collector      |
                       |  - wakeup hub           |
                       +------------+------------+
                                    | pgx pool
                                    v
                       +-------------------------+
                       |       PostgreSQL        |   source of truth:
                       | jobs, attempts,         |   queue, leases,
                       | schedules, exec_log*    |   fences, history
                       +-------------------------+
                                    ^
                 WorkerService: Claim / Heartbeat / Complete / Fail / Release
                                    |
          +-------------------------+-------------------------+
          |                         |                         |
   +------+------+          +-------+-----+           +-------+-----+
   |  worker #1  |          |  worker #2  |    ...    |  worker #K  |
   |  S slots    |          |             |           |             |
   +-------------+          +-------------+           +-------------+

  /metrics on every process --> Prometheus --> Grafana
  cmd/chaos: seeded fault controller + invariant checker + shrinker
  * exec_log exists only when chaos mode is enabled
```

- **Stateless schedulerd.** Any instance can die, and you can run several. There is no leader election: row locks (`FOR UPDATE SKIP LOCKED`) and unique constraints do the coordinating. A restart needs no recovery step.
- **Pull-based workers.** A worker claims only as many jobs as it has free slots, which gives natural backpressure.
- **Invariants live in the database.** Constraints and triggers make a logic bug fail loudly at the statement that caused it. Go code maps database errors to API errors and never re-implements those checks.

---

## 4. Data model

All schema lives in numbered `goose` migrations under `migrations/`, embedded in the binary.

### 4.1 Tables

```sql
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
  attempt          INT         NOT NULL DEFAULT 0,   -- attempts consumed toward max_attempts
  max_attempts     INT         NOT NULL DEFAULT 5 CHECK (max_attempts >= 1),
  fence            BIGINT      NOT NULL DEFAULT 0,   -- +1 on every claim, never reset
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

-- One row per claim. Never deleted except by cascade from jobs.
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

-- Test instrumentation. Created by migration, written only when chaos mode is on.
CREATE TABLE exec_log (
  seq     BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  job_id  BIGINT      NOT NULL,
  fence   BIGINT      NOT NULL,
  worker  TEXT        NOT NULL,
  event   TEXT        NOT NULL CHECK (event IN ('start', 'settle_rejected')),
  detail  TEXT,
  at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
```

Notes:

- `schedule_id ... ON DELETE SET NULL` together with `fire_at_needs_schedule`: deleting a schedule keeps its historical jobs, and `fire_at` remains as a record. Schedules are disabled, not deleted, in normal operation.
- `attempt` counts attempts consumed toward `max_attempts`. Graceful releases refund it (§6.7) and `RequeueDead` resets it. `fence` counts claims and is never reset. The two differ on purpose.

### 4.2 Indexes

```sql
-- G6
CREATE UNIQUE INDEX jobs_idem ON jobs (queue, idempotency_key) WHERE idempotency_key IS NOT NULL;
-- G5 (NULLs are distinct, so ad-hoc jobs never conflict)
CREATE UNIQUE INDEX jobs_schedule_slot ON jobs (schedule_id, fire_at);
-- claim hot path: equality on queue, range seek on run_at. Never put a non-equality column first.
CREATE INDEX jobs_claim ON jobs (queue, run_at, id) WHERE state = 'ready';
-- reaper
CREATE INDEX jobs_lease ON jobs (lease_until) WHERE state = 'running';
-- retention
CREATE INDEX jobs_retention ON jobs (finished_at) WHERE state IN ('succeeded', 'cancelled');
-- G3
CREATE UNIQUE INDEX attempts_one_success ON attempts (job_id) WHERE outcome = 'succeeded';
-- at most one open attempt per job
CREATE UNIQUE INDEX attempts_one_open ON attempts (job_id) WHERE outcome IS NULL;
-- materializer
CREATE INDEX schedules_due ON schedules (next_fire_at) WHERE enabled;
```

Set per-table autovacuum on `jobs` in a migration: `autovacuum_vacuum_scale_factor = 0.02` and `autovacuum_analyze_scale_factor = 0.02`. Log the values you chose in `docs/decisions.md`.

### 4.3 State machine

```
                 +----------- claim (fence+1) -----------+
                 |                                       v
  submit ---> READY <--- fail(retry) / expire / release --- RUNNING --- complete ---> SUCCEEDED
               |  ^                                        |
               |  |                                        | fail(exhausted or permanent)
               |  |                                        | expire(exhausted)
               |  |                                        | release(over cap and exhausted)
               |  |                                        v
               |  +----------- requeue (manual) ---------- DEAD
               |
               +--- cancel ---> CANCELLED
```

### 4.4 Triggers

```sql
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

  -- the fence moves only on a claim, and by exactly one
  IF OLD.state = 'ready' AND NEW.state = 'running' THEN
    IF NEW.fence <> OLD.fence + 1 THEN
      RAISE EXCEPTION 'claim must bump fence by 1' USING ERRCODE = '23514';
    END IF;
  ELSIF NEW.fence <> OLD.fence THEN
    RAISE EXCEPTION 'fence changed outside claim' USING ERRCODE = '23514';
  END IF;

  RETURN NEW;
END $$ LANGUAGE plpgsql;

CREATE TRIGGER jobs_enforce BEFORE UPDATE ON jobs FOR EACH ROW EXECUTE FUNCTION jobs_enforce();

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

CREATE TRIGGER attempts_enforce BEFORE UPDATE ON attempts FOR EACH ROW EXECUTE FUNCTION attempts_enforce();
```

**Error mapping in the store layer.** `23514`/`23502`/`23503` → `ErrInternalInvariant`, logged at error level with the SQL and parameters, never retried. `40P01`/`40001` → retried by the transaction helper (§16.4). Idempotent submission does **not** depend on catching `23505` (§6.1).

---

## 5. Time and randomness

Every time-dependent statement uses `:now`. In this document `:now` is shorthand for `coalesce($N::timestamptz, now())`, where `$N` comes from the injected clock:

```go
package clock

// Clock supplies the SQL time override. Production returns nil, so the database clock wins
// and worker clock skew cannot matter. Tests return a virtual instant.
type Clock interface {
    SQLNow() *time.Time
}
```

Backoff jitter takes a random fraction `u ∈ [0, 1)` from an injected `Rand` interface, so model tests are fully deterministic.

Worker-side lease accounting uses Go's monotonic clock (`time.Now()` differences) and never compares wall-clock times with the server.

---

## 6. Core protocols

Every statement in this section is a single round trip, unless the section says otherwise. A CTE that takes row locks is written `AS MATERIALIZED` so the planner cannot inline it.

**Lock order rule.** Any statement that touches both tables locks the `jobs` row before the `attempts` row. In settlement CTEs this is guaranteed because the `attempts` update reads from the `jobs` update's `RETURNING`.

### 6.1 SubmitJob

Validate the request before any SQL runs. `queue` and `kind` must match `^[a-z0-9_.-]{1,64}$`. `payload` must be valid JSON within the size limit (§15). `max_attempts` must be in `[1, 100]`.

```sql
INSERT INTO jobs (queue, kind, payload, run_at, max_attempts, idempotency_key)
VALUES ($1, $2, $3, coalesce($4, :now), $5, $6)
ON CONFLICT (queue, idempotency_key) WHERE idempotency_key IS NOT NULL DO NOTHING
RETURNING *;
```

If no row is returned, load the existing row by `(queue, idempotency_key)`:

- `kind`, `payload` (JSONB equality) and `max_attempts` all match → return it with `deduplicated = true`.
- Otherwise → `ALREADY_EXISTS`, with reason `IDEMPOTENCY_KEY_REUSED`.

A successful insert wakes the local wakeup hub (§6.12).

### 6.2 Claim

`Claim` takes an ordered list of queues. For each queue in order, while free slots remain, run one statement with `$2 = remaining`:

```sql
WITH picked AS MATERIALIZED (
  SELECT id FROM jobs
  WHERE queue = $1 AND state = 'ready' AND run_at <= :now
  ORDER BY run_at, id
  LIMIT $2
  FOR UPDATE SKIP LOCKED
), claimed AS (
  UPDATE jobs j
  SET state       = 'running',
      attempt     = j.attempt + 1,
      fence       = j.fence + 1,
      lease_owner = $3,
      lease_until = :now + make_interval(secs => $4)
  FROM picked
  WHERE j.id = picked.id
  RETURNING j.id, j.queue, j.kind, j.payload, j.fence, j.attempt, j.max_attempts, j.run_at
), opened AS (
  INSERT INTO attempts (job_id, fence, worker, claimed_at)
  SELECT id, fence, $3, :now FROM claimed
)
SELECT * FROM claimed;
```

- `max_jobs` is capped by server config whatever the worker asks for.
- The response carries the lease **duration**, never an absolute deadline.
- `sched_dispatch_delay_seconds{queue}` observes `claimed_at - run_at` for every claimed job, computed from values the statement returns.

### 6.3 Heartbeat (batched)

```sql
WITH locked AS MATERIALIZED (
  SELECT j.id
  FROM jobs j
  JOIN unnest($1::bigint[], $2::bigint[]) AS h(id, fence) ON j.id = h.id
  WHERE j.fence = h.fence AND j.state = 'running'
  ORDER BY j.id
  FOR UPDATE OF j
)
UPDATE jobs j
SET lease_until = :now + make_interval(secs => $3)
FROM locked
WHERE j.id = locked.id
RETURNING j.id;
```

Every input `(id, fence)` that is not returned is reported in `lost`. The `ORDER BY ... FOR UPDATE` takes locks in id order, so overlapping batches cannot deadlock; sorting the input array alone would not guarantee that. Batch size is capped by server config. The worker keeps at most one heartbeat in flight, with an RPC deadline shorter than the heartbeat interval.

### 6.4 Settlement: the shared shape

`Complete`, `Fail` and `Release` all follow the same flow, inside one transaction:

```
  1. UPDATE jobs ... WHERE id=$job AND fence=$fence AND state='running' RETURNING id, fence
  2. UPDATE attempts SET outcome=<o>, settled_at=:now
       FROM (1) WHERE job_id, fence match AND outcome IS NULL
  3. SELECT (count of 1), (count of 2)

  count1=1, count2=1  -> applied            -> OK, replayed=false
  count1=1, count2=0  -> invariant broken   -> ROLLBACK, ErrInternalInvariant
  count1=0            -> SELECT outcome FROM attempts WHERE job_id=$job AND fence=$fence
                           no row               -> NOT_FOUND (fence was never issued)
                           outcome = <o>        -> OK, replayed=true
                           outcome IS NULL      -> ROLLBACK, ErrInternalInvariant
                           any other outcome    -> STALE_FENCE
```

On `STALE_FENCE`: increment `sched_settle_rejected_total{rpc}`, and in chaos mode insert an `exec_log` row (`settle_rejected`, with the requested and recorded outcomes in `detail`) in the same transaction. On a replay: increment `sched_settle_replayed_total{rpc}` and nothing else.

This lookup is correct forever, because a recorded outcome is immutable (trigger) and is keyed by the exact attempt.

### 6.5 Complete

```sql
WITH j AS (
  UPDATE jobs
  SET state = 'succeeded', result = $3, finished_at = :now,
      lease_owner = NULL, lease_until = NULL
  WHERE id = $1 AND fence = $2 AND state = 'running'
  RETURNING id, fence
), a AS (
  UPDATE attempts t
  SET outcome = 'succeeded', settled_at = :now
  FROM j
  WHERE t.job_id = j.id AND t.fence = j.fence AND t.outcome IS NULL
  RETURNING t.job_id
)
SELECT (SELECT count(*) FROM j) AS jobs_n, (SELECT count(*) FROM a) AS attempts_n;
```

Edge case: a worker that is only *slow* (its lease has expired but the reaper has not run yet, so the fence is unchanged) can still complete. That is correct, because nobody else is running the job.

### 6.6 Fail

`$5` is `permanent`. `$6` is the jitter fraction `u`. `$7` and `$8` are the backoff base and cap in seconds. The backoff is full jitter, `u * min(cap, base * 2^(attempt-1))`, computed against the row's own `attempt`.

```sql
WITH j AS (
  UPDATE jobs
  SET state = (CASE WHEN $5 OR attempt >= max_attempts THEN 'dead' ELSE 'ready' END)::job_state,
      run_at = CASE WHEN $5 OR attempt >= max_attempts THEN run_at
                    ELSE :now + make_interval(secs => $6 * least($8, $7 * power(2, attempt - 1)))
               END,
      finished_at = CASE WHEN $5 OR attempt >= max_attempts THEN :now END,
      last_error  = $3,
      lease_owner = NULL, lease_until = NULL
  WHERE id = $1 AND fence = $2 AND state = 'running'
  RETURNING id, fence, state
), a AS (
  UPDATE attempts t
  SET outcome = 'failed', settled_at = :now
  FROM j
  WHERE t.job_id = j.id AND t.fence = j.fence AND t.outcome IS NULL
  RETURNING t.job_id
)
SELECT (SELECT count(*) FROM j), (SELECT count(*) FROM a), (SELECT state FROM j);
```

Truncate `last_error` to the configured limit before binding it. When the new state is `dead`, increment `sched_dead_total{queue}`; otherwise increment `sched_retries_total{queue}`.

### 6.7 Release (graceful shutdown)

`$3` is the release cap (default 10). While `release_count < cap`, a release refunds the attempt. After that, a release counts as an ordinary failed attempt, so rolling restarts cannot loop a job forever. Crashes and OOM kills never reach `Release`: they go through the reaper, which never refunds.

```sql
WITH j AS (
  UPDATE jobs
  SET state = (CASE WHEN release_count >= $3 AND attempt >= max_attempts
                    THEN 'dead' ELSE 'ready' END)::job_state,
      attempt       = CASE WHEN release_count < $3 THEN attempt - 1 ELSE attempt END,
      release_count = release_count + 1,
      run_at        = :now,
      finished_at   = CASE WHEN release_count >= $3 AND attempt >= max_attempts THEN :now END,
      lease_owner   = NULL, lease_until = NULL
  WHERE id = $1 AND fence = $2 AND state = 'running'
  RETURNING id, fence
), a AS (
  UPDATE attempts t
  SET outcome = 'released', settled_at = :now
  FROM j
  WHERE t.job_id = j.id AND t.fence = j.fence AND t.outcome IS NULL
  RETURNING t.job_id
)
SELECT (SELECT count(*) FROM j), (SELECT count(*) FROM a);
```

Every `SET` expression reads the row's pre-update values, which is standard PostgreSQL behaviour. The `CASE` arms rely on that.

### 6.8 Reaper

The reaper runs on every instance, every `reaper_interval` (default 1 s), with a batch of up to 200 jobs. It loops while a batch comes back full.

```sql
WITH expired AS MATERIALIZED (
  SELECT id FROM jobs
  WHERE state = 'running' AND lease_until < :now
  ORDER BY lease_until
  LIMIT $1
  FOR UPDATE SKIP LOCKED
), j AS (
  UPDATE jobs
  SET state = (CASE WHEN attempt >= max_attempts THEN 'dead' ELSE 'ready' END)::job_state,
      run_at      = :now,
      last_error  = 'lease expired',
      finished_at = CASE WHEN attempt >= max_attempts THEN :now END,
      lease_owner = NULL, lease_until = NULL
  FROM expired
  WHERE jobs.id = expired.id
  RETURNING jobs.id, jobs.queue, jobs.fence, jobs.state
), a AS (
  UPDATE attempts t
  SET outcome = 'expired', settled_at = :now
  FROM j
  WHERE t.job_id = j.id AND t.fence = j.fence AND t.outcome IS NULL
  RETURNING t.job_id
)
SELECT j.id, j.queue, j.state, (SELECT count(*) FROM a) AS attempts_n FROM j;
```

If `attempts_n` differs from the number of `j` rows, roll back and raise `ErrInternalInvariant`. The reaper does not bump the fence. A stale worker's later settlement finds `outcome = 'expired'` for its attempt and gets `STALE_FENCE`. The reaper increments `sched_lease_expired_total{queue}` and wakes the hub for every row it returns to `ready`.

### 6.9 The frozen-worker scenario

```
Worker A          schedulerd / PostgreSQL                      Worker B
   | Claim ------> job 42: fence=1, attempts(42,1) open
   | (SIGSTOP)
   |               lease expires
   |               reaper: job ready, attempts(42,1)=expired
   |                                                   <------ Claim
   |               job 42: fence=2, attempts(42,2) open ---->  |
   |                                                   <------ Complete(42, 2)
   |               job succeeded, attempts(42,2)=succeeded --> OK
   | (SIGCONT)
   | Complete(42,1)->  0 rows; attempts(42,1)=expired != succeeded
   |  <-------------- STALE_FENCE
   | cancel ctx, drop
```

Both A and B ran the body (at-least-once), but only B's result was committed (G2).

### 6.10 The lost-response scenario (G4)

```
Worker A  Fail(42,1) -------> applied: attempts(42,1)=failed, job ready
          <--X response lost
          Worker B claims fence=2 and completes: attempts(42,2)=succeeded
Worker A  Fail(42,1) retry -> 0 rows; attempts(42,1)=failed == failed -> OK, replayed=true
```

The single-column `settled_fence` design answered `STALE_FENCE` here. This is the bug that motivated the `attempts` table. It must have a dedicated regression test (§17).

### 6.11 CancelJob and RequeueDead

```sql
-- CancelJob
UPDATE jobs SET state = 'cancelled', finished_at = :now
WHERE id = $1 AND state = 'ready'
RETURNING id;
```

If no row is updated, look up the state. Missing → `NOT_FOUND`. Already `cancelled` → OK (idempotent). Anything else → `FAILED_PRECONDITION`.

```sql
-- RequeueDead
UPDATE jobs
SET state = 'ready', attempt = 0, release_count = 0, run_at = :now, finished_at = NULL
WHERE id = ANY($1) AND state = 'dead'
RETURNING id;
```

`fence` is never reset, and `last_error` and the attempt history are kept. The response lists which ids were requeued and which were not dead. If someone forgets to reset `attempt`, the `ready_has_attempts_left` CHECK fails at this statement, rather than poisoning a later batched claim.

### 6.12 Long-poll Claim and the wakeup hub

The server never holds a database connection while waiting, and idle workers never poll the database in a tight loop.

1. Run the claim once.
2. If it returns zero rows and `wait > 0`, release the connection and block on the in-process wakeup hub under `context.WithTimeout(min(wait, max_wait))`.
3. The hub is signalled by local submits, reaper requeues, materializer inserts, and a per-instance ticker with jitter (default 250 ms). The ticker covers jobs that become eligible as time passes (backoff, `run_at` in the future) and events on other instances.
4. Waiters are woken per queue. Signals are coalesced, so a burst of submits triggers one claim retry per waiter, not one per submit.
5. A woken waiter retries the claim once, then waits again if it still has time left.
6. On server shutdown, waiters return an empty response immediately.

`LISTEN/NOTIFY` is out of scope unless benchmark E9 shows the ticker's wake-up latency is a problem. If it is, log that as a decision with numbers.

### 6.13 Schedules and the materializer

**API.** `UpsertSchedule` (by `name`) and `SetScheduleEnabled`. An upsert that changes `interval_seconds` keeps `next_fire_at` unless the request sets it.

**Materializer loop.** It runs on every instance every `materializer_interval` (default 1 s), each pass in one transaction:

```sql
SELECT * FROM schedules
WHERE enabled AND next_fire_at <= :now
ORDER BY next_fire_at
LIMIT 50
FOR UPDATE SKIP LOCKED;
```

For each schedule, the due slots are `s_k = next_fire_at + k * interval` for every `s_k <= now`, with `k = 0..n-1`. Let `last = s_{n-1}`.

| Policy | Jobs created | New `next_fire_at` |
|---|---|---|
| `skip` | `last` only if `n = 1` (on time), otherwise none | `last + interval` |
| `fire_once` | `last` | `last + interval` |
| `catch_up` | every `s_k`, at most `max_catch_up` (default 100) of the most recent | `last + interval` |

Compute `n` arithmetically; never loop slot by slot over an unbounded gap. Insert each job like this:

```sql
INSERT INTO jobs (queue, kind, payload, max_attempts, run_at, schedule_id, fire_at)
VALUES ($1, $2, $3, $4, $5, $6, $5)
ON CONFLICT (schedule_id, fire_at) DO NOTHING;
```

Then update `next_fire_at` and commit. Correctness lives in the unique index, not in the lock: if two instances somehow handle the same slot, the second insert is a no-op.

### 6.14 Retention

Every `retention_interval` (default 1 min), delete terminal rows in batches:

```sql
DELETE FROM jobs WHERE id IN (
  SELECT id FROM jobs
  WHERE state IN ('succeeded', 'cancelled') AND finished_at < :now - make_interval(secs => $1)
  ORDER BY finished_at
  LIMIT $2
);
```

`dead` jobs are never deleted automatically. The `attempts` rows cascade. The retention period is the idempotency window, and the README must say so.

---

## 7. gRPC API

Protobuf lives in `proto/jobsched/v1/`, managed with `buf` (lint with the `STANDARD` rules, plus a breaking-change check in CI). Generated code goes to `gen/` and is committed.

The full service definition is [`proto/jobsched/v1/jobsched.proto`](../proto/jobsched/v1/jobsched.proto); it matches the brief field for field, plus a `go_package` option.

**Status codes.** Map store errors to gRPC only in the server package.

| Condition | Code | `ErrorInfo.reason` |
|---|---|---|
| Invalid input | `INVALID_ARGUMENT` | `VALIDATION` |
| Unknown job or fence | `NOT_FOUND` | `NOT_FOUND` |
| Stale settlement | `FAILED_PRECONDITION` | `STALE_FENCE` |
| Cancel on non-ready job | `FAILED_PRECONDITION` | `NOT_CANCELLABLE` |
| Idempotency key reused with a different request | `ALREADY_EXISTS` | `IDEMPOTENCY_KEY_REUSED` |
| DB unavailable or statement timeout | `UNAVAILABLE` | `STORE_UNAVAILABLE` |
| Invariant violation | `INTERNAL` | `INVARIANT` |

Every RPC has a server-side deadline. `statement_timeout` and `idle_in_transaction_session_timeout` are set on every pool connection. The server registers the standard gRPC health service.

---

## 8. Worker

Workers are a library (`pkg/worker`) plus an example binary (`cmd/worker`) with `noop`, `sleep` and `fail` handlers for benchmarks and chaos.

### 8.1 Handler contract

```go
type Job struct {
    ID          int64  // stable across attempts: use as the idempotency key toward external systems
    Fence       int64  // increases on every attempt: pass to resources that can reject stale writers
    Attempt     int32
    MaxAttempts int32
    Queue, Kind string
    Payload     []byte
}

type Handler func(ctx context.Context, job Job) (result []byte, err error)

// Wrap an error with Permanent to skip retries and go straight to dead.
func Permanent(err error) error
```

- A `nil` error leads to `Complete`. An error leads to `Fail`. `errors.As` to the permanent type sets `permanent = true`.
- A handler panic is recovered, logged with its stack, and turned into a non-permanent `Fail`.
- An unknown `kind` is a permanent `Fail` with the error `"unknown kind"`.
- Handlers must return promptly when `ctx` is cancelled.

### 8.2 Slots and claiming

- `S` slots, implemented as a semaphore. The claim loop asks for exactly `S - in_use` jobs, waits on a slot release when none are free, and long-polls with `wait` when the queue is empty.
- Each job runs in its own goroutine with a context derived from the worker root context and cancelled on lease loss.
- There are no unbounded queues anywhere in the worker.

### 8.3 Lease accounting

- Record a monotonic `t0` **before** sending `Claim`. Each job's local deadline is `t0 + lease`. The server's lease started after `t0`, so the worker always believes its lease ends first.
- Send one batched heartbeat for all running jobs every `lease/3`. On success, every job not in `lost` gets `local_deadline = t_send + lease`.
- If a job is reported `lost`, or its local deadline passes without a successful heartbeat, cancel its context, increment `worker_lease_lost_total`, and **never settle it**.
- Lease length is server config, default 30 s. Benchmark E4 measures the tradeoff.

### 8.4 Settling

- Retry `Complete`, `Fail` or `Release` with jittered exponential backoff until one of: OK (including a replay), `STALE_FENCE`, `NOT_FOUND`, or a give-up timeout of `2 * lease`. Replay detection makes these retries safe.
- `STALE_FENCE` is logged at warn level, with `job_id`, `fence` and `attempt`. It is never treated as a worker error.

### 8.5 Shutdown

On `SIGTERM`/`SIGINT`, stop claiming and wait up to `grace` (default 20 s) for running handlers. Then cancel the remaining contexts and `Release` those jobs. Exit once every settlement has resolved or timed out.

---

## 9. schedulerd

- Every background loop (reaper, materializer, retention, gauge collector, hub ticker) is owned by an `errgroup` and stops on context cancellation. Each loop applies jitter to its own interval.
- Every loop is safe to run on every instance at once.
- Graceful shutdown stops accepting new RPCs, returns empty responses to long-polls, drains in-flight RPCs up to a deadline, stops the loops, and closes the pool.
- `--migrate` applies migrations under goose's advisory-lock session locker, so several instances can start together safely.
- `--chaos-mode` enables `exec_log` writes and the fault-injection server interceptor (§12.3). It refuses to start unless `JOBSCHED_ALLOW_CHAOS=1` is also set.

---

## 10. Failure modes

| Failure | Behaviour | Why it is safe | Test |
|---|---|---|---|
| Worker `kill -9` | Lease expires, reaper requeues, another worker runs the job | G1 | Chaos: kill |
| Worker `SIGSTOP` then resume | Replacement settles; resumed worker gets `STALE_FENCE` | G2 | Chaos: freeze; model |
| Worker to scheduler partition | Worker stops at its local deadline, before the server expires the lease | §8.3 | Chaos: drop/delay |
| Settlement response lost | Retry answered OK with `replayed=true` | G4 | Chaos: drop responses; model; regression §6.10 |
| schedulerd crash | Clients retry against another instance | Stateless | Chaos: kill schedulerd |
| PostgreSQL restart or pause | RPCs fail and are retried; some leases expire; jobs rerun | G1 | Chaos: restart/pause PG |
| Slow database | More lease expiry and reruns, visible in metrics | Statement timeout, backoff | Bench: latency |
| Duplicate submit | Original job returned | G6 | Unit, model |
| Two instances materialize one slot | Second insert is a no-op | G5 | Concurrent integration |
| Poison job | Retries with backoff, then `dead` | `max_attempts` | Unit |
| Worker clock skew | Irrelevant: DB time plus monotonic durations | §5 | Review |
| Reaper vs settlement race | Row lock on `jobs`, then fence and state checks; exactly one wins | Lock order rule | Concurrent integration |
| Overlapping heartbeat batches | Locks in id order; one heartbeat in flight; retry on `40P01` | No lock cycles | Concurrent integration |
| Many future-dated ready jobs | Exact `(queue, run_at)` seek | Index shape | `EXPLAIN` regression |
| Many idle long-polling workers | No connection held while waiting | Hub | E9 |
| Bad requeue | CHECK fails at the requeue statement | `ready_has_attempts_left` | Unit |

**Known limitation, to be stated in the README:** with a single PostgreSQL node, losing the database means no progress until it returns.

---

## 11. Observability

### 11.1 Metrics

| Metric | Type | Meaning |
|---|---|---|
| `sched_jobs_submitted_total{queue}` | counter | Accepted submissions (deduplicated submits excluded) |
| `sched_jobs_deduplicated_total{queue}` | counter | Idempotent resubmits |
| `sched_claim_duration_seconds` | histogram | Claim statement latency |
| `sched_dispatch_delay_seconds{queue}` | histogram | `claimed_at - run_at`. **Headline latency metric.** |
| `sched_jobs{queue,state}` | gauge | Rows per state, sampled by the gauge collector |
| `sched_lease_expired_total{queue}` | counter | Reaper expiries |
| `sched_settle_rejected_total{rpc}` | counter | Stale settlements rejected |
| `sched_settle_replayed_total{rpc}` | counter | Retried settlements answered as replays |
| `sched_retries_total{queue}` / `sched_dead_total{queue}` | counter | Retry pressure |
| `sched_schedule_fired_total{policy}` | counter | Materialized jobs |
| `sched_invariant_violations_total` | counter | Must stay at zero |
| `db_pool_acquire_seconds` | histogram | Pool contention |
| `worker_slots_in_use` | gauge | Saturation |
| `worker_job_duration_seconds{kind}` | histogram | Handler runtime |
| `worker_lease_lost_total` | counter | Jobs abandoned mid-run |

Plus standard Go runtime and gRPC server metrics. Every process exposes `/metrics`, `/healthz` and `/readyz` on a separate HTTP port.

### 11.2 Dashboard and alerts

- **Grafana dashboard JSON** in `deploy/grafana/`, provisioned automatically. Panels: queue depth by state, dispatch delay p50/p99, claims/s and completions/s, lease expiries, settle rejects vs replays, worker slot saturation, pool acquire time, invariant violations.
- **Prometheus rules** in `deploy/prometheus/rules.yml`: invariant violations > 0; dead-job growth; dispatch delay p99 above a threshold; lease expiries sustained outside chaos.

### 11.3 Logs

Use `log/slog` with JSON output. Every job-related line carries `job_id`, `fence`, `attempt`, `queue` and `worker_id`. Never log payloads or results above debug level.

---

## 12. Testing

### 12.1 L0: unit and integration

- **Store tests run against real PostgreSQL** (`testcontainers-go`, using the same major version as compose). Each test gets its own database, created from a migrated template database.
- **Concurrency tests:**
  - 100 goroutines claim from one queue: no double claims.
  - Reaper and settlement race on the same row: exactly one wins and the invariants hold.
  - Overlapping heartbeat batches in random order: no deadlock error escapes the retry helper.
  - Two materializers on the same schedules: no duplicate slots.
- **`EXPLAIN` regression.** With 50,000 future-dated ready rows plus 100 due rows in one queue, `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON)` of the claim statement uses `jobs_claim` and touches a small, bounded number of buffers. Assert a threshold and log it in `docs/decisions.md`.
- Every test runs under `-race`, with `goleak.VerifyTestMain` in every package that starts goroutines.

### 12.2 L1: deterministic model-based tests

These use `pgregory.net/rapid` state machines against a real database, with the virtual clock and a seeded `Rand`. The model is an in-memory map of jobs and attempts.

**Actions:** `Submit` (with and without idempotency keys, including key reuse), `Claim(worker, n, queues)`, `Heartbeat(worker)`, `Complete/Fail/Release(job, fence)` with both current and stale fences, `ReplaySettle` (resend a past settlement exactly), `AdvanceClock(d)`, `Reap`, `Materialize`, `Cancel`, `RequeueDead`, `UpsertSchedule`.

After every action, compare every row of `jobs` and `attempts` with the model and check §12.4. Failures replay exactly and shrink automatically.

### 12.3 L2: seeded chaos against real processes

`cmd/chaos` starts PostgreSQL (in Docker), two schedulerd instances and K workers (as subprocesses), all in chaos mode. It submits a workload and drives a **fault schedule** that is a pure function of the seed:

| Fault | Mechanism |
|---|---|
| Kill worker or schedulerd | `SIGKILL`, then restart |
| Freeze worker | `SIGSTOP` for d, then `SIGCONT` |
| Drop request | Worker client interceptor fails the call before sending |
| Drop response | schedulerd server interceptor runs the handler, commits, then returns `UNAVAILABLE` |
| Delay | Either interceptor sleeps d |
| Restart PostgreSQL | `docker restart` |
| Pause PostgreSQL | `docker pause` for d, then `docker unpause` |

Interceptor rules are seeded and configured through flags. When the schedule ends, the harness waits for a settle period and checks every invariant.

**Honest scoping:** OS scheduling and network timing are not deterministic. A seed reproduces a failure *with some probability*, so the harness replays a failing seed R times (default 20) and reports the reproduction rate.

**Shrinking (ddmin):**

```
shrink(schedule):
    n = 2
    while len(schedule) >= 2:
        reduced = false
        for chunk in split(schedule, n):
            candidate = schedule without chunk
            if fails(candidate):            # any of k replays violates an invariant
                schedule = candidate
                n = max(n - 1, 2)
                reduced = true
                break
        if not reduced:
            if n >= len(schedule): break
            n = min(len(schedule), 2 * n)
    return schedule
```

The shrinker also shrinks job count and run duration. Its output is `minimal.schedule.json` plus a markdown report, ready to paste into `docs/findings.md`.

Workers in chaos mode append one JSON line per settlement response to a log file: `job_id`, `fence`, the outcome sent, the response code, and `replayed`.

### 12.4 Invariants

| ID | Invariant | Source |
|---|---|---|
| I1 | After faults stop and the settle period ends, every submitted job is terminal | `jobs` |
| I2 | At most one `succeeded` attempt per job; if the job is `succeeded`, that attempt's fence equals `jobs.fence` | index + query |
| I3 | At most one job per `(schedule_id, fire_at)` | index |
| I4 | `attempt` within bounds, legal transitions only | CHECK + trigger |
| I5 | `fence` changes only on claim, by +1 | trigger |
| I6 | `running` ⇔ lease columns set | CHECK |
| I7 | `running` ⇔ exactly one open attempt, and its fence equals `jobs.fence`; not running ⇒ no open attempt | query |
| I8 | A job's attempt fences are exactly `{1..jobs.fence}` | query |
| I9 | No worker ever received `STALE_FENCE` for `(job, fence)` when `attempts.outcome` equals the outcome that worker sent | worker settle log + `attempts` |
| I10 | `sched_invariant_violations_total` is 0 on every instance | `/metrics` |

The query-based invariants (I2, I7, I8) live in one place, `internal/invariants`, and are shared by L1, L2 and an opt-in `jobctl check` command.

### 12.5 CI (GitHub Actions)

- On every push and PR: `buf lint`, `buf breaking` (against main), `golangci-lint`, `go vet`, `go test -race ./...` (including integration and L1 with a fixed seed set), an L2 smoke run with fixed seeds and a short duration, and a Docker build.
- Nightly and manual: a long L2 sweep over random seeds. Any failing schedule, together with its shrunk version, is uploaded as an artifact.

---

## 13. Benchmarks

**Environment disclosure** goes into `docs/benchmarks.md` next to every result: CPU, RAM, disk, OS, PostgreSQL version and non-default settings, process counts, Go version. Run each experiment at least 3 times and report the median and the spread. Use the `noop` and `sleep` handlers, so the measurement covers the scheduler rather than job bodies.

`cmd/bench` drives load and records results. `pprof` endpoints are on the metrics port. Use `pg_stat_statements` and `EXPLAIN (ANALYZE, BUFFERS)` for SQL.

| ID | Experiment | Variable | Reports |
|---|---|---|---|
| E1 | Throughput scaling | workers 1, 4, 16, 64 | jobs/s, dispatch delay p50/p99 |
| E2 | Claim batching | batch 1, 10, 50, 200 | claims/s, DB CPU, p99 delay |
| E3 | Heartbeat batching | per-job vs per-worker | DB writes/s, CPU |
| E4 | Lease length | 5, 15, 30, 60 s | recovery time after `kill -9`, false expiries under load |
| E5 | Scheduler fan-out | 1, 2, 4 schedulerd | claim contention, throughput |
| E6 | Soak | 1 h steady load | table and index size, autovacuum activity, delay drift |
| E7 | Overload | submit rate above capacity | queue growth, delay, no collapse |
| E8 | Optimisation | one profile-found hotspot | before/after numbers |
| E9 | Idle long-poll | 0, 16, 64, 256 idle workers | DB queries/s, pool acquire time, wake-up latency |
| E10 | Attempts table cost | attempts table vs a build with claim-time insert disabled | claims/s, WAL bytes per job |

E3 needs a per-job heartbeat mode and E10 needs the claim-time insert disabled, which means E10 breaks the invariants. Both switches live only in `cmd/bench` builds behind the `bench` build tag.

---

## 14. Repository layout

```
.
├── cmd/
│   ├── schedulerd/        # API server + background loops
│   ├── worker/            # example worker binary (noop, sleep, fail handlers)
│   ├── jobctl/            # CLI: submit, get, cancel, requeue, schedule, check
│   ├── chaos/             # fault controller, invariant checker, shrinker
│   └── bench/             # load generator and measurement driver
├── pkg/
│   └── worker/            # public worker library (slots, heartbeats, lease accounting)
├── internal/
│   ├── store/             # all SQL; the only package that imports pgx
│   ├── server/            # gRPC handlers, error mapping, interceptors
│   ├── scheduler/         # reaper, materializer, retention, gauges, wakeup hub
│   ├── clock/             # Clock and Rand interfaces + virtual implementations
│   ├── backoff/           # client-side jittered retry for workers and jobctl
│   ├── invariants/        # shared invariant queries
│   ├── config/            # flag/env config structs + validation
│   └── metrics/
├── proto/jobsched/v1/
├── gen/                   # generated protobuf code (committed)
├── migrations/            # goose SQL migrations (embedded)
├── test/
│   ├── model/             # L1 rapid state machines
│   └── chaos/             # L2 scenarios + fixed regression schedules
├── deploy/
│   ├── docker-compose.yml # postgres, schedulerd x2, workers, prometheus, grafana
│   ├── prometheus/
│   └── grafana/
├── docs/
│   ├── design.md          # this document
│   ├── decisions.md       # ADR-style log
│   ├── findings.md        # bugs found by the harness: seed, minimal schedule, fix, test
│   └── benchmarks.md
├── Makefile
├── .golangci.yml
├── buf.yaml / buf.gen.yaml
└── .github/workflows/
```

**Makefile targets:** `generate`, `lint`, `test`, `test-model`, `chaos-smoke`, `chaos-sweep`, `bench`, `up`, `down`, `migrate`.

---

## 15. Configuration defaults

All config comes from flags, each with an environment-variable equivalent (`JOBSCHED_*`), and is validated at startup. Invalid config exits non-zero with a clear message.

| Key | Default |
|---|---|
| `lease` | 30s |
| `max_claim_batch` | 100 |
| `max_heartbeat_batch` | 1000 |
| `max_wait` | 30s |
| `hub_tick` | 250ms (±20% jitter) |
| `reaper_interval` / `reaper_batch` | 1s / 200 |
| `materializer_interval` / `max_catch_up` | 1s / 100 |
| `retention_interval` / `retention_age` / `retention_batch` | 1m / 7d / 1000 |
| `backoff_base` / `backoff_cap` | 1s / 1h |
| `release_cap` | 10 |
| `default_max_attempts` | 5 |
| `payload_max_bytes` / `result_max_bytes` / `error_max_bytes` | 256 KiB / 1 MiB / 8 KiB |
| `statement_timeout` / `idle_in_tx_timeout` | 5s / 10s |
| `pool_max_conns` | 20 |
| `listen` / `metrics_listen` | `127.0.0.1:7070` / `127.0.0.1:9090` |

---

## 16. Engineering standards

### 16.1 Toolchain

- Go: latest stable, with the `toolchain` directive pinned in `go.mod`.
- PostgreSQL: latest stable major, the same version in compose, CI and testcontainers.
- Exact versions pinned for every dependency and tool. Renovate or Dependabot is enabled.
- Dependencies: `pgx/v5`, `grpc-go`, `protobuf`, `goose/v3`, `prometheus/client_golang`, `pgregory.net/rapid`, `testcontainers-go`, `go.uber.org/goleak`, `golang.org/x/sync/errgroup`. Anything else needs a `docs/decisions.md` entry.

### 16.2 Code

- `gofumpt` + `goimports`.
- `golangci-lint` with at least `errcheck`, `govet`, `staticcheck`, `revive`, `gosec`, `errorlint`, `contextcheck`, `noctx`, `unparam`, `prealloc`, `gocritic` and `misspell`. No blanket `nolint`: each exception gets a one-line justification.
- `context.Context` is the first parameter of every function that does I/O or blocks.
- No package-level mutable state. Constructors take their dependencies explicitly. Interfaces are defined by the consumer, not the producer.
- No `panic` outside `main` and impossible-state assertions.
- Errors are wrapped with `%w` and inspected with `errors.Is/As`. The store exports sentinel errors (`ErrNotFound`, `ErrStaleFence`, `ErrIdempotencyConflict`, `ErrInternalInvariant`), and only `internal/server` maps them to gRPC codes.
- Every goroutine has an owner, a way to stop, and a test proving it stops.
- Doc comments on every exported identifier.

### 16.3 SQL

- SQL lives only in `internal/store`, as named constants next to the function that runs them. Every statement is parameterised: no string-built SQL.
- Every statement is covered by an integration test.
- Migrations are forward-only and each has a test that applies it to the previous schema.

### 16.4 Transactions

- `store.WithTx(ctx, fn)` uses `READ COMMITTED`. It retries on `40P01` and `40001` up to 3 times with jitter, and never retries any other error.
- `READ COMMITTED` is sufficient because every write here is a conditional update that PostgreSQL re-checks against the latest row version after waiting on a lock. Record this reasoning in `docs/decisions.md`.

### 16.5 Tests

- Tests are table-driven where natural.
- Test names state the behaviour: `TestComplete_RetryAfterLostResponse_IsReplay`.
- No `time.Sleep` for synchronisation in L0/L1: use the virtual clock or channels.

### 16.6 Documentation

- **README:** what the system is, the guarantees and the non-promises, a quickstart (`docker compose up`, then submit and watch in Grafana), the architecture diagram, the known limitations, measured results with their environment, and links to findings.
- **`docs/decisions.md`:** every choice not fixed by this brief.
- **`docs/findings.md`:** one entry per harness-found bug, with seed, reproduction rate, minimal schedule, root cause, fix and regression test.
- License: Apache-2.0.

---

## 17. Acceptance criteria

The system is done when all of the following are green.

**Correctness tests (each one named after the behaviour it proves):**

1. `TestClaim_Concurrent_NoDoubleClaim`: 100 goroutines, 10k jobs, `-race` clean.
2. `TestComplete_StaleFenceAfterReap_Rejected`: the frozen-worker scenario, §6.9.
3. `TestSettle_RetryAfterLostResponse_IsReplay`: for each of Complete, Fail and Release.
4. `TestSettle_RetryAfterJobMovedOn_IsReplay`: the §6.10 sequence, which was the `settled_fence` bug.
5. `TestSettle_DifferentOutcomeSameFence_Stale`: Fail applied, then Complete with the same fence.
6. `TestSettle_SlowWorkerBeforeReap_Commits`.
7. `TestReap_SettleRace_ExactlyOneWins`.
8. `TestHeartbeat_OverlappingBatches_NoDeadlockEscapes`.
9. `TestRelease_OverCap_ConsumesAttemptsAndDies`.
10. `TestRequeueDead_ResetsAndClaimsInMixedBatch`.
11. `TestFail_Permanent_GoesDead` and `TestFail_Exhausted_GoesDead`, with `finished_at` set.
12. `TestSubmit_Idempotent_SameRequest` and `TestSubmit_Idempotent_DifferentRequest_Rejected`.
13. `TestMaterialize_Policies`: `skip`, `fire_once` and `catch_up` across a gap, including the cap.
14. `TestMaterialize_ConcurrentInstances_NoDuplicateSlots`.
15. `TestTriggers_RejectIllegalTransitions`, `TestTriggers_RejectFenceTamper`, `TestTriggers_AttemptOutcomeImmutable`.
16. `TestClaimPlan_FutureDatedBacklog_Bounded`: the `EXPLAIN` regression.
17. L1 model test passes for a fixed CI seed set and for 10,000 random actions locally.
18. L2 smoke: fixed seeds covering every fault type, with I1 to I10 clean.
19. Worker: lease-loss cancellation, no settlement after loss, graceful shutdown releases, panic recovery, unknown kind.

**System:**

20. `docker compose up` starts PostgreSQL, two schedulerd instances, workers, Prometheus and Grafana, with the dashboard provisioned and showing live data from `jobctl submit` and from the bench load.
21. `kill -9` on a worker during load: all jobs reach a terminal state, the lease-expiry panel shows the event, and invariants pass.
22. CI is green on main. The nightly sweep workflow exists and uploads artifacts on failure.
23. README, `docs/decisions.md`, `docs/findings.md` and `docs/benchmarks.md` exist. The benchmarks file holds real results for E1 to E10, or explicitly says which experiments have not been run yet. It never holds invented numbers.

---

## 18. Design decisions

| Decision | Alternatives | Why | Cost accepted |
|---|---|---|---|
| PostgreSQL as the queue | Redis, Kafka | One source of truth; constraints enforce invariants; transactional claim | PG is the throughput ceiling; bloat management |
| Lease + fence per claim | Lock service, leader election | No extra system; correctness is one conditional update | Handlers must tolerate duplicate execution |
| `attempts` table, one immutable row per claim | `settled_fence` column | Replay detection stays correct after later attempts; I2/G3 become constraints; gives `claimed_at` and full history | One extra insert per claim and one update per settle (measured in E10) |
| Pull-based workers with long-poll | Server push | Natural backpressure; simple failure model | Wake-up latency bounded by the hub tick |
| DB clock for leases | Worker or scheduler clock | Immune to clock skew | Depends on DB responsiveness |
| `SKIP LOCKED` batched claims | Advisory locks, single dispatcher | No coordinator | Needs batching to perform |
| Priority as ordered queues | Priority column in index | Every probe is an exact index seek | Coarse priority levels |
| Constraints and triggers | Checks in Go | Cannot be bypassed by any service bug | Logic split between SQL and Go |
| Clock override parameter | Faking `now()` in the DB | Deterministic, shrinkable store tests | Slightly noisier SQL |
| Server-computed backoff with injected jitter | Worker-computed | Workers cannot misbehave; deterministic in tests | None worth noting |
| At-least-once + idempotency keys | Exactly-once claims | The honest guarantee | Burden on handler authors |
