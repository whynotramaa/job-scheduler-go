@part XVI | The traps, and the questions | Knowing how the system works is half of being senior. The other half is knowing where each tool bites: the Go behaviours that look fine and are not, the PostgreSQL semantics that surprise people, the gRPC and Docker defaults that fail only in production, and the monitoring mistakes that give you a green dashboard over a broken system. This part collects them, each tied to a place in this codebase, and ends with a bank of interview questions you should now be able to answer. | where16

## 65. A one-page map

@fig cardgrid | Every component that matters and the one job it has. If you can say why each exists and what breaks without it, you understand the design.

## 66. Go caveats

**A goroutine you do not stop is a leak you will meet in production.** Every loop in schedulerd takes a context and returns when it is cancelled, and the e2e suite ends with `goleak`, which fails the whole run if anything started by the code under test is still running. A leak caught in a test costs a minute; one caught in production costs an outage at 3 a.m.

**Cancellation needs a reason.** `context.Canceled` tells a handler it should stop and nothing else. The worker uses a cancellation *cause*, so a handler can tell "your lease was lost" from "the process is shutting down", and the two need different handling (do not settle a lost job; release a job on shutdown). `context.Cause(ctx)` returns the reason, and a test asserts the text.

**Wall clocks jump, monotonic clocks do not.** A worker that decided "my lease ends at 14:03:10" by reading the wall clock would misjudge it after an NTP step. Go's `time.Now()` carries a monotonic reading that subtraction and comparison use, so the worker computes its deadline as an offset from a measured start (taken before the request was sent, so it is always conservative). The same discipline in the database is why the clock is an injected interface: tests move time without sleeping.

**Closures over loop variables stopped being a trap in Go 1.22.** Each iteration now has its own variable, so the tests that start goroutines in a loop and use the index inside them are correct as written. Older code and older compilers behave differently, which is worth knowing when you read advice from before 2024.

**A channel with capacity one and a non-blocking send is a coalescing signal.** The hub gives each waiter a channel of capacity one and sends with `select` and a `default` case. If a signal is already pending, the new one is dropped, which is exactly right: the waiter will look at the database once, and one look sees everything that happened. A blocking send here would let one slow waiter stall the notifier.

**`defer` runs at function end, not block end.** A `defer` inside a loop piles up until the function returns. Open and close resources in a helper function if you loop.

**Timers must be stopped.** A `time.NewTimer` you never stop or drain holds memory until it fires. The loops stop theirs on cancellation. `time.AfterFunc` is used per job for the local deadline and is stopped when the job settles.

**Errors are values, so decide who handles each one once.** Our own chaos command had a bug (finding F-3) where a failed run's error was recorded as "failed" and then thrown away. Log or return, never silently both or neither.

## 67. PostgreSQL caveats

**`FOR UPDATE SKIP LOCKED` is not a consistent snapshot.** It skips rows other transactions hold, so two workers can see different subsets of the table at the same instant. That is the point for a queue, because it lets claimers proceed in parallel, and the price is that strict ordering is gone. jobsched orders by `run_at` and then `id` within what is available, and promises no more.

**The `MATERIALIZED` keyword matters.** The claim statement picks rows in one CTE and updates them in another. Without `MATERIALIZED`, the planner may merge the two and re-evaluate the picking subquery during the update, and under concurrency that can claim more than the `LIMIT` or the wrong rows. Forcing the CTE to run once fixes the set that gets locked.

**Under READ COMMITTED a row can change under you.** If a concurrent transaction updates a row between the moment you find it and the moment you lock it, PostgreSQL re-checks your `WHERE` against the new version (the mechanism is often called EvalPlanQual). That is why the settle statements put the fence check in the `WHERE` clause: a stale settle simply matches zero rows.

**A partial index only helps a query whose predicate implies the index's.** `jobs_claim` indexes `(queue, run_at, id)` only for rows with `state = 'ready'`, so it stays small however many finished jobs exist. A query that forgets the `state = 'ready'` condition cannot use it. We checked this by hand with `EXPLAIN`, including for the hub's readiness query, which the planner served with an index-only scan; no test asserts it.

