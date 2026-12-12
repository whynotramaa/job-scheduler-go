@part VIII | Waiting without polling | An idle worker should hear about new work in milliseconds without hammering the database. This part explains long-polling, the in-process wakeup hub, the one cost we measured and found (the ticker wakes everyone), and why we kept LISTEN/NOTIFY out. | where8

## 30. Long-poll Claim

If a worker asks for a job and the queue is empty, the server has two options. It can answer "nothing" right away, and the worker must ask again after some delay, so the delay is added latency and the asking is database load. Or it can **hold the request open** until a job arrives or a timeout passes. That is a **long-poll**, and jobsched's `Claim` is one: the worker sends `wait = 30s`, the server answers within milliseconds if there is work, and otherwise holds the call for up to 30 seconds.

The important constraint is that **waiting must not hold a database connection**. The pool has 20 connections. A hundred idle workers each holding one while they wait would exhaust it, and then nobody could claim anything. So the flow is:

1. Subscribe to the hub for the requested queues, *before* the first claim (so a job that arrives in between is not missed).
2. Run the claim once. If it returns jobs, return them.
3. If it returns zero rows and `wait > 0`, release the connection and block on the hub's channel, a timeout of `min(wait, max_wait)`, or server shutdown.
4. When woken, run the claim once more; if still empty, wait again for the remaining time.

@fig longpoll | The long-poll flow. The database connection is held only during the two short claim statements, never during the wait. The hub subscription is taken before the first claim, which closes the lost-wakeup race.

The "subscribe before claiming" order is the classic fix for a lost wakeup. If you claimed first, found nothing, and *then* subscribed, a job submitted between those two steps would notify nobody and the worker would sleep until the next tick. With subscribe-first, the notification lands in the waiter's channel (capacity one) and is still there when the worker finally starts waiting.

## 31. The wakeup hub

The hub is a small in-memory structure: a map from queue name to the set of waiting claimers. Each waiter owns a channel of capacity one. `Notify(queue)` does a non-blocking send to every waiter of that queue; if the channel already holds a signal, the new one is dropped. That makes signals **coalesced**: a burst of a thousand submits produces at most one pending wakeup per waiter, so each woken worker retries its claim once, not a thousand times.

The hub is signalled by four things: local submits, reaper requeues (so a recovered job is picked up at once), the failure and release paths that return a job to `ready`, and a **ticker** that fires every 250 ms with ±20% jitter and wakes *all* waiters on *all* queues. The ticker exists for what in-process notification cannot see: jobs whose `run_at` arrives as time passes (a retry after its backoff, a scheduled slot), and jobs submitted on a *different* schedulerd instance, whose hub this process cannot hear.

@fig hub | The hub's four signal sources and the waiters they wake. Local events are instant; the ticker is the safety net for time and for other instances, which bounds wake-up latency at about 250 ms worst case for those cases.

On shutdown, `Close` makes every current and future wait return immediately with an empty response, so a draining server does not hold long-polls open for 30 seconds.

:::numbers Measured
Wake-up latency in E9 (median dispatch delay of 20 jobs submitted 200 ms apart to idle long-polling workers) was 1.4 ms with 16 idle workers, 1.4 ms with 64 and 1.6 ms with 256. That is the in-process path. A job submitted to a different schedulerd instance than the one the worker is waiting on would wait up to a tick (about 250 ms); we did not measure that case separately.
:::

## 32. The cost we found: the ticker wakes everyone

The design promises that idle workers "never poll the database in a tight loop". The measurement says that was too generous. Every tick wakes every waiter, and each woken waiter re-runs its claim statement, finds nothing, and goes back to sleep. At 4 ticks per second, an idle worker costs about 4 database statements per second.

@fig e9 | Experiment E9: database statements per second against the number of idle long-polling workers on one schedulerd. The line is nearly perfectly proportional: about 4 statements per second per idle worker, which is exactly the tick rate.

:::numbers Measured
E9, median of 3, one schedulerd, hub tick 250 ms, empty queue, statements counted from `pg_stat_statements` over 10 s, including background loops. 0 idle workers: 6.5 statements/s (the background loops alone). 16 idle: 71.8. 64 idle: 268.6. 256 idle: 1,055.8. Subtract the baseline and divide: 4.1, 4.1 and 4.1 statements per idle worker per second. Mean pool acquire time rose from 239 µs (0 workers) to 7,039 µs (256 workers), because the pool of 20 connections serves 1,000 short statements per second.
:::

