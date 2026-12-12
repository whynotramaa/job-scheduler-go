# Decisions

One entry per choice the brief did not fix, plus the places where the build deliberately departs from it. Each entry has context, the decision and its consequence.

## Owner overrides

These come from the project owner during the build and take precedence over the brief.

### O-1 Comments are rare

- **Context.** §16.2 asks for a doc comment on every exported identifier. The owner asked for the opposite: only important comments, rarely.
- **Decision.** Comments appear only where the code would otherwise mislead a reader. `revive`'s `exported` and `package-comments` rules are disabled in `.golangci.yml`.
- **Consequence.** `go doc` output is thin. The brief and this file carry the intent instead.

### O-2 End-to-end tests only

- **Context.** §12 and §17 ask for unit, integration, rapid model (L1) and chaos (L2) tests. The owner asked for a limited test suite, end-to-end only.
- **Decision.** Two suites, both end-to-end:
  - `test/e2e`: real PostgreSQL 18 (testcontainers), a real gRPC server on loopback TCP and the real `pkg/worker`. Every test drives the system through the public API; a few also read or tamper with rows to prove a constraint holds.
  - `test/chaos` and `cmd/chaos`: the L2 harness against real processes.
  
  There is no L1 rapid model, so `pgregory.net/rapid` is not a dependency and there is no `make test-model` target. There are no per-statement or per-migration unit tests. `goleak` runs once for the e2e package in `TestMain`.
- **Mapping to §17.**

  | §17 | Test |
  |---|---|
  | 1 | `TestClaim_Concurrent_NoDoubleClaim` |
  | 2 | `TestComplete_StaleFenceAfterReap_Rejected` |
  | 3 | `TestSettle_RetryAfterLostResponse_IsReplay/{Complete,Fail,Release}` |
  | 4 | `TestSettle_RetryAfterJobMovedOn_IsReplay` |
  | 5 | `TestSettle_DifferentOutcomeSameFence_Stale` |
  | 6 | `TestSettle_SlowWorkerBeforeReap_Commits` |
  | 7 | `TestReap_SettleRace_ExactlyOneWins` |
  | 8 | `TestHeartbeat_OverlappingBatches_NoDeadlockEscapes` |
  | 9 | `TestRelease_OverCap_ConsumesAttemptsAndDies` |
  | 10 | `TestRequeueDead_ResetsAndClaimsInMixedBatch` |
  | 11 | `TestFail_PermanentAndExhausted_GoDead` (one test, both cases) |
  | 12 | `TestSubmit_Idempotent/{SameRequest,DifferentRequest_Rejected}` |
  | 13 | `TestMaterialize_Policies` |
  | 14 | `TestMaterialize_ConcurrentInstances_NoDuplicateSlots` |
  | 15 | `TestTriggers_RejectTampering/*` (illegal transitions, fence tamper, attempt outcome immutable, bad requeue) |
  | 16 | `TestClaimPlan_FutureDatedBacklog_Bounded` |
  | 17 | Not built (L1 dropped by O-2) |
  | 18 | `TestChaos_SmokeAndRegressionSchedules`, `make chaos-smoke` |
  | 19 | `TestWorker_LeaseLoss_CancelsAndNeverSettles`, `TestWorker_Shutdown_ReleasesRunningJobs`, `TestWorker_HandlerOutcomes` |
- **Consequence.** Coverage of individual SQL statements is indirect, through the API. The worker tests use real time with sub-second leases and a few short sleeps, which §16.5 forbids for L0/L1; they are e2e tests, so the rule is read as not applying.

### O-3 Commit identity

- **Context.** The owner does not want the assistant named anywhere in git history.
- **Decision.** Commits are authored as `whynotramaa <whynotramaa@users.noreply.github.com>` with no attribution trailers.
- **Consequence.** None for the code.

## Brief corrections

### BC-1 SQL for invariants lives in the store

- **Context.** §16.3 says SQL lives only in `internal/store`, and `internal/store` is the only package that imports pgx. §12.4 says the query-based invariants live in `internal/invariants`. Both cannot hold.
- **Decision.** The invariant SQL is in `internal/store/invariants.go`. `internal/invariants` is the single entry point that the e2e suite, the chaos harness and `jobctl check` call; it adds I1, I9 and I10, which need data from outside the database.
- **Consequence.** One place to call, one place for SQL. The checks also cover I3, I4 and I6 by query, on top of the constraints.