**`now()` is the transaction's start time, not the current instant.** For a lease that must be correct to the millisecond, that distinction matters; the store passes an explicit time from an injected clock when tests need control, and falls back to `now()` otherwise.

**Constraints and triggers beat application checks.** The database refuses illegal transitions, a bumped fence on a ready job and a rewritten outcome, even from a buggy scheduler or a hand-typed `UPDATE`. One test fires seven such statements and expects all seven to fail.

**Long transactions and idle-in-transaction connections hurt everyone.** They hold back vacuum and keep locks. The pools set a `statement_timeout` and an `idle_in_transaction_session_timeout` so a stuck client cannot hold a row forever.

**Do not poll with a held connection.** A long-poll that waited inside a transaction would pin one connection per idle worker. The claim holds a connection only for one short statement per queue and releases it before waiting, which is why 256 idle workers do not need 256 connections.

**Dead rows are the price of a queue in a table.** Every claim, heartbeat and settle updates a row, leaving a dead version that autovacuum must clean. This is the part of the design we most want soak data for, and the one-hour soak was not completed, so we cannot give you a figure here.

## 68. gRPC, Docker and observability caveats

**Deadlines are not leases.** A gRPC deadline bounds one call; a lease bounds ownership of a job. A call can time out after the server committed (the response was lost), so every settle must be safe to repeat. That is the whole reason the `attempts` table and fence exist.

**Idempotency is a protocol property, not a hope.** Submit takes an idempotency key, and the settle path answers a repeated, already-recorded outcome as a replay and not as an error. Retrying a non-idempotent call is the most common way to build a double-charge.

**Load balancing needs configuration.** A gRPC client opens long-lived HTTP/2 connections, so a plain Layer 4 balancer spreads *connections*, not calls. The worker is given an explicit list of addresses and a `round_robin` policy, and with a single address by default would not spread anything.

**Return machine-readable errors.** Handlers attach an `ErrorInfo` with a reason string (for example `STALE_FENCE`), so a worker branches on a code instead of parsing a message.

**Docker: PID 1 must handle signals.** The services use the exec form of `command`, so the Go binary is process 1 and receives `SIGTERM` directly, which is what graceful shutdown needs. A shell wrapper would swallow it. Match the stop timeout to the application's grace: a worker needs a 20 s grace to release jobs, and schedulerd drains for up to 15 s, so compose gives both 30 s before Docker sends `SIGKILL` (Docker's default of 10 s would cut the scheduler's drain short).

**Docker: `depends_on` waits for start, not readiness, unless you add a health check.** Postgres has one, and the schedulers wait for it to be healthy.

**Docker: a rate limit is an outage.** Pulls from Docker Hub were rate limited while building this, so images come from a mirror. Pin and mirror what your CI depends on.

**Prometheus: `rate()` needs two samples of the same series.** A counter that first appears already incremented has no starting point, and the first jump is invisible. This hid nine real lease expiries (finding F-2). Initialise every known label combination to zero at startup.

**Prometheus: labels are an index, and every distinct value is a new series.** No metric carries a job id or a worker id. Be careful with `kind`: it is bounded only because someone controls which kinds exist. If users can invent kinds, it stops being safe as a label.

**Prometheus: choose the range for the scrape interval.** Scraping every 5 s, a `rate()` window of one minute holds about twelve points; a window shorter than a few scrape intervals gives noisy or empty answers.

**Grafana: provision, do not click.** The datasource and dashboard load from files in `deploy/grafana/`, so the dashboard is reviewable in a pull request and reappears after `docker compose down -v`. A dashboard that exists only in someone's browser is not part of the system.

**Alert on symptoms.** The four rules cover invariant violations, dead-job growth, high dispatch delay and sustained lease expiries, all things a user or operator would feel, not CPU graphs.

:::key In one breath
Go: stop every goroutine, cancel with a cause, use monotonic time, coalesce signals with a capacity-one channel. PostgreSQL: `SKIP LOCKED` gives parallel claimers but no strict order, force the picking CTE with `MATERIALIZED`, put the fence in the `WHERE`, make partial indexes match their predicates, and let constraints and triggers guard what code might forget. gRPC: deadlines are not leases, so make every settle repeatable, balance explicitly and return error codes. Docker: signals reach PID 1 and grace periods must agree. Prometheus: initialise counters at zero, keep labels bounded, and alert on what users feel.
:::

