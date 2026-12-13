@part III | The data model | Everything jobsched knows lives in three tables, and the shape of those tables does most of the correctness work. This part walks through every column, every index and every constraint, and explains which failure each one defends against. By the end you should be able to recreate the schema from the guarantees alone. | where3

## 9. The jobs table, column by column

Start with the question a scheduler asks most often: "give me the oldest ready job in queue `emails` whose time has come". Then the second most common: "this job, at this fence, is it still running?". The `jobs` table is shaped around those two questions.

```sql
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
  finished_at      TIMESTAMPTZ
  -- plus seven CHECK constraints, Section 14
) WITH (fillfactor = 70);
```

@fig jobscols | The `jobs` columns grouped by the question they answer. The orange group is the protocol: every claim, heartbeat and settlement reads or writes those five columns.

The columns fall into six groups. **Identity and routing** (`id`, `queue`, `kind`, `payload`) are fixed at insert; a trigger forbids changing `id`, `queue`, `kind` and `created_at`. **Timing** (`run_at`, `created_at`, `finished_at`) says when the job may run and when it ended. **The protocol** (`state`, `fence`, `attempt`, `lease_owner`, `lease_until`) is what claims, heartbeats and settlements fight over. **Retry bookkeeping** (`max_attempts`, `release_count`, `last_error`) bounds retries. **Origin** (`idempotency_key`, `schedule_id`, `fire_at`) records how the job came to exist. **Outcome** (`result`) is the handler's return value, present only on success.

A few choices deserve a sentence each. `id` is a `BIGINT` identity, not a UUID: it is 8 bytes instead of 16, it sorts by insertion order (useful as the tie-break in `ORDER BY run_at, id`), and it is what workers carry around. `payload` is `JSONB` rather than `BYTEA` so operators can query it and so idempotent submission can compare two payloads semantically (`'{"a":1, "b":2}'` equals `'{"b":2,"a":1}'` in JSONB, Section 17). `state` is a PostgreSQL `ENUM`, which stores in 4 bytes and rejects typos at insert time. All timestamps are `TIMESTAMPTZ`, and every pool connection sets `timezone = UTC`.

### Why fillfactor 70

PostgreSQL never updates a row in place. An `UPDATE` writes a new version of the row (a new **tuple**) and marks the old one dead; autovacuum reclaims dead tuples later. A job row is updated at least three times in a normal life (claim, a heartbeat or two, settle), so `jobs` churns far more than an ordinary table.

`fillfactor = 70` tells PostgreSQL to fill each 8 KiB heap page only to 70% on insert, leaving 30% free. When a row is updated, the new version can then usually be written to the same page. If no indexed column changed, PostgreSQL can even skip touching the indexes entirely (a **heap-only tuple**, or HOT, update). Be honest about the limits: most of our updates *do* change an indexed column (`state` appears in three partial-index predicates, `lease_until` is indexed for the reaper), so most job updates are not HOT. The free space still keeps new versions on the same page, which means fewer pages dirtied per update and less work for vacuum. It is a cheap setting with a real but modest effect; we did not benchmark it in isolation.

## 10. The attempts table: one immutable row per claim

If `jobs` is the current state, `attempts` is the history. Every claim inserts one row; every settlement, and every expiry, fills that row's `outcome` exactly once.

```sql
CREATE TABLE attempts (
  job_id      BIGINT      NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
  fence       BIGINT      NOT NULL CHECK (fence >= 1),
  worker      TEXT        NOT NULL,
  claimed_at  TIMESTAMPTZ NOT NULL,
  outcome     TEXT        CHECK (outcome IN ('succeeded','failed','released','expired')),
  settled_at  TIMESTAMPTZ,
  PRIMARY KEY (job_id, fence),
  CONSTRAINT settled_together CHECK ((outcome IS NULL) = (settled_at IS NULL))
);
```

The primary key `(job_id, fence)` *is* the identity of an attempt. When a worker says "complete job 42 at fence 1", it is naming exactly one row of this table. That row can be in one of five states: open (`outcome IS NULL`), or closed with one of four outcomes. Once closed, a trigger makes it immutable (Section 14).

@fig attempts | Job 42's attempts after the story on the cover. Each claim adds a row; each row is closed exactly once and then frozen. The job row only ever shows the latest fence.

