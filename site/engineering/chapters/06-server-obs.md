@part XI | Inside schedulerd | The server is thin on purpose: validate, call the store, map the result to a status. This part covers the package boundaries that keep SQL in one place, how database errors become gRPC statuses with machine-readable reasons, the interceptors, the background loops and the order in which the process shuts down. | where11

## 42. Layers and who may know what

```
cmd/schedulerd    wiring and signals
internal/server   gRPC handlers, validation, error mapping, interceptors
internal/scheduler  reaper, materializer, retention, gauges, wakeup hub
internal/store    ALL SQL; the only package that imports pgx
internal/clock    Clock and Rand interfaces (+ virtual versions for tests)
```

@fig layers | Dependencies point downward only. The server never sees SQL or pgx types; the store never sees gRPC. Each layer defines the interface it needs from the one below, in its own package, so tests can replace the lower layer.

Two rules keep this honest. **SQL lives only in `internal/store`**, as named constants next to the function that runs them, always parameterised, never built from strings. And **interfaces are defined by the consumer**: the scheduler package declares the small `Store` interface it needs (reap, materialize, retain, count) rather than importing a giant interface from the store. This is the Go proverb "accept interfaces, return structs" applied across a package boundary, and it is what lets the loops be exercised against a real store in the e2e suite without any mocking framework.

The brief had one self-contradiction we resolved (BC-1): it says SQL lives only in `internal/store` and also that the invariant queries live in `internal/invariants`. We put the SQL in the store and made `internal/invariants` the single entry point that the e2e suite, the chaos harness and `jobctl check` all call. It adds the checks that need data from outside the database (the worker settle logs, a metrics scrape).

## 43. From database error to gRPC status

The store returns **sentinel errors** (`ErrNotFound`, `ErrStaleFence`, `ErrNotCancellable`, `ErrIdempotencyConflict`, `ErrInternalInvariant`, `ErrUnavailable`) wrapped with `%w`. Only `internal/server` knows gRPC, and it translates with `errors.Is`:

@fig errormap | The complete mapping. The gRPC code is coarse and standard; the ErrorInfo reason is the precise, stable string that clients switch on. A worker tells STALE_FENCE from any other FAILED_PRECONDITION by the reason, not by the message.

| Condition | gRPC code | `ErrorInfo.reason` |
|---|---|---|
| Invalid input | `INVALID_ARGUMENT` | `VALIDATION` |
| Unknown job or fence | `NOT_FOUND` | `NOT_FOUND` |
| Stale settlement | `FAILED_PRECONDITION` | `STALE_FENCE` |
| Cancel of a non-ready job | `FAILED_PRECONDITION` | `NOT_CANCELLABLE` |
| Idempotency key reused differently | `ALREADY_EXISTS` | `IDEMPOTENCY_KEY_REUSED` |
| Database unavailable or timeout | `UNAVAILABLE` | `STORE_UNAVAILABLE` |
| Invariant violation | `INTERNAL` | `INVARIANT` |

Why a separate reason string at all? Because gRPC codes are a small fixed vocabulary, and two different conditions share `FAILED_PRECONDITION`. The reason travels in a standard `google.rpc.ErrorInfo` detail (domain `jobsched.v1`), which every language's gRPC library can decode. Our settle log records the reason (decision BC-5) so the chaos checker can distinguish `STALE_FENCE` from the other precondition failure.

On the store side, PostgreSQL SQLSTATE codes are classified once. Codes `23514`, `23502`, `23503` and `23505` mean an invariant broke: they are logged at error level with the SQL and parameters, counted exactly once in `sched_invariant_violations_total`, and never retried. Deadlock (`40P01`) and serialization failure (`40001`) are retried up to three more times with 5 to 30 ms of jitter. Statement timeout (`57014`), connection-class errors (`08xxx`), admin shutdown (`57P0x`) and `53300` (too many connections) become `ErrUnavailable`, which clients retry. A context cancelled by the client becomes `CANCELED`, not an error worth alerting on.

:::warn Watch out
Counting an invariant twice is easy: the lowest layer counts it, then the layer above wraps and counts again. We had exactly this bug, caught while building the metrics: sentinel errors now pass through unchanged, and Go-side invariants (a count mismatch inside a transaction) are counted once through a single helper. A metric that must stay at zero is only useful if one violation reads as one.
:::

## 44. Interceptors and deadlines

