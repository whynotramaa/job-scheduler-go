@part I | The problem | Running a function later sounds trivial, and it is, right up until a machine dies halfway through. This part describes the work jobsched exists to do, the four ways that work goes wrong, and the exact promises we make about it. We will also say plainly what we do not promise, because a scheduler that overclaims is more dangerous than one that underclaims. | where1

## 1. Why background jobs exist

A customer at Larkspur clicks *Pay*. The web server charges the card, writes the order, and now has to send a receipt. It could open an SMTP connection right there, inside the request, but the mail server might take two seconds or time out entirely, and the customer would stare at a spinner while it did. Worse, if the web process crashes after charging the card and before sending the mail, the receipt is simply gone. Nobody will ever know it was owed.

So the web server does something smaller and safer. It writes down "send receipt for order 9917" in a durable place and returns immediately. Some other process, a **worker**, picks that note up later and does the slow, flaky part. The note is a **job**. The durable place that holds jobs and hands them out is a **job scheduler**.

That is the whole idea, and it shows up everywhere: resizing uploaded images, charging subscriptions on the first of the month, sending webhooks, rebuilding search indexes, generating nightly reports. Every one of them has the same shape: the request that wants the work cannot wait for it, and the work must not be lost.

jobsched handles three kinds of work. **One-off jobs** run as soon as possible (the receipt). **Delayed jobs** run at a given time (`run_at` in the future, or a retry after a backoff). **Recurring schedules** produce one job per interval (the nightly report). All three end up as rows in one PostgreSQL table, and all three are executed by the same workers.

:::story Picture this
A restaurant kitchen. Waiters do not cook. They write the order on a ticket and pin it on the rail, and they go back to the floor. Cooks take tickets off the rail when they have a free burner. If a cook burns their hand and leaves, the ticket they were holding must find its way back to the rail, or a table never gets fed. The rail is the scheduler, the tickets are jobs, the burners are worker slots. Almost every hard problem in this document is a version of "what happens to the ticket when the cook disappears".
:::

## 2. The four ghosts: how distributed work goes wrong

Running jobs is the easy part. The hard part is staying correct when the parties involved stop behaving. In a distributed system, a worker can fail in four distinct ways, and each one fools a naive scheduler differently.

@fig ghosts | The four failure modes every decision in jobsched defends against. Only the first one is an honest death; the other three are ghosts that look dead, or alive, when they are not.

The first is the **crash**. The worker process is killed (`kill -9`, an out-of-memory kill, a host reboot). It stops sending anything, ever. This is the easy one, because the worker is truly gone and will never say anything again. The scheduler only has to notice the silence and give the job to someone else.

The second is the **freeze**. The worker process is paused: a 40-second garbage collection pause in some runtimes, a laptop lid closed, a VM migrated live, or in our tests, `SIGSTOP`. To the scheduler it looks exactly like a crash, so the job is handed to another worker. Then the frozen worker wakes up, completely unaware time has passed, finishes the job, and reports success. Two workers now believe they own the same job. This is the ghost that breaks naive designs.

The third is the **partition**. The worker is alive and working, but the network between it and the scheduler is gone. The worker keeps executing; the scheduler sees silence. The mirror image of a freeze: the worker must realize *on its own* that it has probably lost the job, without being told, because nobody can tell it.

The fourth is the **lost response**. The worker reports "job 42 succeeded", the scheduler records it, and the reply is lost on the way back. The worker does not know whether its report landed, so it sends it again. If the scheduler treats the retry as a fresh, conflicting report, it will either double-apply it or wrongly reject it. As we will see in Part VII, our own first design got this exact case wrong.

:::note Why these four and not more
Byzantine failures (a worker that lies on purpose) are out of scope: workers run our code with our credentials. Clock skew is a fifth way things go wrong, but jobsched sidesteps it entirely by never trusting a worker's wall clock, as Part IV explains.
:::

## 3. What we promise, and what we refuse to promise

A scheduler is a contract. Here is ours, numbered so later parts can point back at it.