@back faq | Interview question bank | Forty-four questions grouped by the parts of this document, each with the answer a strong candidate would give. Where an answer has a number, it is a number we measured.

### The problem and the design

**Q1. Why build a job scheduler on PostgreSQL instead of using a message broker?**

Because the jobs are rows that need transactions, queries and a history, and PostgreSQL already gives all three. A job can be submitted in the same transaction as the business data that caused it, which a broker cannot do without a two-phase protocol. The cost is that the database is the throughput and availability ceiling (about 2,800 jobs per second on our four-core test machine), which is fine for most workloads and wrong for millions of messages per second.

**Q2. What does "at least once" mean here, and why not "exactly once"?**

A job may run more than once, never less. A worker can finish the work and die before saying so, and nothing can tell that apart from a worker that never finished. Exactly-once processing is impossible without the handler's side effects taking part in the same transaction, so the design promises exactly one *recorded success* per job and hands handlers the job id and fence to make their own side effects idempotent.

**Q3. What are the three kinds of process?**

`schedulerd`, which is stateless and holds the API, the background loops and the wakeup hub; workers, which pull jobs and run handlers; and PostgreSQL, the only place state lives. Because the schedulers are stateless, you can run several and kill any of them.

**Q4. What guarantees does a lease give, and what does it not?**

It gives a time window in which one worker owns a job. If the worker stops renewing it, the window closes and another may take over. It does not guarantee the first worker has stopped running, which is why a lease alone is unsafe and needs a fence.

### Data and time

**Q5. Why is there an `attempts` table when `jobs` already has a state?**

`jobs` shows only the latest state. To tell a retried settle from a stale one, the server needs the history: which fence produced which outcome. An immutable row per claim gives that, makes "one success per job" an index, and records `claimed_at` for measuring dispatch delay. It costs one insert per claim, about 13% of raw claim throughput in our measurement (E10).

**Q6. What is a fencing token?**

A number that increases on every claim. Every settle carries the fence it was given, and the database applies it only if that equals the job's current fence. A worker that was paused and replaced holds an old fence and is refused, so it cannot overwrite the new owner's work.

**Q7. Why does the clock live behind an interface?**

So tests can move time. With a virtual clock, "the lease expires after a minute" is an instant assertion, not a one-minute sleep, and a test can place events at exact moments. In production the database's own clock is used.

**Q8. Why are the lease and fence checks in the SQL and not in Go?**

Because a check in Go and a write in SQL can be separated by another transaction. Putting the fence in the `WHERE` clause makes check and write one atomic step, and a stale settle just matches zero rows.

### Protocol

**Q9. Walk through a claim.**

The worker asks for up to as many jobs as it has free slots. The server runs one statement per queue: a `MATERIALIZED` CTE selects ready, due rows with `FOR UPDATE SKIP LOCKED` in `(run_at, id)` order, a second CTE flips them to running with a new fence and lease, and a third inserts the attempt rows. The response carries each job, its fence and the lease length.

**Q10. Why `SKIP LOCKED`?**

Without it, parallel claimers queue up behind each other's row locks and throughput collapses to one at a time. With it, each takes the rows nobody else has, at the price of strict ordering.

**Q11. How does the worker know how long it has?**

It records the time *before* sending the claim and counts the lease from there, so its deadline is never later than the server's. Using the response time instead would add network delay to the worker's side and let it think it had more time than it did.

**Q12. Why heartbeat in batches per worker?**

One RPC per job costs one round trip and one statement each. Batching all of a worker's jobs into one call cut heartbeat RPCs about 90 times and database CPU about 11 times in E3. The rows still get updated, so writes per second stay about the same.

**Q13. A worker's heartbeat response is lost. What happens?**

The worker keeps the old deadline, so the job is not extended in the worker's view, but the server did extend it. On the next beat, the worker retries; if it has run out of time locally it cancels the handler and never settles, and the server's lease runs out later and the reaper takes the job. Both sides erring toward giving up is what keeps it safe.

**Q14. Why must a worker never settle a job it believes it lost?**

