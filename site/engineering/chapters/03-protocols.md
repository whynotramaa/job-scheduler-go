@part V | Submitting and claiming | A job enters through `SubmitJob` and leaves the queue through `Claim`. Both are a single SQL statement, and both have to stay correct with dozens of callers at once. This part explains idempotent submission, the `SKIP LOCKED` pattern that lets a hundred workers claim without queueing behind each other, and every line of the claim statement. | where5

## 17. SubmitJob and idempotent submission

Larkspur's web app submits a receipt job and then waits for the answer. Suppose the answer is lost, because the network blinks. The app cannot tell whether the job exists. If it submits again, will the customer get two receipts? Retrying must be safe, so submission accepts an optional **idempotency key**: a string the caller chooses, here `order-9917`, that names the intent. Same key, same request, same job.

Before any SQL runs, the server validates: `queue` and `kind` must match `^[a-z0-9_.-]{1,64}$`, the payload must be valid JSON within 256 KiB, and `max_attempts` must be between 1 and 100 (zero means "use the server default", which is 5). Then one statement runs:

```sql
INSERT INTO jobs (queue, kind, payload, run_at, max_attempts, idempotency_key)
VALUES ($1, $2, $3, coalesce($4, :now), $5, $6)
ON CONFLICT (queue, idempotency_key) WHERE idempotency_key IS NOT NULL DO NOTHING
RETURNING *;
```

If a row comes back, the job is new. If nothing comes back, the unique index `jobs_idem` blocked the insert, so a job with this key already exists, and the server loads it and compares. If `kind`, `payload` (JSONB equality) and `max_attempts` all match, this is a retry of the same request and the original job is returned with `deduplicated = true`. If any of them differ, the caller reused a key for a different request, which is a bug on their side, and the answer is `ALREADY_EXISTS` with reason `IDEMPOTENCY_KEY_REUSED`.

@fig idem | The three outcomes of a submit with a key. The insert and the comparison are two statements, but correctness does not depend on catching a unique-violation error, because ON CONFLICT DO NOTHING turns the race into an empty result.

Two details are easy to miss. First, we use `ON CONFLICT ... DO NOTHING` rather than catching error `23505`. In PostgreSQL an error aborts the current transaction, and catching one inside a larger transaction needs a savepoint. `DO NOTHING` just returns zero rows. Second, a race exists between the insert returning nothing and the follow-up `SELECT`: the retention loop could delete the old job in between. The store loops up to three times to cover that window.

:::note Why JSONB equality
Payloads are compared as `payload = $3::jsonb`, in the database, not as bytes in Go. JSONB normalizes whitespace and key order, so `{"order": 9917, "to": "a@b.c"}` and `{"to":"a@b.c","order":9917}` are the same request. Comparing raw bytes would turn a harmless re-serialization by a client library into a bogus `IDEMPOTENCY_KEY_REUSED`.
:::

:::interview Interview lens
**"How do you make job submission idempotent?"** Give the caller a key and put a partial unique index on `(queue, key)` where the key is not null. Insert with `ON CONFLICT DO NOTHING`; if no row comes back, load the existing row and compare the request. Same request returns the original, different request is rejected, because silently returning a job that does something different from what the caller asked is worse than failing. Mention the window: the guarantee lasts only while the row exists, so the retention period is the idempotency window.
:::

## 18. Claiming without a traffic jam: SKIP LOCKED

Now the hard operation. A hundred worker slots all want the oldest ready job at once. A naive approach looks like this:

```sql
SELECT id FROM jobs WHERE state = 'ready' ORDER BY run_at LIMIT 1;   -- step 1
UPDATE jobs SET state = 'running' WHERE id = $id;                    -- step 2
```

Between the two statements, another worker runs step 1 and gets the *same* row. Both then run step 2. Two workers now own one job. The common first fix is `SELECT ... FOR UPDATE`, which locks the row so the second worker waits. Now correctness is fine, but all hundred workers queue up behind whichever one holds the oldest row, and your parallelism collapses into a single file line.

`FOR UPDATE SKIP LOCKED` fixes both. It means: lock the rows you select, but if a row is already locked by someone else, *skip it* and take the next one instead of waiting.