| # | Guarantee | Enforced by |
|---|---|---|
| G1 | **At-least-once execution.** Every accepted job eventually succeeds, or lands in `dead` after `max_attempts` or on a permanent error. | leases, the reaper, bounded retries |
| G2 | **Fenced settlement.** Only the current attempt can settle a job. Each attempt settles at most once, and no recorded outcome is ever overwritten. | the `fence` counter, conditional `UPDATE`, immutable `attempts` rows |
| G3 | **At most one success per job.** | a partial unique index on `attempts` |
| G4 | **Idempotent settlement.** A retried `Complete`, `Fail` or `Release` whose first try was applied gets `OK, replayed = true`. A different outcome for the same attempt, or an attempt someone else settled, gets `STALE_FENCE`. | lookup of `attempts.outcome` |
| G5 | **One firing per schedule slot**, however many scheduler instances run. | `UNIQUE (schedule_id, fire_at)` and `ON CONFLICT DO NOTHING` |
| G6 | **Idempotent submission.** The same `(queue, idempotency_key)` with the same request returns the original job; with a different request it is rejected. | partial unique index plus a request comparison |
| G7 | **Legal state transitions only.** | a trigger and CHECK constraints |

Now the refusals, which matter just as much.

**We do not promise exactly-once side effects.** This is not a gap we failed to close; it cannot be closed in general. Picture worker A sending the receipt email and then freezing before it can report success. The scheduler, seeing silence, gives the job to worker B, which sends the email again. Nothing inside jobsched can un-send the first email. What jobsched *can* do is make sure only one of those two executions is recorded as the result (G2), and hand each handler two numbers it can use to protect the outside world: the stable job `ID`, which should be passed as an idempotency key to the email provider, and the `Fence`, which increases on every attempt and can be passed to any system that can reject stale writers.

@fig sideeffect | Why exactly-once side effects are impossible from inside the scheduler. The email leaves the building at step 2; no later decision can recall it. The defence lives at the email provider, keyed by the job ID.