Because the job may already belong to someone else, and a late settle racing the new owner is exactly the problem fencing exists to stop. Not sending at all is the cheapest correct behaviour.

**Q15. How do retries and backoff work?**

A failed attempt returns the job to `ready` with a later `run_at`, computed with exponential backoff and jitter, until `max_attempts` is reached, at which point it is `dead`. An operator can requeue dead jobs. Releasing a job on shutdown refunds the attempt, because it was not the job's fault.

**Q16. What is the difference between a reaper requeue and a release?**

Both return a job to `ready`. A release is the worker saying "I could not finish, run it elsewhere" and does not consume an attempt. A reap is the system noticing a lease ran out and does consume one, because the job might have crashed the worker.

### Waiting and schedules

**Q17. Why long-poll instead of having workers poll quickly?**

Quick polling spends database statements to learn nothing most of the time. A long-poll holds one request open on the server and answers the moment work arrives, so idle cost is near zero and latency is about a millisecond in-process (1.3 to 1.6 ms in E9).

**Q18. What is a lost wakeup, and how do you prevent it?**

If a worker checks for work, finds none, and only then starts listening, a job submitted in between is missed until the next poll. Subscribe first, claim second: a notification that arrives during the claim is already waiting in the channel.

**Q19. What did E9 show and what did you do about it?**

The 250 ms ticker woke every waiter and each ran its own claim, costing about 4 statements per second per idle worker, 1,055.8 per second at 256 workers. The fix runs one readiness query per tick and wakes only queues with claimable work: 10.3 statements per second, a drop of about 100 times, with wake-up latency unchanged.

**Q20. Why did the pool acquire time look worse after the fix?**

Because our first measurement was a mean since startup. With fewer cheap acquires to dilute the startup burst, the average rose even though steady state improved. Measuring over a fixed window fixed the benchmark, not the system.

**Q21. How do you make a recurring schedule fire exactly once across several schedulers?**

Each slot has an identity, `(schedule_id, fire_at)`, under a unique index, and the materializer inserts with conflict handling. Any number of schedulers may try; the database lets one succeed.

**Q22. What happens if the system is down across several slots?**

It depends on the schedule's policy. `skip` creates nothing if more than one slot was missed, `fire_once` (the default) creates one job for the latest slot, and `catch_up` creates a job for each missed slot up to a cap. In every case `next_fire_at` moves to just after the latest slot, computed arithmetically so a year-long gap costs the same as a minute.

### Worker

**Q23. What is the slot semaphore for?**

It bounds concurrency. The worker never claims more jobs than it has free slots, so it cannot be handed work it has no room to run, and a lease never ticks away while a job waits in a local queue.

**Q24. What happens on shutdown?**

The worker stops claiming, gives running handlers a grace period (20 s by default) to finish normally, then cancels the rest with a shutdown cause and releases their jobs so another worker can take them at once. If the process is killed instead, the reaper recovers the jobs after one lease.

**Q25. A handler ignores its context and runs forever. Now what?**

The library cannot stop a goroutine, so it marks the job lost when its lease ends and stops heartbeating, while the handler runs on. The honest guidance is that handlers must honour cancellation; the system protects *state* from a runaway handler but not CPU.

### Server, observability

**Q26. Why does only one package write SQL?**

So every statement, retry and error mapping is reviewable in one place, and the server layer cannot accidentally depend on a query. It also makes it possible to swap the clock and the connection source in tests.

**Q27. How do database errors become gRPC statuses?**

The store tags errors, and the server maps a recognised constraint or trigger failure to a status code plus an `ErrorInfo` reason. A fence mismatch becomes `FAILED_PRECONDITION` with reason `STALE_FENCE`, so clients branch on a code.

**Q28. How would you debug "jobs are slow"?**

Start with dispatch delay p99 on the dashboard. If the ready count climbs while running is flat, workers are missing or saturated; check slot saturation and lease expiries. If delay climbs with ready flat, suspect claim contention and look at pool acquire time. If lease expiries spike with healthy workers, the lease is shorter than the handlers' tail latency.

**Q29. What would you alert on?**

Dispatch delay p99, dead-job growth, sustained lease expiries and any invariant violation. Not queue depth alone: a deep queue that drains fast is healthy.