@fig skip | Four claimers racing for the same queue. Without SKIP LOCKED they serialize behind the first row. With it, each takes the next unlocked row, so claims proceed in parallel and never collide.

The cost of `SKIP LOCKED` is that it breaks strict ordering guarantees: a claimer may skip row #1 (locked by someone else) and take row #2, so jobs can be claimed slightly out of order under contention. That is the reason jobsched promises only best-effort `run_at` ordering (Section 3). Queues almost never need strict order, and the parallelism is worth far more.

:::numbers Measured
Test `TestClaim_Concurrent_NoDoubleClaim` has 100 goroutines claim from one queue of 10,000 ready jobs under the race detector. Every job is claimed exactly once. In benchmark E2, eight claimers with a batch size of 10 drained a 10,000-job backlog at about 3,000 jobs per second (median of 3), with the database using about 116% of one core.
:::

## 19. The claim statement, line by line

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

@fig claimsql | One statement, three stages. The pick takes row locks and is forced to run exactly once. The update flips state and bumps both counters. The insert opens the attempt row from the update's RETURNING, so it can never disagree with the job row.

**`WITH picked AS MATERIALIZED`.** A common table expression (CTE) is a named subquery. Since PostgreSQL 12 the planner may *inline* a CTE into the main query instead of computing it once. For a pick that takes locks, inlining could make the subquery run more than once, or in an order that skips the `LIMIT`. `MATERIALIZED` forces PostgreSQL to compute it once, up front, and hand the result on. Every locking CTE in jobsched is written this way.

**`WHERE queue = $1 AND state = 'ready' AND run_at <= :now`.** The three conditions match `jobs_claim` exactly: queue equality, the partial-index predicate, and the range on `run_at`. **`ORDER BY run_at, id LIMIT $2`** is satisfied by the index order with no sort, and stops after `$2` rows.

**`UPDATE ... SET attempt = attempt + 1, fence = fence + 1`.** Both counters move in the same statement that changes the state, so there is no instant at which a row is `running` with the old fence. The trigger `jobs_enforce` verifies that the fence moved by exactly one.

**`lease_until = :now + make_interval(secs => $4)`.** The lease deadline is computed in SQL from the database clock (Part IV). `$4` is the lease length in seconds, from server config.

**`INSERT INTO attempts ... SELECT FROM claimed`.** The attempt row is built from the update's `RETURNING`, so the fence written to `attempts` is by construction the fence written to `jobs`. A data-modifying CTE always runs to completion even if the outer query does not read it, so the insert cannot be skipped.

**The final `SELECT * FROM claimed`** returns the job bodies to the caller. The real implementation also returns `:now` as `claimed_at`, which lets the server record `claimed_at - run_at` in the dispatch-delay histogram without a second query (decision BC-3).

:::warn Watch out
The response carries the lease *duration* and the server never trusts what a worker says about time. A subtle mistake is to cap `max_jobs` only in the worker. The server also caps it (`max_claim_batch`, default 100), because a buggy or malicious worker asking for a million jobs would lock a million rows in one statement.
:::

## 20. Priority and batching without a priority column

Larkspur wants receipts to jump ahead of reports. The obvious design adds a `priority` integer and orders by it. That would change the index to `(queue, priority, run_at, id)`, and now the claim for "any priority" is no longer a single index seek, because priority becomes a leading range column.

jobsched makes priority *structural* instead. A `Claim` carries an **ordered list of queues**. The server walks the list: for each queue, while free slots remain, it runs one claim statement with `$2 = remaining`. Larkspur's workers send `["emails", "reports"]`, so reports are only claimed with slots that emails did not fill.

@fig priority | A worker with 5 free slots and ordered queues. It takes what it can from the first queue, then spends the remaining slots on the next. Each probe is one exact index seek on a single queue.

The consequence is that every probe is an exact seek, at the price of coarse priority levels: you have as many priorities as you have queues, and one worker group has to agree on the order. Within each queue the rows come back ordered by `(run_at, id)`, and the queues are probed in the order the worker listed them, so priority order is preserved. Batching matters too: a worker with 16 free slots asks for 16 jobs in one statement, not 16 statements.