Why a whole table instead of a couple of columns on `jobs`? Our first design had a single `settled_fence` column. Part VII tells that story in full, but the short version is that a single column can only remember the *latest* settlement, and replay detection needs to remember *every* settlement. With `attempts`, the question "was `(42, 1)` already settled, and how?" is answered by a primary-key lookup that stays correct forever, no matter how many later attempts happened.

The table also turns two guarantees into indexes:

```sql
-- G3: at most one success per job
CREATE UNIQUE INDEX attempts_one_success ON attempts (job_id) WHERE outcome = 'succeeded';
-- at most one open attempt per job
CREATE UNIQUE INDEX attempts_one_open    ON attempts (job_id) WHERE outcome IS NULL;
```

These are **partial unique indexes**: uniqueness enforced only among rows matching the `WHERE`. A job can have many `failed` attempts but only one `succeeded`, and only one open at a time. If any code path ever tried to record a second success, PostgreSQL would reject the statement with error `23505`, and we would log it as an invariant violation (decision BC-2).

:::numbers Measured
The attempts table is not free. Benchmark E10 compared the normal build against a bench-only build that skips the attempt insert at claim time: 39,733 versus 45,527 raw claims per second (median of 3), so the insert costs about 13% of raw claim throughput. The difference in WAL bytes per claim (914 versus 855) was within noise, because the disabled build's runs ranged from 687 to 963 bytes.
:::

## 11. The state machine

A job is always in exactly one of five states. Three are terminal.

@fig states | The job state machine. Orange edges are taken by the reaper or by failure handling; the dashed edge is a manual operator action. Every other edge a buggy UPDATE might attempt is rejected by the `jobs_enforce` trigger.

`ready` means waiting to be claimed (possibly in the future, if `run_at` has not come). `running` means a worker holds a lease. `succeeded`, `dead` and `cancelled` are terminal: `finished_at` is set, and only `dead` has a way out, via an operator's `RequeueDead`.

The interesting edges are the three ways back from `running` to `ready`. A **retryable failure** goes back with a backoff delay. An **expired lease** goes back immediately, via the reaper. A **graceful release**, sent by a worker that is shutting down, goes back immediately and refunds the attempt. Each of those three also has a twin that goes to `dead` instead, when attempts are exhausted. Part VII goes through them one by one.

Six transitions are legal: `ready→running`, `running→succeeded`, `running→ready`, `running→dead`, `ready→cancelled`, `dead→ready`. Everything else (for example `succeeded→ready`, or `cancelled→running`) is rejected by a trigger before the row is written.

## 12. Two counters: attempt and fence

The most common confusion about jobsched is the difference between `attempt` and `fence`. They look alike, both start at 0 and both go up by one on a claim. They answer different questions.

`fence` counts **claims**. It goes up by exactly one on every claim and is never reset, never decremented, never touched by anything else. Its job is identity: `(job_id, fence)` names one attempt, and a higher fence always means a later claim. This is the number a stale worker is checked against.

`attempt` counts **attempts consumed toward `max_attempts`**. It goes up on a claim, but a graceful release refunds it (goes down by one, up to the release cap), and `RequeueDead` resets it to zero. Its job is budget: the job dies when `attempt` reaches `max_attempts` and something fails.

@fig counters | Job 42's two counters through a messy life. The fence climbs one step per claim, always. The attempt budget is refunded by a release and reset by a requeue, so it can go down.

If you merged them, one of two things would break. Use `fence` as the retry budget, and a rolling deploy that restarts workers ten times would kill a perfectly healthy job. Use `attempt` as the identity, and a refund would make two different claims share a number, so a stale worker could settle a job it no longer owns.

:::interview Interview lens
**"Why does your job table need both an attempt counter and a fence?"** Because they answer different questions. The fence is an identity: it increases by exactly one on every claim and never resets, so `(job_id, fence)` names one claim forever and a stale worker's fence can never match again. The attempt counter is a budget toward `max_attempts`; graceful releases refund it and an operator requeue resets it. Merge them and either refunds create duplicate identities, letting a stale worker settle someone else's attempt, or restarts burn the retry budget of healthy jobs.
:::

## 13. Indexes and why each one exists