### BC-2 Unique violations count as invariant breaks

- **Context.** §4.4 maps `23514`, `23502` and `23503` to `ErrInternalInvariant`. A `23505` can only come from `attempts_one_success`, `attempts_one_open` or the primary keys, because submission and materialization both use `ON CONFLICT`.
- **Decision.** `23505` is also mapped to `ErrInternalInvariant`: logged with SQL and parameters, counted, never retried.
- **Consequence.** Stricter than the brief, never weaker. Idempotent submit still does not depend on catching it.

### BC-3 Wider result columns for metrics

- **Context.** Fail and Release must increment `sched_dead_total{queue}` and `sched_retries_total{queue}`, but the brief's settlement statements return no queue.
- **Decision.** Every settlement CTE returns `id, fence, state, queue` from the jobs update, and the final `SELECT` returns `jobs_n, attempts_n, state, queue`. The claim statement also returns `:now` as `claimed_at` for the dispatch-delay histogram.
- **Consequence.** Matched rows, set columns and locks are unchanged (§0 rule 5).

### BC-4 EXPLAIN threshold

- **Context.** §12.1 asks for a bounded buffer count without a number. Measured on PostgreSQL 18 with 50,000 future rows and 100 due rows, claiming 10: the pick subtree (index seek, `LIMIT`, `LockRows`) touched 14 shared buffers; the whole statement touched 256, almost all of it index maintenance for the 10 updated rows and the 10 attempt inserts.
- **Decision.** Assert that the plan uses `jobs_claim`, that the pick subtree stays at or under 50 buffers, and that the whole statement stays at or under 1,000.
- **Consequence.** A plan that scans the future backlog (hundreds of pages) fails the pick bound even if the total bound is loosened later.

### BC-5 Settle log carries the reason

- **Context.** §12.3 lists the settle-log fields. I9 needs to tell `STALE_FENCE` from any other `FAILED_PRECONDITION`.
- **Decision.** Each line also records the `ErrorInfo.reason`.
- **Consequence.** I9 matches on the reason rather than the code.

## Decisions

### D-1 Toolchain and versions

Go 1.27.5 (`go 1.27.0` with `toolchain go1.27.5`). PostgreSQL 18 in compose, CI, testcontainers, chaos and bench. Every module is pinned in `go.mod`; CI tools are pinned by version in the workflow. Images are pulled from `mirror.gcr.io`, which mirrors Docker Hub without its anonymous rate limit.

### D-2 Dependencies beyond §16.1

- `google.golang.org/genproto/googleapis/rpc/errdetails`, for `ErrorInfo` in status details (already a dependency of grpc-go).
- `github.com/jackc/pgx/v5/stdlib`, part of pgx, to hand goose a `*sql.DB` over the same pool.
- `github.com/prometheus/client_model`, a dependency of client_golang, read directly by the bench binary to pull histogram sums.

The gRPC server metrics (`grpc_server_handled_total`, `grpc_server_handling_seconds`) are a 15-line interceptor rather than `go-grpc-middleware`, to avoid a dependency.

### D-3 Autovacuum on `jobs`

`autovacuum_vacuum_scale_factor = 0.02` and `autovacuum_analyze_scale_factor = 0.02`, the values the brief suggests, in migration `00002`. The queue churns every row several times, so the default 0.2 would let dead tuples pile up in the claim index.

### D-4 READ COMMITTED is enough

Every write is a conditional `UPDATE ... WHERE id = $1 AND fence = $2 AND state = 'running'` or a `SKIP LOCKED` pick. Under READ COMMITTED, an `UPDATE` that waits on a row lock re-evaluates its `WHERE` against the newest committed version (EvalPlanQual), so a reaper and a settlement racing on one row serialise on the row lock and the loser matches zero rows. The follow-up `SELECT outcome` in settlement runs in a new snapshot and sees the winner's commit. SERIALIZABLE would add retries without closing any gap.

### D-5 Transactions and round trips

`WithTx` is used only where a flow needs more than one statement or a rollback on a count mismatch: settlement, the reaper and the materializer. Single-statement operations (claim, heartbeat, submit, cancel, requeue, retention) run on a pooled connection without `BEGIN`, so they stay one round trip. Both paths retry `40P01` and `40001` up to 3 more times with jittered sleeps of 5 to 30 ms, and never retry anything else.