:::numbers Measured
Benchmark E2 compared batch sizes at 8 concurrent claimers: batch 1 gave 1,750 jobs/s and 137% DB CPU; batch 10 gave 3,003 jobs/s and 116% CPU (1.7 times faster, using less database CPU); batch 50 gave 2,984 jobs/s; batch 200 dropped to 2,415 jobs/s with large run-to-run variation (799 to 2,567). Batching helps because each statement has a fixed cost (parse, plan, round trip, commit), but beyond about 10 to 50 the gain is gone and one claimer holding many locked rows starves the others.
:::

:::key In one breath
`SubmitJob` validates first, inserts `ON CONFLICT (queue, idempotency_key) DO NOTHING`, and on a conflict compares kind, JSONB payload and `max_attempts`: equal means deduplicated, different means `IDEMPOTENCY_KEY_REUSED`. `Claim` is one statement: a `MATERIALIZED` pick that takes locks with `FOR UPDATE SKIP LOCKED` in index order, an update that flips the state and bumps `attempt` and `fence`, and an insert that opens the attempt row from the update's `RETURNING`. Priority is an ordered list of queues, so every probe stays one exact index seek. Batches of about 10 gave 1.7 times the throughput of single claims in E2.
:::

@part VI | Leases and heartbeats | A claimed job belongs to a worker only for as long as the worker keeps proving it is alive. This part explains leases, why heartbeats are batched into one RPC per worker, how overlapping batches could deadlock and why they do not, and how the reaper takes back jobs from workers that went quiet. | where6

## 21. Leases: ownership with an expiry date

A lock that nobody can release is a liability: if the owner dies, the lock is held forever. A **lease** is a lock with a built-in expiry. When a worker claims job 42, the server records `lease_until = now() + 30 s`. The worker owns the job until that moment, and can extend the lease by heartbeating. If it falls silent, the lease runs out and the job becomes claimable again.

The lease length is a trade. A short lease recovers faster from a dead worker but risks false expiries: a healthy but briefly slow worker (a GC pause, a busy network) loses its job and the work is repeated. A long lease is calmer but leaves a dead worker's job stuck longer.

@fig leasetrade | Measured recovery time after kill -9 against lease length. Recovery is almost exactly the lease, minus the second the worker lived after its last heartbeat. False expiries were zero at every length under a 200 ms job load.

:::numbers Measured
Benchmark E4 kills a worker subprocess with `SIGKILL` while it holds 20 long jobs and measures the time until a surviving worker has re-claimed all of them (reaper every 1 s, median of 3): lease 5 s gave 4.1 s, 15 s gave 14.1 s, 30 s gave 29.6 s, 60 s gave 59.3 s. Recovery tracks the lease because the lease is what the system waits for. Across the same four lengths, a 20-second run of 2,000 jobs of 200 ms on 16 workers produced **0** false expiries. That suggests the 30 s default could be shortened without false expiries on this workload; it was not tested under GC-heavy or network-lossy conditions, so we kept the conservative default.
:::

## 22. Why heartbeats are batched

Every running job needs its lease extended before it ends. The obvious design is one heartbeat RPC per job. A worker with 16 running jobs would send 16 RPCs every lease/3, each one a round trip, each one a database transaction. With a 30 s lease that is a heartbeat every 10 s per job.

jobsched sends **one RPC per worker**, carrying every `(job_id, fence)` the worker holds, every lease/3. The server extends them all in one SQL statement.

@fig hbbatch | Per-job heartbeats versus one batched heartbeat. Same work, one hundredth of the round trips.

:::numbers Measured
Benchmark E3 ran 400 running jobs on 4 workers with a 3 s lease (a heartbeat round every second). Per-job mode sent 373 heartbeat RPCs per second (354 to 373) and used 22.6% of a core in the database; batched mode sent 4 RPCs per second and used 2.0%. That is 93 times fewer RPCs and 11 times less database CPU. The number of rows written per second was about the same (370 versus 433), because every running job's lease row is still updated once per round. Batching saves round trips and transactions, not row writes.
:::

## 23. The heartbeat statement and the deadlock it avoids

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

`unnest($1, $2)` turns two parallel arrays (ids and fences) into a table of pairs. The join keeps only rows whose fence still matches and whose state is still `running`. Every pair the worker sent that does *not* come back is reported in the response's `lost` list: that job's fence is stale, or it is no longer running, so the worker must stop working on it.