An index is a promise that one specific query will be fast. jobsched has eight, and every one maps to a named query.

```sql
CREATE UNIQUE INDEX jobs_idem          ON jobs (queue, idempotency_key) WHERE idempotency_key IS NOT NULL; -- G6
CREATE UNIQUE INDEX jobs_schedule_slot ON jobs (schedule_id, fire_at);                                   -- G5
CREATE INDEX        jobs_claim         ON jobs (queue, run_at, id) WHERE state = 'ready';                -- claim
CREATE INDEX        jobs_lease         ON jobs (lease_until)       WHERE state = 'running';              -- reaper
CREATE INDEX        jobs_retention     ON jobs (finished_at)       WHERE state IN ('succeeded','cancelled');
CREATE UNIQUE INDEX attempts_one_success ON attempts (job_id) WHERE outcome = 'succeeded';             -- G3
CREATE UNIQUE INDEX attempts_one_open    ON attempts (job_id) WHERE outcome IS NULL;
CREATE INDEX        schedules_due      ON schedules (next_fire_at) WHERE enabled;                        -- materializer
```

The most important is `jobs_claim`, and it is worth understanding exactly why it has this shape.

@fig claimindex | The claim index. Only `ready` rows are in it at all (the partial predicate), sorted by queue, then `run_at`, then id. A claim is one seek to the start of the queue's range and a short forward scan that stops at `run_at > now`.

First, it is **partial** (`WHERE state = 'ready'`). Running and finished jobs are not in it at all. A queue that has processed ten million jobs but has fifty ready ones has an index of fifty entries. This keeps the hot index small no matter how much history accumulates.

Second, the column order is **equality first, range second**. The claim query says `queue = $1 AND run_at <= now ORDER BY run_at, id`. With `(queue, run_at, id)`, PostgreSQL seeks to the first entry for that queue and walks forward in `run_at` order; the first entries it meets are exactly the oldest due jobs, already in the order we want, and it can stop after `LIMIT` rows. If you put `run_at` first, entries for different queues would be interleaved by time, and finding the oldest *emails* job could mean skipping past thousands of *reports* jobs. The rule written in the brief is "never put a non-equality column first".

Third, `id` is in the key as a tie-break so the order is total and stable, which makes `LIMIT` deterministic and the `ORDER BY` fully satisfied by the index without a sort step.

`jobs_schedule_slot` deserves a note. In SQL, `NULL` is never equal to `NULL`, so ad-hoc jobs (with `schedule_id` and `fire_at` both NULL) never conflict with each other in this unique index. Only real schedule slots compete.

:::warn Watch out
A partial index is only used when the planner can prove the query's `WHERE` implies the index's predicate. `WHERE state = 'ready'` matches `jobs_claim`; `WHERE state = $3` with `$3 = 'ready'` passed as a parameter does not, because the planner cannot see the value when it builds a generic plan. Keep partial-index predicates as literals in the SQL text. Every jobsched hot-path query does.
:::

### Autovacuum on a churning table

Every update leaves a dead tuple behind, and dead tuples in `jobs_claim` slow the very seek we just designed. PostgreSQL's autovacuum wakes up on a table once dead tuples exceed `autovacuum_vacuum_scale_factor` of the table (default 0.2, so 20%). For a queue table that turns over constantly, 20% is far too lazy. Migration `00002` sets both the vacuum and analyze scale factors on `jobs` to 0.02 (decision D-3), so cleanup starts after 2% churn. The one-hour soak, experiment E6, is meant to show whether that keeps table and index size flat; it has not been run yet.

## 14. Constraints and triggers: invariants in the database

Here is a design rule that shapes the whole codebase: **an invariant that matters is enforced by PostgreSQL, not by Go code.** Go code maps database errors to API errors, but it never re-implements a check the database already makes. If a bug in some future handler tries to break a rule, the statement fails, loudly, at the exact line that caused it.

There are seven CHECK constraints on `jobs`:

| Constraint | Rule | What it prevents |
|---|---|---|
| `attempt_nonneg` | `attempt >= 0` | a release refunding below zero |
| `attempt_within_bounds` | `attempt <= max_attempts` | a claim past the budget |
| `running_iff_leased` | running exactly when `lease_owner` and `lease_until` are set | a running job nobody owns, or a lease on a finished job |
| `ready_has_attempts_left` | ready implies `attempt < max_attempts` | a requeue that forgot to reset `attempt` |
| `finished_iff_terminal` | terminal exactly when `finished_at` is set | a terminal job with no end time |
| `result_only_on_success` | `result` only when `succeeded` | a failed job carrying a result |
| `fire_at_needs_schedule` | `schedule_id` set implies `fire_at` set | a scheduled job with no slot |

CHECK constraints can only look at one row version. Rules about *changes* need a trigger. `jobs_enforce` runs before every update and refuses three things: changing an immutable column (`id`, `queue`, `kind`, `created_at`), an illegal state transition, and any change to `fence` except exactly +1 on a `ready→running` claim. `attempts_enforce` refuses changes to an attempt's identity columns and any update at all to an attempt whose `outcome` is already set.

@fig trigger | What happens when a buggy statement tries to resurrect a succeeded job. The trigger raises SQLSTATE `23514`; the store maps it to `ErrInternalInvariant`, logs the SQL and parameters, counts it, and the client sees `INTERNAL / INVARIANT`. Nothing is retried, nothing is written.

The triggers raise errors with SQLSTATE `23514` (`check_violation`), the same code a CHECK constraint uses, so the Go side has one rule: codes `23514`, `23502` (not null), `23503` (foreign key) and `23505` (unique) are invariant breaks. The store increments `sched_invariant_violations_total`, logs at error level with the SQL text and parameters, and returns `ErrInternalInvariant`. That counter is on the Grafana dashboard and has a Prometheus alert at any value above zero. Our e2e suite tampers with rows directly to prove each rule fires (`TestTriggers_RejectTampering`, seven subtests).

:::story Picture this
A bank vault where the rules are carved into the door rather than written in the guards' handbook. A new guard who has not read the handbook, or a guard having a bad day, still cannot open the vault at 3 a.m., because the door does not care who is pushing. Constraints and triggers are the carving; Go code is the guards.
:::

:::interview Interview lens
**"Isn't business logic in triggers an anti-pattern?"** Business logic, often yes: it is hard to test, version and see. Invariants are different. A trigger that says "the fence only moves by one, on a claim" is not logic you ever want to vary per code path; it is a fact about the data, like a foreign key. Putting it in the database means no service bug, no manual `psql` session and no future code path can violate it, and the violation surfaces at the exact statement that caused it rather than as corrupted data weeks later. The cost is splitting rules between SQL and Go, which we keep manageable by having Go never re-check what the database enforces.
:::

:::key In one breath
`jobs` holds current state, with the protocol columns `state`, `fence`, `attempt`, `lease_owner` and `lease_until`; `attempts` holds one immutable row per claim keyed by `(job_id, fence)`, which makes replay detection a primary-key lookup and turns "one success per job" into a partial unique index. Five states, six legal transitions. The fence is identity (plus one per claim, never reset), the attempt is budget (refunded by release, reset by requeue). `jobs_claim` is a partial index on ready rows ordered by `(queue, run_at, id)`, equality before range, so a claim is one seek. Seven CHECKs and two triggers raise `23514` on any violation, which the store counts as an invariant break and never retries.
:::

@part IV | Time | Leases are promises about time, so the system has to agree on what time it is. This part explains why jobsched uses exactly one clock, the database's, for every lease and schedule, why workers use a monotonic clock that never reads the wall, and how a single SQL parameter makes every time-dependent statement testable. | where4

## 15. One clock: the database's

Imagine worker A's clock runs two minutes fast. It claims job 42 at what it thinks is 12:02:00 with a 30-second lease. If the worker computed the deadline as "12:02:30" from its own clock and sent it to the server, the server would believe the lease ran until two minutes later than it really did. Another worker's clock running slow would do the opposite. Clocks on different machines disagree by milliseconds on a good day and by minutes on a bad one (a VM resumed from suspend, a broken NTP daemon).

jobsched has one rule: **every time comparison that matters happens in SQL, against the database's clock.** The claim sets `lease_until = now() + 30 s` using PostgreSQL's `now()`. The reaper compares `lease_until < now()` using the same clock. A heartbeat extends to `now() + 30 s`. The worker never sends a timestamp, and the server never sends one back: the claim response carries the lease *duration*, 30 seconds, not a deadline. A worker's wall clock can be wrong by a day and nothing changes.