Every RPC passes through the `Observe` interceptor. It does two things: it records `grpc_server_handled_total{grpc_method,grpc_code}` and a latency histogram, and it applies a **server-side deadline** of 10 seconds (decision D-7), with `Claim` getting its long-poll wait added on top. A client with no deadline of its own, or a hung database, cannot hold a goroutine forever. We wrote this as a short interceptor instead of adding the `go-grpc-middleware` dependency (decision D-2).

Underneath it, three timeouts apply on every pool connection: `statement_timeout` (default 5 s), `idle_in_transaction_session_timeout` (10 s) and a session `timezone` of UTC. The idle-in-transaction timeout is the important one operationally: a transaction left open by a bug would otherwise hold row locks, block the reaper and bloat the table until someone notices.

In chaos mode two more interceptors exist, and they refuse to start unless `JOBSCHED_ALLOW_CHAOS=1` is also set. `ChaosServer` runs *after* the handler has committed and can then drop the response (return `UNAVAILABLE`), which simulates a lost reply, the exact case settlement idempotency exists for. `ChaosClient` runs in the worker and can fail a call before it is sent or delay it.

## 45. The loops and the shutdown order

Five loops run under one `errgroup`: the hub ticker (250 ms, ±20% jitter), the reaper (1 s), the materializer (1 s), retention (1 min) and the gauge collector (10 s), each ±10% except the hub. Jitter on every interval keeps several instances from firing in lockstep. The gauge collector resets the `sched_jobs` gauge before setting it, so a queue that became empty reads zero instead of showing its last value forever.

Shutdown has an order, and the order matters:

@fig shutdownorder | schedulerd's shutdown order. The gRPC health service goes first so clients stop picking this instance, the hub closes so long-polls return at once, in-flight RPCs drain for up to 15 seconds, then the loops stop and the pool closes.

The process catches `SIGTERM` and cancels a root context. Then: flip the gRPC health service to `NOT_SERVING` (so load balancers stop sending new work), close the hub (every waiting long-poll returns an empty response immediately instead of holding the drain for 30 seconds), call gRPC `GracefulStop` to let in-flight RPCs finish, falling back to a hard `Stop` after 15 seconds, then stop the loops (the HTTP server for `/readyz` and `/metrics` goes with them, so it keeps answering during the drain) and close the pool. Getting the hub-before-drain order wrong makes every graceful shutdown take the full long-poll time.

Migrations run before serving if `--migrate` is set, under goose's PostgreSQL advisory-lock session locker, so three instances starting together apply each migration exactly once while the others wait. A separate `schedulerd migrate` subcommand applies migrations and exits, for `make migrate`.

:::key In one breath
Layers point down: `cmd`, `server`, `scheduler`, `store` (the only SQL and pgx), with consumer-defined interfaces. The store returns sentinel errors; only the server maps them to gRPC codes plus a stable `ErrorInfo.reason` (`STALE_FENCE`, `NOT_CANCELLABLE`, `IDEMPOTENCY_KEY_REUSED` and so on). SQLSTATEs `23514`, `23502`, `23503`, `23505` are counted-once invariant breaks; `40P01` and `40001` retry up to three times; timeouts and connection errors become `UNAVAILABLE`. Every RPC gets a 10 s deadline, every pool connection a statement and an idle-in-transaction timeout. Five jittered loops run under an errgroup; shutdown flips gRPC health to `NOT_SERVING`, closes the hub, then drains gRPC for up to 15 s, then stops the loops.
:::

@part XII | Seeing what it does | A scheduler you cannot see into is a scheduler you cannot trust. This part lists every metric and why it exists, how the Grafana dashboard answers the questions an on-call engineer asks, which alerts fire and why, and what the logs carry. | where12

## 46. The metrics, by the question they answer

Every process exposes `/metrics`, `/healthz`, `/readyz` and the `pprof` handlers on a separate HTTP port, apart from the gRPC port, so scraping and profiling never compete with job traffic. The metrics fall into groups by the question they answer.

**"Is work flowing?"** `sched_jobs_submitted_total{queue}` and `sched_jobs_deduplicated_total{queue}` count intake. `sched_jobs{queue,state}` is a gauge sampled every 10 s by the gauge collector: the depth of each state per queue. `sched_dispatch_delay_seconds{queue}` is the **headline latency metric**: `claimed_at − run_at` for every claim, measured from values the claim statement returns. It answers "how long did a job wait after it was due". `sched_claim_duration_seconds` is the claim statement's own latency, a proxy for contention.