The subtle part is `ORDER BY j.id` before `FOR UPDATE`. Picture two workers whose batches overlap: worker 1 holds jobs 7 and 9, worker 2 holds 9 and 7 (they were reassigned). If each locked rows in its own input order, worker 1 would lock 7 then wait for 9, while worker 2 locked 9 and waited for 7. That is a **deadlock**: each waits for the other forever, and PostgreSQL kills one after `deadlock_timeout` with error `40P01`.

@fig deadlock | Two overlapping heartbeat batches. Locking in input order lets them cross and deadlock; locking in id order means both ask for the lowest id first, so one simply waits behind the other.

Sorting the *input array* is not enough, because the planner is free to visit the joined rows in a different order. The `ORDER BY ... FOR UPDATE` inside the materialized CTE is what fixes the lock order. As a second line of defence, the store retries `40P01` and `40001` up to three more times with a few milliseconds of jitter (decision D-5). Test `TestHeartbeat_OverlappingBatches_NoDeadlockEscapes` runs 16 goroutines sending shuffled batches of 200 job ids with overlap and asserts that no deadlock error ever reaches a caller.

:::interview Interview lens
**"How do you avoid deadlocks when many transactions lock many rows?"** Impose a global lock order. Every transaction that locks multiple rows must acquire them in the same canonical order, for example ascending primary key, so no cycle can form. In SQL the trick is that `SELECT ... ORDER BY id FOR UPDATE` locks in the order of the sort, not the order of your input. Keep retries for `40P01` as a safety net, but treat a deadlock in a hot path as a design bug, not noise.
:::

## 24. The reaper