@fig clocks | Wall clocks disagree; durations do not. Every absolute time lives in PostgreSQL, computed with one clock. Workers only ever handle durations, measured on their own monotonic clock.

### The `:now` parameter

Tests need to control time: to make a lease expire without waiting 30 real seconds, or to fast-forward a schedule by an hour. Faking `now()` inside PostgreSQL is awkward. Instead, every time-dependent statement uses an expression the brief calls `:now`:

```sql
coalesce($N::timestamptz, now())
```

The store fills `$N` from an injected `Clock`. In production, `clock.DB{}` returns `nil`, so `coalesce` falls through to `now()` and the database clock wins. In tests, `clock.Virtual` returns a fixed instant that the test advances by hand. The e2e helper `advance(d)` moves the virtual clock forward and runs the reaper and materializer once, so a test can say "advance 31 seconds" and watch a lease expire, deterministically, in a millisecond of real time.

:::note Why `now()` and not `clock_timestamp()`
PostgreSQL's `now()` returns the start time of the current transaction, so every row touched by one statement sees the same instant. `clock_timestamp()` changes as the statement runs. For a claim that opens ten attempts, we want all ten `claimed_at` values identical, so `now()` is the right one.
:::

## 16. The worker's clock: monotonic and pessimistic

The worker still needs to know, on its own, when its lease is probably gone, because during a partition nobody can tell it (ghost 3 of Section 2). It must stop work *before* the server hands the job to someone else. It does this with durations on Go's **monotonic clock**.

Go's `time.Now()` returns a value carrying two readings: wall time and a monotonic reading that only ever moves forward, unaffected by NTP adjustments or someone changing the date. Subtracting two `time.Time` values uses the monotonic reading. So `time.Since(t0)` is a true elapsed duration even if the wall clock jumps.

The trick that makes the worker safe is *when* it starts counting.

@fig t0 | Why the worker records t0 before sending Claim. The server's lease starts somewhere inside the round trip, after t0, so a deadline computed as t0 + lease always falls before the server's. The worker always believes its lease ends first.

The worker records `t0 := time.Now()` *before* sending `Claim`. The server computes `lease_until = now() + 30 s` at some moment after the request arrives, which is strictly after `t0`. So the worker's local deadline, `t0 + 30 s`, is always earlier than the server's deadline, by at least the one-way network delay. If the worker stops at its local deadline, it has stopped before the server could possibly have handed the job to anyone else. The same rule applies to heartbeats: the new local deadline is `t_send + lease`, measured from just before the heartbeat request left.

This is what makes the partition case safe. A partitioned worker cannot heartbeat, its local deadline passes, it cancels the handler's context, and it *never settles* that job. By the time the reaper on the server notices, the worker has already let go.

:::warn Watch out
Never compute a deadline from a timestamp the other side sent you, and never serialize a `time.Time` and subtract it after a round trip: serialization strips the monotonic reading, so you are back to comparing wall clocks. In Go, `t.Round(0)` also strips it, which is a known trap when people normalize times. Keep lease accounting as `t0` taken locally plus a duration.
:::

:::interview Interview lens
**"Your worker and server clocks are skewed by a minute. What breaks?"** Nothing, by construction. All absolute times (lease expiry, run_at, schedule slots) are computed and compared inside PostgreSQL with one clock. The server sends the worker only a lease duration. The worker measures elapsed time with Go's monotonic clock, starting before it sends the request, so its local deadline always precedes the server's regardless of wall time. The remaining time dependency is that the database must be responsive: a stalled database delays the reaper, which only makes leases last longer, never shorter.
:::

:::key In one breath
Absolute time lives only in PostgreSQL: claims, heartbeats, the reaper and the materializer all use `:now`, which is `coalesce($N, now())`, so production uses the database clock and tests inject a virtual one. The server sends lease durations, never deadlines. Workers measure elapsed time with Go's monotonic clock and start counting before the request leaves, so their local deadline always falls before the server's, and a partitioned worker stops and never settles before anyone else can claim its job.
:::