**We do not promise ordering.** Within a queue, jobs are claimed in best-effort `run_at` order. Across queues, nothing. Priority is expressed by asking for queues in order (Larkspur's workers ask for `emails` before `reports`).

**We do not promise hard real-time dispatch.** The delay between `run_at` and the moment a worker claims the job is measured (it is our headline latency metric) but not guaranteed.

**We do not promise idempotency forever.** An idempotency key is honoured while its job row exists. Succeeded and cancelled rows are deleted after the retention age, 7 days by default, so the retention period *is* the idempotency window.

:::interview Interview lens
**"Can you build an exactly-once job queue?"** Not for side effects that leave the system. A worker can perform the effect and then die before recording it, and no protocol can distinguish "died before" from "died after" without the external system's help. What you can build is exactly-once *recording* (one committed result per job, enforced by fencing and a unique index) plus at-least-once execution, and then push idempotency to the edge: the handler passes a stable key such as the job ID to the payment or email provider, which deduplicates. Anyone who promises exactly-once delivery is usually describing at-least-once delivery with deduplication.
:::

## 4. Why PostgreSQL is the queue

Most teams reach for a dedicated broker: Redis, RabbitMQ, Kafka, SQS. jobsched uses a plain PostgreSQL table instead, and that is the most consequential decision in the project. Here is the reasoning.

The core operation of a job scheduler is *transactional*: take one ready job, mark it running with a new owner and a new fence, and open an attempt record, all at once or not at all. In PostgreSQL that is one statement. In a broker, it is a message receive plus a separate write to wherever you keep job state, and the gap between those two is exactly where the ghosts of Section 2 live.

Second, the invariants we care about (one success per job, one firing per slot, legal transitions only) are *constraints*. PostgreSQL can enforce them with unique indexes, CHECK constraints and triggers, at the statement that would break them, no matter which piece of Go code had the bug. A broker cannot reject a logically invalid state change; it has no idea what your states are.

Third, most applications already run PostgreSQL and already back it up and monitor it. One source of truth means one thing to operate, one thing to restore, and job submission can share a transaction with the business write that caused it.

| | PostgreSQL table | Redis lists / streams | Kafka | SQS |
|---|---|---|---|---|
| Claim + state change atomic | yes, one statement | needs Lua or a second store | no, offsets only | visibility timeout only |
| Enforce invariants | constraints, triggers | in your code | in your code | in your code |
| Delayed jobs | `run_at` index | sorted sets, by hand | not natively | up to 15 min delay |
| Per-job history | `attempts` table | by hand | by hand | none |
| Throughput ceiling | one PG node | very high | very high | very high |
| Extra system to run | none | yes | yes, plus ZooKeeper or KRaft | managed |

The cost is in the last-but-one row: PostgreSQL becomes the throughput ceiling. On our 4-core test machine one schedulerd peaked near 2,800 jobs per second (Part XIV). That is far more than a single retailer's background jobs need, and it is a ceiling a Kafka cluster would laugh at. We accept it on purpose. The second cost is table bloat: every job row is updated several times, so autovacuum has real work to do, which Section 13 addresses.

:::warn Watch out
"Postgres as a queue" has a bad reputation from naive implementations that `SELECT ... LIMIT 1` and then `UPDATE`, which lets two workers grab the same row, or that `LOCK TABLE`, which serialises every worker. The modern pattern is `FOR UPDATE SKIP LOCKED` (PostgreSQL 9.5, 2016), which lets many claimers take different rows without waiting on each other. Section 18 explains it in detail. If someone dismisses Postgres queues, ask which of the two old patterns they saw.
:::

:::key In one breath
A job scheduler turns "do this later, certainly" into rows that workers claim, run and settle. Workers fail in four ways: crash, freeze, partition and lost response, and the freeze and lost response are the ones that fool naive designs. jobsched promises at-least-once execution, fenced settlement, at most one success per job, idempotent settlement and submission, one firing per schedule slot and legal transitions only; it refuses to promise exactly-once side effects, ordering, real-time dispatch or idempotency beyond the retention window. PostgreSQL is the queue because claiming is transactional and invariants are constraints, at the cost of a single-node throughput ceiling.
:::

@part II | The shape of the system | jobsched has exactly three kinds of process, and only one of them remembers anything. This part draws the whole system, follows one job from submit to deletion, and explains the two structural choices that make everything else simple: stateless schedulers with no leader, and workers that pull rather than get pushed. | where2

## 5. Three kinds of process

**schedulerd** is the server. It exposes two gRPC services: `SchedulerService` for applications and operators (submit, get, cancel, requeue, schedules) and `WorkerService` for workers (claim, heartbeat, complete, fail, release). It also runs five background loops: the reaper, the materializer, retention, a gauge collector and the wakeup hub's ticker. It keeps no state of its own. You can run one or ten, kill any of them at any moment, and start a new one with no recovery step.

**PostgreSQL** is the only thing that remembers. Four tables: `jobs` (one row per job, the current state), `attempts` (one immutable row per claim, the history), `schedules` (recurring definitions), and `exec_log` (test instrumentation, written only in chaos mode).

**Workers** run handler code. A worker is a Go program that imports `pkg/worker`, registers handlers by kind (`send_receipt`, `build_report`), and calls `Run`. The library owns everything protocol-shaped: claiming, heartbeats, lease accounting, settlement retries and graceful shutdown. Handler authors write a function that takes a context and a job and returns a result or an error.

@fig system | The full system. Applications talk to any schedulerd; workers pull from any schedulerd; every schedulerd talks to the one PostgreSQL. No arrow goes between two schedulerd instances, and none between two workers.

Notice what is missing from the figure: there is no arrow between the two schedulerd instances. They never talk to each other. There is no leader, no election, no gossip, no shared cache. Every bit of coordination happens through row locks and unique constraints in PostgreSQL. This is what makes the server stateless, and Section 7 argues that it is the single most valuable simplification in the design.

## 6. The life of one job

Let us follow job 42, Larkspur's receipt, from birth to deletion. Each step names the section that explains it.

@fig life | The life of job 42. Rows in PostgreSQL are the only durable state; everything a worker holds is a copy that the fence can invalidate.

The web app calls `SubmitJob(queue="emails", kind="send_receipt", payload={"order":9917}, idempotency_key="order-9917")`. schedulerd validates the request and inserts a row in state `ready` with `fence = 0` and `attempt = 0`. If the app retries the submit because its own request timed out, the idempotency key returns the same job (Section 17).

A worker with a free slot calls `Claim(queues=["emails","reports"], max_jobs=3)`. schedulerd runs one SQL statement that picks job 42 with `SKIP LOCKED`, flips it to `running`, bumps `fence` to 1 and `attempt` to 1, sets a 30-second lease, and inserts attempt row `(42, 1)`. The worker gets the job body plus the lease *duration* (Section 19).

While the handler runs, the worker sends one batched heartbeat every 10 seconds, extending the lease of every job it holds (Section 23). If the worker dies, heartbeats stop, the lease runs out, and the reaper returns the job to `ready` and marks attempt `(42, 1)` as `expired` (Section 24).

The handler returns. The worker calls `Complete(job_id=42, fence=1, result=...)`. One transaction sets the job to `succeeded` and the attempt to `succeeded`, but only if the job is still `running` at fence 1 (Section 27). Seven days later, the retention loop deletes the row, and its attempts go with it by cascade (Section 36).

:::numbers Measured
In the compose stack, a 200 ms `sleep` job is claimed within a couple of milliseconds of submission and settles right after the handler ends. Dispatch delay is the time from `run_at` to the claim. Under steady load in benchmark E1, median dispatch delay stayed between 0.9 and 2.3 ms on our 4-core machine.
:::

## 7. Stateless servers, no leader

Many schedulers elect a leader: one instance does the dispatching or runs the cron loop, the others stand by. Leader election buys you a single place to make decisions, and costs you a consensus protocol (or a lease in etcd or ZooKeeper), a failover window during which nothing is dispatched, and a whole class of split-brain bugs where two instances both believe they lead.

jobsched skips all of it. Every schedulerd runs every loop, all the time. Two reapers running at once is safe because each picks expired rows with `FOR UPDATE SKIP LOCKED`, so they divide the work instead of duplicating it. Two materializers running at once is safe because the unique index on `(schedule_id, fire_at)` turns a duplicate firing into a no-op insert. Two API servers claiming at once is safe for the same `SKIP LOCKED` reason. The database is already a serialization point; we might as well let it do the serializing.

The consequence is operational simplicity. A schedulerd can be killed with `-9` at any moment. Clients retry against another instance (the worker binary balances round-robin over a list of addresses, decision D-11). There is no recovery step on restart, because there is nothing to recover: no in-memory queue, no cache, no pending state that only that process knew about. The one piece of in-memory state, the wakeup hub, holds nothing but "who is waiting", and losing it only means a worker's long-poll returns early.

:::interview Interview lens
**"How do you avoid two scheduler instances firing the same cron job?"** You can elect a leader, but then you own failover and split-brain. The simpler answer is to make duplicate work harmless and let every instance try. In jobsched each scheduled slot has a natural key, `(schedule_id, fire_at)`, with a unique index on it; materializing inserts `ON CONFLICT DO NOTHING`. If two instances race, the second insert is a no-op. The row lock with `SKIP LOCKED` is only an optimisation that stops them doing the work twice; correctness lives in the constraint.
:::

## 8. Pull, not push

There are two ways to get a job to a worker. The server can **push**: track which workers are connected, how busy each is, and send them jobs. Or the worker can **pull**: ask for work when it has room.

Push requires the server to know worker capacity, which means worker registration, a capacity protocol, and logic for when a worker disconnects mid-push. It also means a slow worker can be overwhelmed: the server keeps sending, the worker's internal queue grows, and memory runs out.

Pull gives you backpressure for free. A Larkspur worker has 16 slots. If 13 are busy, it asks for at most 3 jobs. If all 16 are busy, it does not ask at all; it waits for a slot to free up. The server never needs to know how many workers exist or how busy they are. A worker that disappears simply stops asking.

@fig pull | Pull-based claiming. The worker asks for exactly as many jobs as it has free slots, so no queue builds up inside the worker and no capacity protocol is needed.

The usual objection to pull is latency and wasted polling: if the queue is empty, a worker that asks every 100 ms wastes database queries, and a worker that asks every 10 s adds up to 10 s of delay. jobsched answers with a **long-poll**: if there is nothing to claim, the server holds the request open for up to 30 seconds and answers the moment a job arrives. Part VIII is about how to do that without holding a database connection per waiting worker.

:::key In one breath
Three process kinds: stateless schedulerd instances that serve two gRPC services and run five loops, one PostgreSQL that holds all truth in `jobs`, `attempts` and `schedules`, and workers that run handlers through `pkg/worker`. A job is a row that goes `ready`, then `running` with a fence and a lease, then terminal, and is deleted after the retention age. There is no leader: `SKIP LOCKED` divides concurrent work and unique constraints make duplicates no-ops, so any instance can die at any time. Workers pull exactly as many jobs as they have free slots, which is backpressure without a capacity protocol, and long-polling removes the latency cost of pulling.
:::