The reaper is the loop that takes jobs back. Every instance of schedulerd runs it every second (with ±10% jitter), in batches of up to 200, looping while a batch comes back full.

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
  FROM expired WHERE jobs.id = expired.id
  RETURNING jobs.id, jobs.queue, jobs.fence, jobs.state
), a AS (
  UPDATE attempts t SET outcome = 'expired', settled_at = :now
  FROM j WHERE t.job_id = j.id AND t.fence = j.fence AND t.outcome IS NULL
  RETURNING t.job_id
)
SELECT j.id, j.queue, j.state, (SELECT count(*) FROM a) AS attempts_n FROM j;
```

The structure mirrors the claim: pick with `SKIP LOCKED`, update the job, update the attempt from the job's `RETURNING`. Three points matter. The reaper does **not** bump the fence. The fence only moves on a claim, so the old worker's `(42, 1)` still names exactly the same attempt, now closed as `expired`. When that worker eventually settles, it finds `outcome = 'expired'` and gets `STALE_FENCE`. The reaper **does not refund** the attempt: a crash counts as a real attempt, because a job that kills its worker (an out-of-memory loop) must be allowed to die. And if the number of attempt rows closed differs from the number of job rows touched, the transaction rolls back and raises an invariant error, because those two must always move together.

Two reapers on two instances never collide: `SKIP LOCKED` means each takes a different set of expired rows. For each row returned as `ready`, the reaper also wakes the hub so that a waiting worker claims it without waiting for the next tick.

:::story Picture this
A parking garage where every car has a ticket valid for 30 minutes, and attendants can extend it by walking out to the car. Once a minute a warden walks the aisles and tows any car whose ticket has lapsed, writing "expired" in the ledger line for that car. If the owner shows up later insisting they parked there, the ledger says expired, and the warden does not argue about whether they really were in the shop. The ledger entry is the truth.
:::

:::key In one breath
A lease is `lease_until` computed from the database clock; short leases recover faster (E4: recovery tracks the lease, 4.1 s at 5 s, 29.6 s at 30 s) and long ones tolerate slow workers (zero false expiries at every length in our load). Heartbeats are batched into one RPC per worker per lease/3; E3 measured 93 times fewer RPCs and 11 times less database CPU, with the same row writes. The heartbeat locks rows in id order through `ORDER BY id FOR UPDATE`, which makes overlapping batches deadlock-free. The reaper picks expired rows with `SKIP LOCKED`, closes the matching attempts as `expired`, does not bump the fence and does not refund the attempt.
:::

@part VII | Settlement and fencing | When a worker finishes, it settles the attempt: Complete, Fail or Release. This is where the freeze and lost-response ghosts bite, and where the design earns its guarantees. This part follows the frozen worker, derives the shared settlement algorithm, walks through each variant, and tells the story of the bug that created the `attempts` table. | where7

## 25. The frozen worker, step by step

Take job 42 again. Worker A claims it (fence 1) and freezes. The lease runs out. The reaper expires attempt `(42, 1)` and puts the job back to `ready`. Worker B claims it (fence 2) and completes it. Then A wakes up and, with no idea any time passed, sends `Complete(42, 1)`.

@fig frozen | The frozen-worker scenario with the database state at each step. A's late settlement matches no running row at fence 1, finds its attempt closed as expired, and is rejected with STALE_FENCE. Both workers executed the handler; only B's result is recorded.

What stops A? The `WHERE` clause of the settlement update: `WHERE id = 42 AND fence = 1 AND state = 'running'`. The job is now at fence 2 (or already `succeeded`), so the update matches zero rows. Then the server looks at attempt `(42, 1)` and finds `outcome = 'expired'`, which is not what A tried to record (`succeeded`), so it answers `STALE_FENCE`. A logs it at warn level, cancels its context, and moves on. Notice the two layers: the fence in the `WHERE` clause blocks the write, and the immutable attempt row explains the refusal.

Be precise about what was prevented. A's handler ran to completion. If it sent an email, the email was sent. The system did not prevent double *execution*; it prevented double *recording*. That is exactly guarantee G2, and Section 3 explained why it is the honest limit.

:::numbers Measured
Test `TestComplete_StaleFenceAfterReap_Rejected` reproduces this with a virtual clock (advance 31 s, run the reaper, claim as B, complete as B, complete as A) and asserts `STALE_FENCE` for A. `TestSettle_SlowWorkerBeforeReap_Commits` covers the other edge: a worker that is only *slow*, whose lease has passed but whom the reaper has not yet reached, can still complete, because nobody else has claimed the job and the fence has not moved. Finding F-2 in `docs/findings.md` records what went wrong the first time we killed a worker under load: the database showed 9 expired attempts while the dashboard showed none, because a lazily created counter has no earlier sample for `increase()` to compare against (Section 46). After the fix the dashboard counted the expiries and every job still ended `succeeded`.
:::

## 26. The shared shape of a settlement

`Complete`, `Fail` and `Release` differ in what they write, but they share one algorithm. It runs inside one transaction at `READ COMMITTED`:

```
 1. UPDATE jobs ... WHERE id=$job AND fence=$fence AND state='running' RETURNING id, fence
 2. UPDATE attempts SET outcome=<o>, settled_at=:now
      FROM (1) WHERE job_id, fence match AND outcome IS NULL
 3. count rows from (1) and (2)

 count1=1, count2=1  -> applied            -> OK, replayed=false
 count1=1, count2=0  -> invariant broken   -> ROLLBACK, ErrInternalInvariant
 count1=0            -> SELECT outcome FROM attempts WHERE job_id=$job AND fence=$fence
                          no row               -> NOT_FOUND (fence was never issued)
                          outcome = <o>        -> OK, replayed=true
                          outcome IS NULL      -> ROLLBACK, ErrInternalInvariant
                          any other outcome    -> STALE_FENCE
