@part X | The worker library | Handler authors write a function; the library does everything hard. This part opens up `pkg/worker`: the slot semaphore, the claim loop that never asks for more than it can run, the per-job deadline timers, the batched heartbeat, the rule that a lost job is never settled, the settlement retry loop and the graceful shutdown. It also tells the story of the first bug we found in it. | where10

## 37. The contract a handler sees

A handler is one function. It receives a context and a job and returns a result or an error:

```go
type Handler func(ctx context.Context, job Job) (result []byte, err error)

type Job struct {
    ID          int64  // stable across attempts: the idempotency key toward external systems
    Fence       int64  // increases on every attempt: pass to resources that can reject stale writers
    Attempt     int32
    MaxAttempts int32
    Queue, Kind string
    Payload     []byte
}
```

Larkspur's receipt handler looks at `job.Payload` for the order number, sends the email with `job.ID` as the provider's idempotency key, and returns. A `nil` error becomes `Complete`. An error becomes `Fail` and the job is retried with backoff. Wrapping an error with `worker.Permanent(err)` becomes a `Fail` with `permanent = true`, which skips the retries and goes straight to `dead`: a declined card will not be approved by trying five times.

Three behaviours are defined so authors do not have to think about them. A handler **panic** is recovered, logged with its stack, and turned into an ordinary non-permanent failure, so a bug in one job never takes the worker process down. A job whose `kind` has no registered handler becomes a **permanent** failure with the error "unknown kind", because retrying will never find a handler that is not deployed. And the handler's `ctx` is **cancelled when the lease is lost**, so a well-behaved handler returns promptly instead of working on a job that is no longer its own.

:::warn Watch out
Cancellation is cooperative. If your handler ignores `ctx` and runs a 10-minute loop, the library cannot stop it; it can only refuse to settle the result when the loop finally ends. Pass `ctx` to every database call and HTTP request inside a handler, and check `ctx.Err()` in long loops.
:::

## 38. Slots and the claim loop

A worker has `S` slots, implemented as a buffered channel used as a **semaphore**: acquiring a slot sends into the channel, releasing it receives. The channel's capacity is the hard limit on concurrency, and there are no other queues anywhere in the worker, so memory use is bounded by construction.

@fig workerarch | The worker library's moving parts. One claim loop, one heartbeat loop, one goroutine and one timer per running job. The semaphore is the only thing the claim loop waits on, which is what makes the pull model self-limiting.

The claim loop does the following, forever. It **blocks until at least one slot is free**, then greedily takes every other free slot without blocking, so it knows exactly `n` slots it can fill. It records `t0 = time.Now()` (Part IV: before the request leaves), sends `Claim(max_jobs = n, wait = 30s)`, and for each job returned starts a goroutine with local deadline `t0 + lease`. Slots it reserved but did not fill (the server had fewer than `n` jobs) are released immediately. If the claim fails, it backs off with jittered exponential delay (100 ms to 5 s) and tries again.

The result is the property from Part II: the worker never has more jobs than slots, and it never asks for more than it can run. There is no admission queue, and nothing to overflow.

## 39. Lease accounting and the heartbeat loop

Every running job has a **local deadline** and a timer. The timer is a `time.AfterFunc` set to fire at the deadline; if it fires, `loseLease` cancels the job's context with the cause `errLeaseLost`, increments `worker_lease_lost_total`, and marks the job lost.