### D-6 Error classes

PostgreSQL codes `57014` (statement timeout), `57P0x`, `53300`, class `08`, connection errors, timeouts and context deadlines map to `ErrUnavailable` and so to `UNAVAILABLE/STORE_UNAVAILABLE`. A client-cancelled context maps to `CANCELLED`. Any other error is `INTERNAL` without a reason.

### D-7 Server deadlines

Every RPC gets a 10 s server deadline, and Claim gets its long-poll wait added on top. Graceful shutdown drains in-flight RPCs for up to 15 s before forcing. These are constants, not config, because the brief's config table does not list them.

### D-8 Config keys the brief does not list

- `database-url` (`JOBSCHED_DATABASE_URL`), obviously needed.
- `migrate` and `chaos-mode`, from §9.
- `chaos-seed`, `chaos-drop-request`, `chaos-drop-response`, `chaos-delay-rate`, `chaos-delay`, the interceptor rules from §12.3. They only take effect with `--chaos-mode`.
- `schedulerd migrate` runs migrations and exits, for `make migrate`.

Flags win over environment variables, which win over defaults. An invalid environment value fails validation like an invalid flag.

### D-9 Defaults the brief leaves open

- A new schedule without `next_fire_at` fires first at `:now`.
- An empty `missed_policy` means `fire_once`, the column default.
- An empty `idempotency_key` means no key.
- An empty payload is stored as `{}`. An empty result is stored as `NULL`.
- The gauge collector runs every 10 s.
- `Claim` rejects `max_jobs <= 0` and an empty `worker_id`. `Heartbeat` rejects a batch above `max_heartbeat_batch` rather than truncating it; the worker library sends at most 1,000 refs per RPC.
- `RequeueDead` accepts up to `max_heartbeat_batch` ids per call.

### D-10 `exec_log` start rows

In chaos mode, the claim path inserts one `start` row per claimed job in a second statement after the claim commits. It records that a body was handed out, which is as close to "started" as the server can see. It is instrumentation only and does not join the claim's single round trip.

### D-11 Worker details

- A job whose handler has returned and whose settlement has started is no longer subject to local-deadline cancellation, and its heartbeats continue until settlement resolves. Fencing makes a late settlement safe; abandoning a finished result would only cause a rerun.
- The claim long-poll is cancelled on shutdown. A claim that committed on the server just before that is lost to the worker and comes back through the reaper after one lease.
- Multiple schedulerd addresses (`--addr a,b`) are balanced round-robin through a static gRPC resolver.
- The client-side chaos interceptor lives in `internal/server` next to the server one, so the worker binary links the server package. The library itself does not.

### D-12 Chaos harness

- Lease 2 s, reaper and materializer every 200 ms, backoff 100 ms to 1 s, so a 15 to 20 s fault window produces many expiries and retries.
- Interceptor rules are events in the schedule with a rate and no time, so the shrinker can drop them like any other fault.
- A killed schedulerd restarts with fresh counters, so I10 also scans every schedulerd log for `invariant violation` lines.
- Each worker's settle log is appended across restarts, and a torn final line from a `kill -9` is skipped.
- Every timed fault kind appears at least once in a smoke seed.

### D-13 Bench harness

Most experiments run schedulerd and workers in-process in the bench binary, against PostgreSQL in Docker, talking gRPC over loopback TCP. E4 starts a real worker subprocess so it can be `kill -9`ed. The E3 and E10 switches exist only under the `bench` build tag. E8 is the hub ticker change in D-14.

### D-14 Hub ticker cost, measured

E9 shows that the 250 ms ticker wakes every idle waiter, and each one re-runs its claim: about 4 statements/s per idle worker, so about 1,000/s at 256 idle workers. Wake-up latency stays near 1 ms, because local submits notify the hub directly. §6.12 allows `LISTEN/NOTIFY` only if wake-up latency is a problem, and it is not, so it stays out. E8 fixed it: the tick now runs one `ReadyQueues` query for the queues that have waiters and notifies only queues with claimable work, falling back to waking everyone if the query errors. At 256 idle workers statements/s went from 1055.8 to 10.3 with wake-up latency unchanged (see E8 in `docs/benchmarks.md`).