```

@fig settletree | The settlement decision tree. Everything hangs off one question: did the conditional job update match a row? If yes, apply. If no, the attempt row tells the story.

The first branch is the happy path: both updates matched. The second is a self-check: if the job matched but its attempt row did not (because `outcome` was already set), the database is internally inconsistent, so we roll back and raise. The third is the important one. When no job row matched, the worker is either a replay or stale, and the **attempts table decides which**:

- No attempt row at all means that fence was never issued: `NOT_FOUND`. A worker invented it, or sent it to the wrong database.
- The attempt's recorded outcome equals what this request is trying to record: this exact settlement already happened, probably with a response that was lost. Answer **OK with `replayed = true`**.
- The attempt is still open (`outcome IS NULL`) but the job update missed: impossible if invariants hold, so raise.
- The attempt was closed with a *different* outcome: someone else settled it, or it expired. Answer `STALE_FENCE`.

Why does this work under concurrency? Under `READ COMMITTED`, if two transactions race on one row, the second blocks on the row lock until the first commits, then **re-evaluates its `WHERE` clause against the newly committed row version** (PostgreSQL calls this EvalPlanQual). After the winner commits, the loser's `WHERE ... state = 'running'` is false, so it matches zero rows and falls to the lookup. The lookup runs as a new statement with a new snapshot, so it sees the winner's commit. We do not need `SERIALIZABLE`, which would only add retries without closing any gap (decision D-4).

:::interview Interview lens
**"Why is READ COMMITTED enough here? Don't you need SERIALIZABLE?"** Every write is a conditional update on a single row, and PostgreSQL re-checks the condition against the latest committed version after waiting on a row lock. So a reaper and a settlement racing on the same row serialize on the lock and exactly one matches. The follow-up read runs in a fresh snapshot and sees the committed winner. SERIALIZABLE would add serialization failures and retries to handle anomalies, such as write skew across rows, that these single-row statements cannot produce.
:::

## 27. Complete, Fail and Release

**Complete** is the simplest. It sets the job to `succeeded`, stores the result, sets `finished_at`, clears the lease, and closes the attempt as `succeeded`.

```sql
WITH j AS (
  UPDATE jobs SET state = 'succeeded', result = $3, finished_at = :now,
                  lease_owner = NULL, lease_until = NULL
  WHERE id = $1 AND fence = $2 AND state = 'running'
  RETURNING id, fence
), a AS (
  UPDATE attempts t SET outcome = 'succeeded', settled_at = :now
  FROM j WHERE t.job_id = j.id AND t.fence = j.fence AND t.outcome IS NULL
  RETURNING t.job_id
)
SELECT (SELECT count(*) FROM j) AS jobs_n, (SELECT count(*) FROM a) AS attempts_n;
```

**Fail** decides between retry and death, and computes the backoff. `$5` is `permanent`, `$6` is a random fraction `u` in [0, 1) injected by the server, and `$7`, `$8` are the backoff base and cap in seconds. The next run time is `:now + u × min(cap, base × 2^(attempt−1))`, called **full jitter**.

@fig backoff | Full-jitter backoff ceilings for Larkspur's defaults (base 1 s, cap 1 h). The shaded band is the range a retry delay is drawn from. The ceiling doubles each attempt and would not reach the cap until attempt 13.

The state goes to `dead` if the failure is permanent or `attempt >= max_attempts`, otherwise back to `ready` with the delay. The jitter matters: if a downstream service fails and a thousand jobs fail together, deterministic backoff would retry all thousand at the same instant (a *thundering herd*), and full jitter spreads them across the whole window. It is computed on the server, not the worker, so a buggy worker cannot skip its backoff, and tests can inject a fixed `u`. `last_error` is truncated to 8 KiB, UTF-8 safe, before binding.

**Release** is for graceful shutdown. A worker receiving `SIGTERM` gives running handlers a grace period (20 s by default), then cancels them and releases the jobs. A release should not punish the job, so while `release_count < cap` (default 10) it **refunds the attempt**: `attempt = attempt - 1`. After ten releases, a release counts like an ordinary failed attempt, so a job that is released on every deploy cannot loop forever. Crashes and out-of-memory kills never reach `Release`; they go through the reaper, which never refunds.

```sql
-- Release (abbreviated): the CASE arms read pre-update values, standard SQL semantics
SET state = (CASE WHEN release_count >= $3 AND attempt >= max_attempts THEN 'dead' ELSE 'ready' END)::job_state,
    attempt       = CASE WHEN release_count < $3 THEN attempt - 1 ELSE attempt END,
    release_count = release_count + 1,
    run_at        = :now