One heartbeat loop serves all jobs. Every `lease/3` it gathers the `(id, fence)` of every running job that is not lost, notes `tSend = time.Now()`, and sends one batched `Heartbeat` (in chunks of up to 1,000 refs, to respect the server's batch cap) with an RPC deadline of 80% of the interval, so a slow heartbeat fails before the next one is due. On success, every job *not* in the response's `lost` list gets a new deadline `tSend + lease`, and its timer is reset. Jobs the server lists as lost are cancelled at once.

@fig leasetimeline | One job's local deadline over time with a 30 s lease. Each successful heartbeat, sent every 10 s, pushes the deadline to the send time plus 30 s. If heartbeats stop succeeding, the deadline is reached, the timer fires and the handler's context is cancelled, before the server's own deadline.

Two details prevent subtle bugs. The new deadline is `tSend + lease`, **not** `now + lease` taken when the reply arrives, because the server started the new lease sometime after `tSend` (the same pessimism as `t0` in Part IV). And a job that has *finished its handler and started settling* is no longer subject to deadline cancellation, and its heartbeats continue until settlement resolves (decision D-11): the result is ready and fencing makes a late settlement safe, while abandoning it would only cause a pointless rerun.

### The first bug we found in it

Our first manual smoke test ran `schedulerd --lease 3s` with one worker and a 20-second `sleep` job. The worker logged `lease lost: local deadline passed` three seconds after claiming, and the job was re-run on every attempt. The cause (finding F-1): the heartbeat loop slept `lease/3` before its first beat using the worker's *initial* lease of 30 s, because the real lease is only learned from the first `Claim` reply. With a 3 s server lease, the first heartbeat would go out at 10 s, long after the local 3 s deadline. The fix is a `kick` channel: the claim loop signals the heartbeat loop whenever the lease it receives differs from the one it holds, and the heartbeat loop restarts its timer at the new `lease/3`. It is the kind of bug a unit test with a mocked clock would not find, and it is why the tests in Part XIII run real processes.

## 40. Never settle a lost job

When a handler returns, `execute` takes the worker's mutex and checks: if the job is already marked lost, or its deadline has passed (even if the timer has not fired yet), it marks the job lost and **returns without settling**. The result is dropped. Otherwise it marks the job as settling and proceeds.

Why drop a perfectly good result? Because after the local deadline the job may belong to someone else. Settling would, at best, be rejected as `STALE_FENCE` and, at worst, race a replacement worker for the same attempt. The server will notice the lost lease through the reaper and re-queue the job. Work is repeated; correctness is not at risk (G1 is at-least-once). The exception, from the previous section, is a handler that has already returned *before* its deadline: that settlement goes ahead, because the fence will arbitrate any late race.

:::numbers Measured
`TestWorker_LeaseLoss_CancelsAndNeverSettles` uses a virtual clock and a 3 s lease with `MaxAttempts = 1`, freezes heartbeats, lets the lease pass and asserts that the handler's context is cancelled and no settlement RPC is sent. The first version of that test failed because the job was re-claimed and the handler closed a channel twice; submitting with `MaxAttempts = 1` made the test deterministic (a test bug, not a library bug).
:::

## 41. Settling, retrying and shutting down

Settlement uses a context that is **not** cancelled when the job's own context is, because a job cancelled for shutdown still has to tell the server it is being released. The call retries with jittered exponential backoff (50 ms to 2 s), each attempt with a timeout of `min(lease, 10 s)`, until one of four things happens: success (including `replayed = true`), `STALE_FENCE` (logged at warn level, never an error), `NOT_FOUND` or `INVALID_ARGUMENT` (logged, nothing more can be done), or a give-up deadline of **twice the lease**. Retrying is safe *because* the server answers replays with OK: this is the payoff of Part VII.

@fig shutdown | Graceful shutdown on SIGTERM. The worker stops claiming, gives running handlers a grace period, then cancels the survivors with a special cause. A handler that returns because of that cause is settled as Release, which refunds the attempt, instead of Fail.

On `SIGTERM` or `SIGINT` the claim loop stops, and `Run` waits up to `grace` (default 20 s) for running handlers to finish normally. After that it cancels the remaining job contexts with cause `errShutdown`. When `execute` sees that cause, it sends `Release` instead of `Fail`: the job went back to `ready` immediately, and while `release_count < 10` the attempt is refunded, so rolling restarts never consume retry budget (Section 27). Then `Run` returns after every settlement has resolved or timed out.

One honest edge is documented as D-11: a `Claim` that committed on the server just before the signal arrived is lost to the worker (its response is cancelled with the rest). That job comes back through the reaper after one lease. It is a delay, not a loss.

:::interview Interview lens
**"How should a worker shut down without losing or duplicating work?"** Stop pulling new work first, then give in-flight work a bounded grace period to finish. For what is still running at the deadline, cancel its context and hand the job back explicitly (a release that refunds the attempt, so deploys do not burn retry budgets) rather than letting the lease expire, which would add a full lease of latency. Make the final RPCs retry-safe with idempotent settlement, and use a context that survives the cancellation so the handoff can actually be sent. Crashes are the case you cannot handle in the worker; that is what leases and the reaper are for.
:::

:::key In one breath
A handler is `func(ctx, Job) ([]byte, error)`; panics and unknown kinds become failures, and the context is cancelled on lease loss. The worker uses a channel semaphore of `S` slots, a claim loop that asks for exactly the free slots after recording `t0`, one goroutine and one `AfterFunc` deadline per job, and one batched heartbeat every `lease/3` that sets each deadline to `tSend + lease`. A job whose deadline passed or that the server lists as lost is cancelled and never settled. Settlement retries with backoff until OK, `STALE_FENCE`, `NOT_FOUND` or twice the lease, on a context that survives cancellation. Shutdown drains for a grace period, then cancels with a shutdown cause so jobs are released and the attempt is refunded.
:::