This is real, and it is cheap per statement (an index probe on an empty range) but it scales with idle worker count, not with actual work. A thousand idle workers would cost about 4,000 statements per second doing nothing. Three fixes are possible. The ticker could first run a single "is anything ready?" query per tick and wake waiters only if the answer is yes, making idle cost independent of worker count. The tick could be made longer, at the price of wake-up latency for retries and cross-instance jobs. Or `LISTEN/NOTIFY` could carry cross-instance events so the ticker could slow down. We did not apply any of them yet: it is the first candidate for the optimisation experiment E8, so the before/after pair is still to be measured (decision D-14).

### Why not LISTEN/NOTIFY

PostgreSQL's `NOTIFY` lets a transaction send a message that every session that ran `LISTEN` receives. It looks like the perfect hub across instances. The design brief allows it only if E9 shows the ticker's wake-up latency is a problem. It did not: in-process wake-up is about 1.4 ms. `LISTEN/NOTIFY` also has costs: it needs a dedicated connection per instance that must be monitored and reconnected, notifications are lost if that connection drops, and a `NOTIFY` takes a global lock at commit time in PostgreSQL, which can become a contention point under many writers. For a feature that is not currently needed, the ticker's simplicity wins.

:::interview Interview lens
**"How do you let a thousand idle workers wait for jobs without polling the database?"** Hold the request open on the server and wait on an in-process signal instead of the database: a hub of waiters notified on submit, requeue and a periodic tick. Never hold a database connection during the wait. Subscribe before the first query so a notification cannot be lost between "found nothing" and "started waiting". Be honest about the tick: if it wakes every waiter to re-query, idle cost grows with waiters. We measured about 4 statements per second per idle worker at a 250 ms tick, and the fix is a single readiness check per tick, not per waiter.
:::

:::key In one breath
`Claim` is a long-poll: subscribe to the hub, claim once, and if empty release the connection and wait on a coalescing per-waiter channel (capacity one), a timeout or shutdown. The hub is notified by submits, requeues and a jittered 250 ms ticker that covers time-based eligibility and other instances. Measured wake-up latency is about 1.4 ms in-process. The ticker wakes every waiter, so idle workers cost about 4 statements per second each (E9: 6.5 at zero workers, 1,055.8 at 256). LISTEN/NOTIFY stays out because latency is not a problem; a single readiness check per tick is the candidate fix.
:::

@part IX | Schedules and retention | A schedule turns an interval into one job per slot, exactly once, no matter how many schedulers run and no matter how long the system was down. This part derives the materializer, the three missed-slot policies with numbers, why concurrency is safe, and how finished rows are cleaned up. | where9

## 33. What a schedule is

Larkspur's nightly report is a **schedule**: `name = sales-report`, `kind = build_report`, `interval_seconds = 600` in our examples, and a `next_fire_at`, the next slot the system owes a job for. The schedulers do not run reports. They create ordinary jobs, one per slot, and workers run those like any other job. Cron expressions are a non-goal: schedules are fixed intervals.

The loop that creates the jobs is the **materializer**. It runs on every schedulerd instance every second (±10% jitter). Each pass, in one transaction, it picks up to 50 due schedules:

```sql
SELECT * FROM schedules
WHERE enabled AND next_fire_at <= :now
ORDER BY next_fire_at
LIMIT 50
FOR UPDATE SKIP LOCKED;
```

For each locked schedule it computes which slots are owed, inserts the jobs, and advances `next_fire_at`. Each job insert is

```sql
INSERT INTO jobs (queue, kind, payload, max_attempts, run_at, schedule_id, fire_at)
VALUES ($1, $2, $3, $4, $5, $6, $5)
ON CONFLICT (schedule_id, fire_at) DO NOTHING;
```

The slot's time is stored twice: as `run_at` (when the job should run) and as `fire_at` (the slot identity). The unique index on `(schedule_id, fire_at)` makes "one job per slot" a database fact rather than a coordination protocol.

## 34. Missed slots: three policies, with numbers

What should happen if every scheduler was down for 47 minutes? A 10-minute schedule with `next_fire_at = 02:00` owes slots at 02:00, 02:10, 02:20, 02:30 and 02:40 when the clock says 02:47:30. Whether to run all five, one or none depends on the work, so each schedule picks a **missed policy**.

@fig slots | The slots owed at 02:47:30 for a 10-minute schedule whose next_fire_at was 02:00. Five slots are due: n = 5, last = 02:40, so the next slot after catching up is 02:50.

Let the due slots be `s_k = next_fire_at + k × interval` for every `s_k ≤ now`, with `n` of them and `last = s_{n−1}`. The count `n` is computed arithmetically, `floor((now − next_fire_at) / interval) + 1`, never by looping slot by slot, so a schedule that was off for a year costs the same as one that was off for a minute.