```

:::numbers Measured
`TestRelease_OverCap_ConsumesAttemptsAndDies` uses a release cap of 2 and `max_attempts = 2`, and asserts that releases past the cap consume attempts until the job lands in `dead`. `TestWorker_Shutdown_ReleasesRunningJobs` covers the happy path: a worker told to stop mid-job releases the job and the attempt is refunded.
:::

## 28. The lost response: the bug that created the attempts table

Our first design remembered a settlement with one column, `settled_fence`: "the last fence that settled this job". Replay detection read it: if the retried fence equals `settled_fence`, answer OK. It passed every simple test. Then we wrote this scenario.

@fig lostresp | The lost-response sequence. With a single settled_fence column the retry at step 5 is answered STALE_FENCE, because B's later success overwrote the memory of A's settlement. With one immutable row per attempt the answer is OK, replayed.

Worker A sends `Fail(42, 1)`. It is applied: job back to `ready`, attempt `(42, 1)` failed. The response is lost. Before A retries, worker B claims the job at fence 2 and completes it. Now A retries `Fail(42, 1)`. The job is at fence 2 and `succeeded`; `settled_fence` is 2, not 1. The check "retried fence equals settled_fence" fails, so the server answered `STALE_FENCE`. The worker logged a rejection for something that *had* succeeded. Worse, in the chaos harness this showed up as invariant I9: "no worker ever receives STALE_FENCE for an attempt whose recorded outcome equals what it sent".

The failure is structural: one column can remember only the latest settlement, but replay detection must remember *every* settlement, because an old retry can arrive after any number of later attempts. The fix was to give each attempt its own immutable row. Then the question "was `(42, 1)` already settled, and how?" is a primary-key lookup that stays correct forever. This is the origin of the `attempts` table, and the scenario is now a named regression test, `TestSettle_RetryAfterJobMovedOn_IsReplay`.

The same table also gave us several things for free: G3 (at most one success) became a partial unique index, `claimed_at` became available for the dispatch-delay metric, and every job now has a full history of who ran it and how each run ended. Its price was one extra insert per claim and one extra update per settle, measured in E10 as about 13% of raw claim throughput.

A related guarantee covers the opposite mistake. If a worker sends a *different* outcome for the same attempt, for example `Complete` after its `Fail` was applied, the attempt's recorded outcome does not match, so the answer is `STALE_FENCE` (`TestSettle_DifferentOutcomeSameFence_Stale`). A replay is only a replay if it says exactly the same thing.

:::interview Interview lens
**"How do you make settlement idempotent?"** Key each settlement by the exact attempt, `(job_id, fence)`, and record the outcome in an immutable row. A retry first tries the conditional update; if it matches nothing, it looks up the attempt: same outcome means replay, answer OK; different outcome means someone else decided, answer stale. The tempting shortcut of remembering only "the last settled fence" on the job row breaks as soon as a later attempt overwrites it, so a delayed retry of an earlier settlement is wrongly rejected.
:::

## 29. CancelJob and RequeueDead

Two operator actions finish the protocol. **Cancel** works only on `ready` jobs: `UPDATE ... SET state = 'cancelled' WHERE id = $1 AND state = 'ready'`. A running job cannot be cancelled in this version (a non-goal): stopping an arbitrary handler would need a cooperative cancel channel to workers, and fencing already guarantees its result is the only one that counts. If the update matches nothing, the server looks the job up: missing is `NOT_FOUND`, already `cancelled` is OK (cancel is idempotent), anything else is `FAILED_PRECONDITION` with reason `NOT_CANCELLABLE`.

**RequeueDead** gives a dead job another life: state back to `ready`, `attempt = 0`, `release_count = 0`, `run_at = now`, `finished_at = NULL`. The `fence` is never reset, and `last_error` and every attempt row are kept. If someone forgets to reset `attempt`, the CHECK `ready_has_attempts_left` fails at this very statement, rather than poisoning a later batched claim. The response lists which ids were requeued and which were not `dead` at the time (`TestRequeueDead_ResetsAndClaimsInMixedBatch`).

:::key In one breath
A settlement is a conditional update keyed by `(job_id, fence)` plus a closing update of the attempt row, in one transaction. If the job update matches, apply it; if not, the immutable attempt row decides: no row means `NOT_FOUND`, the same outcome means `OK` with `replayed = true`, a different outcome means `STALE_FENCE`. `READ COMMITTED` suffices because PostgreSQL re-checks the `WHERE` after a row lock wait. Fail computes full-jitter backoff on the server and goes dead on a permanent error or exhausted attempts; Release refunds the attempt until the release cap; the reaper never refunds. The `attempts` table exists because a single `settled_fence` column forgets earlier settlements and wrongly rejected a lost-response retry.
:::