**Q30. Why was a real lease-expiry spike invisible on the dashboard?**

A labelled counter was created on first increment, so the first scrape already read 9 and `increase()` had nothing to compare it against. Initialising every label combination at zero fixed it. The lesson is to test your dashboards with real faults, not only your code.

### Testing

**Q31. Why no unit tests?**

A deliberate trade. The risky behaviour is interaction between processes and the database, which a unit test of a pure function cannot see. We keep one end-to-end suite and a chaos harness. The cost is slower diagnosis when something fails and no quick loop on tiny changes.

**Q32. Name three invariants and how each is enforced.**

I3, one job per schedule slot, is a unique index. I5, the fence changes only on claim and by exactly one, is a trigger. I9, no wrong `STALE_FENCE` reply, is checked after a run by comparing each worker's settle log against the `attempts` table.

**Q33. How does the chaos harness make failures reproducible?**

The fault schedule is a pure function of a seed, with fixed times and targets, so the same seed replays the same faults. A failing schedule is saved as JSON and checked in as a regression test.

**Q34. What does shrinking do?**

It removes faults, then jobs, then job duration, as long as the run still fails (any of three replays counts), to leave a minimal reproduction. We have not yet had a real failure to shrink, so it is designed and unproven.

**Q35. How would a lost response show up in the chaos results?**

As a replay: the worker retried a settle the server had already recorded, and the server answered it as a replay, not as stale. Our smoke seeds recorded 5 to 22 of them, which shows the fault reached that code path.

### Performance

**Q36. What limits throughput, and how do you know?**

PostgreSQL on a small machine. Throughput flattened near 2,800 jobs per second with one scheduler, and adding schedulers lowered it (2,764, then 2,370, then 2,165 jobs per second), which points at the shared database and not at the Go code.

**Q37. Why did more scheduler instances make it slower?**

Each adds its own connection pool, and on four cores they all contend for the same CPU and row locks. More instances buy availability, not throughput, on this machine. With a database that had spare capacity the result could differ, and we did not test that.

**Q38. What happens at twice capacity?**

Completions fall to 64% of nominal (1,023 per second against 1,600), the queue grows by about 2,180 jobs per second and dispatch p99 reaches 13.5 s. Throughput falls because claiming from a long queue under contention costs more, and there is no backpressure at submit.

**Q39. How did you choose the lease length?**

The recovery time equals the lease minus the time already elapsed, and we saw no false expiries from 5 s to 60 s on a 200 ms job load. The default is 30 s, which is conservative for that workload; it is a judgement about handler tail latency in real systems, not a measured optimum.

### Operating it

**Q40. How do you deploy a schema change with several schedulers running?**

Migrations run under an advisory lock so only one instance applies them. For safety, a change must work with both the old and the new code running at once: add columns and indexes first, deploy code that uses them, and only later remove what is unused.

**Q41. What is the single point of failure?**

PostgreSQL. The schedulers and workers are stateless and replaceable. In production it needs a standby, and monitoring on pool acquire time and dispatch delay as early warnings.

**Q42. What would you change before production?**

Real secrets instead of the demo passwords, TLS and authentication on the API (both are non-goals in the brief), a replicated database, backpressure on submit, and a runtime image without the benchmark tool. And a completed soak test, so retention and vacuum settings come from data.

### Putting it together

**Q43. Walk me through what happens when a worker is frozen for longer than its lease.**

The worker stops heartbeating, so the server's lease runs out and the reaper marks the attempt expired and returns the job to `ready`, bumping the fence on the next claim. Another worker takes it and completes it. When the frozen worker wakes, its local deadline has passed, so it cancels the handler and sends nothing. If it did try to settle, the old fence would be refused. We tested exactly this with a `SIGSTOP` fault and an in-process virtual-clock test.

**Q44. What changed between your first design and the final one, and what did measuring teach you?**

Three things changed because of measurement. The idle long-poll cost was found with E9 and fixed with a single readiness query, about 100 times cheaper. A heartbeat-start bug (F-1) and an invisible-counter bug (F-2) were found by running the real system and watching it, not by tests. And the claim that more schedulers mean more throughput turned out to be false on our hardware. The common thread is that every one of those was found by measuring the running system, not by reasoning about the design.