**"Are workers healthy?"** `sched_lease_expired_total{queue}` counts reaper expiries: every one is a worker that died, froze or lost the network. `worker_lease_lost_total` is the worker-side twin. `worker_slots_in_use` is saturation. `worker_job_duration_seconds{kind}` is handler runtime.

**"Is the protocol working?"** `sched_settle_rejected_total{rpc}` counts stale settlements rejected; `sched_settle_replayed_total{rpc}` counts retried settlements answered as replays. Both are *expected* to be non-zero after faults, and both together are the live view of fencing. `sched_retries_total` and `sched_dead_total` show retry pressure and poison jobs.

**"Is something broken?"** `sched_invariant_violations_total` must stay at zero. `db_pool_acquire_seconds` shows pool contention. gRPC server metrics and the standard Go runtime and process collectors complete the set.

:::warn Watch out
Counters created lazily break rate queries. A Prometheus `rate()` or `increase()` needs two samples of the same series. A counter with labels is created the first time you call `.WithLabelValues(...).Inc()`, so the first sample you scrape may already read 9, and `increase()` over a window that starts before the series existed returns nothing. We hit this on the lease-expiry panel (finding F-2): nine real expiries were invisible. The fix is to initialise every known label combination to zero at start-up, and to initialise per-queue counters for each queue the gauge collector sees.
:::

## 47. The dashboard and what each panel tells you

@fig dashmap | The provisioned Grafana dashboard: four stat tiles on top and ten time series below. The top row is the single glance: invariants, ready, running, dead. Below it, flow, protocol health and resources.

Grafana is provisioned from files in `deploy/grafana/`: a Prometheus datasource, a dashboard provider and the dashboard JSON, so `docker compose up` produces a working dashboard with no clicking. The top row is four stat tiles: invariant violations (green at 0, red above), ready jobs, running jobs, dead jobs. Below them: queue depth by state, dispatch delay p50 and p99, claims, completions and submits per second, lease expiries, settlement rejects against replays, retries and dead, worker slot saturation, pool acquire time, the p99 latency of the claim statement and worker lease losses. That makes fourteen panels in all.

How to read it in an incident. Ready jobs climbing while running is flat means workers cannot keep up or are gone: check slot saturation and lease expiries. Dispatch p99 climbing with ready flat means claim contention: check pool acquire time. Lease expiries with healthy workers means the lease is too short for your tail latency. Rejected settlements spiking means workers are freezing or partitioned (and replays spiking means responses are being lost). A non-zero dead count means handlers are failing permanently or exhausting retries, and `last_error` on the job says why.

## 48. Alerts and logs

Four Prometheus rules ship in `deploy/prometheus/rules.yml`. **`JobschedInvariantViolation`** fires on any increase in `sched_invariant_violations_total` over 5 minutes, severity critical: this is always a bug. **`JobschedDeadJobsGrowing`** fires when more than 10 jobs per queue went dead in 15 minutes (sustained 5). **`JobschedDispatchDelayHigh`** fires when p99 dispatch delay on a queue stays above 30 s for 10 minutes. **`JobschedLeaseExpiriesSustained`** fires when expiries exceed 0.1 per second for 15 minutes outside of a planned fault.

Logs are structured JSON through `log/slog`. The worker's per-job logger carries `job_id`, `fence`, `attempt`, `queue` and `worker_id`, and the server's lines carry at least `job_id` and `queue`, so one `grep job_id=42` reconstructs a job's life across processes. Payloads and results are not part of the log lines we write, which is deliberate: they can contain personal data, and a log aggregator is rarely as protected as the database.

:::interview Interview lens
**"What would you alert on for a job queue?"** Four things, in order of how directly they hurt users. Queue age (dispatch delay p99 above a threshold) because that is what users feel. Dead-job growth, because it means work is being permanently lost. Sustained lease expiries, because it means workers are dying or the lease is mis-tuned. And any invariant violation, because it means a bug in the core guarantee. I would not alert on queue depth alone: a deep queue that drains fast is healthy, and a shallow queue with old jobs is not.
:::

:::key In one breath
Metrics answer four questions: is work flowing (intake, `sched_jobs` depth, dispatch delay as the headline), are workers healthy (lease expiries, slots in use), is the protocol working (settle rejects against replays) and is something broken (invariants at zero, pool acquire time). Labelled counters must be initialised at zero or `rate()` misses their first jump (F-2). Grafana is fully provisioned from files; the four alerts cover invariants, dead growth, dispatch delay and sustained lease expiries. Logs are structured JSON with job identity on every line and never carry payloads above debug.
:::