| Policy | Jobs created | New `next_fire_at` | For our example |
|---|---|---|---|
| `skip` | `last` only if `n = 1` (on time), otherwise none | `last + interval` | none, next is 02:50 |
| `fire_once` (default) | `last` | `last + interval` | one job for 02:40, next is 02:50 |
| `catch_up` | every `s_k`, at most `max_catch_up` (default 100) of the most recent | `last + interval` | five jobs, 02:00 to 02:40 |

`skip` is for work that is worthless late: a "post the lunch menu at 11:00" job that fires at 14:00 is just noise. `fire_once` is for idempotent "make the world current" work: one run now brings everything up to date, so five runs would be waste. `catch_up` is for work where each slot has its own meaning: hourly billing windows, where missing a slot means missing money. The cap exists because a year-long outage with a one-minute interval would otherwise create half a million jobs in one transaction; only the most recent `max_catch_up` are created (with a cap of 3, our example would create 02:20, 02:30 and 02:40).

@fig policies | The three policies applied to the same five owed slots. Filled slots become jobs; empty ones are dropped. All three leave next_fire_at at 02:50.

:::numbers Measured
`TestMaterialize_Policies` creates three 10-second schedules (one per policy) with `max_catch_up = 5`. On time, each has 1 job. After the virtual clock jumps 95 seconds, a gap of 9 slots, `skip` still has 1 job (it creates nothing for a late gap), `fire_once` has 2 (one more, for the latest slot) and `catch_up` has 6 (the 5 most recent slots on top of the first). All three leave `next_fire_at` at the start plus 100 seconds. `TestMaterialize_Concurrent_NoDuplicateSlots` runs 8 goroutines over 20 schedules with 61 slots each and finds every `(schedule_id, fire_at)` exactly once.
:::

## 35. Why concurrent materializers are safe

Three layers protect a slot. The row lock `FOR UPDATE SKIP LOCKED` on the schedule means that two instances normally work on *different* schedules, so they rarely contend at all. If both somehow process the same schedule (one transaction commits, the other's snapshot predates it), the `ON CONFLICT (schedule_id, fire_at) DO NOTHING` turns the second insert into a no-op. And `next_fire_at` is only advanced after the inserts, in the same transaction, so a crash in the middle leaves the schedule unchanged and the next pass redoes it, with the conflicts absorbing the repeats.

The lesson is the same as in Part II: correctness lives in the constraint, the lock is an optimisation. The unique index guarantees G5 even if the row lock is somehow bypassed, and that is why it is safe to run the loop everywhere without a leader.

:::warn Watch out
`UpsertSchedule` is by `name`, and an upsert that changes `interval_seconds` keeps `next_fire_at` unless the request sets it. A new schedule without `next_fire_at` fires first at `:now`. Operators are often surprised that creating a schedule immediately produces a job; if you want the first fire at the next boundary, set `next_fire_at` explicitly.
:::

## 36. Retention: deleting what is finished

Every `retention_interval` (default 1 minute) the retention loop deletes terminal rows in batches of 1,000:

```sql
DELETE FROM jobs WHERE id IN (
  SELECT id FROM jobs
  WHERE state IN ('succeeded', 'cancelled') AND finished_at < :now - make_interval(secs => $1)
  ORDER BY finished_at LIMIT $2
);
```

Only `succeeded` and `cancelled` rows are deleted, after `retention_age` (default 7 days). **`dead` jobs are never deleted automatically**, because a dead job is an unresolved incident that a human should look at. The `attempts` rows go with their job by `ON DELETE CASCADE`. The batch limit keeps each delete short, so it never holds locks for long or produces a huge burst of WAL, and the index `jobs_retention` makes the batch a range scan.

This loop is also where an easy-to-miss contract lives: **the retention period is the idempotency window**. An idempotency key lives in its job row, and when the row is deleted the key is forgotten. A submit with the same key 8 days later creates a new job. The README says so, because the surprise is otherwise unpleasant.

:::key In one breath
A schedule is `(interval, next_fire_at, missed_policy)`. The materializer, run on every instance, locks due schedules with `SKIP LOCKED`, computes the `n` owed slots arithmetically, and inserts one job per slot with `ON CONFLICT (schedule_id, fire_at) DO NOTHING`, so the unique index guarantees one firing per slot. `skip` creates a job only if on time, `fire_once` creates the latest slot, `catch_up` creates all owed slots up to `max_catch_up`; `next_fire_at` always becomes `last + interval`. Retention deletes succeeded and cancelled rows after 7 days in batches, never deletes `dead`, and defines the idempotency window.
:::
