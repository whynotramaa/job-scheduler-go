# jobsched

A fault-tolerant distributed job scheduler in Go. PostgreSQL is the queue and the only source of truth, workers pull jobs over gRPC, and every correctness claim is checked by end-to-end tests and a seeded chaos harness that kills, freezes and partitions real processes.

The full specification is [`docs/design.md`](docs/design.md). Choices it left open, and the places where the build departs from it, are in [`docs/decisions.md`](docs/decisions.md).

## How it works

```
                       +-------------------------+
  jobctl / clients --> |    schedulerd  (x N)    |   stateless: gRPC API, reaper,
  SchedulerService     |                         |   materializer, retention,
                       |                         |   gauges, long-poll wakeup hub
                       +------------+------------+
                                    | pgx pool
                                    v
                       +-------------------------+
                       |       PostgreSQL        |   jobs, attempts, schedules
                       +-------------------------+
                                    ^
                 WorkerService: Claim / Heartbeat / Complete / Fail / Release
                                    |
          +-------------------------+-------------------------+
          |                         |                         |
     worker #1                 worker #2         ...     worker #K
     (S slots)
```

Every claim bumps a per-job `fence` and opens one immutable row in `attempts`. A worker settles with `(job_id, fence)`, and the settlement only applies if that attempt is still the job's open one:

```
Worker A                PostgreSQL                          Worker B
  Claim ------------->  job 42 fence=1, attempt (42,1) open
  (frozen)              lease expires
                        reaper: attempt (42,1) = expired
                                                      <---- Claim
                        job 42 fence=2, attempt (42,2) open
                                                      <---- Complete(42,2)  OK
  (resumes)
  Complete(42,1) ---->  attempt (42,1) is expired, not succeeded
  <------------------   FAILED_PRECONDITION / STALE_FENCE
```

A retried settlement whose first try was applied finds its own outcome recorded on its own attempt row and is answered `OK, replayed=true`, even if the job has since moved on to later attempts.

## Guarantees

| | Guarantee |
|---|---|
| G1 | At-least-once execution. Every accepted job succeeds, or ends `dead` after `max_attempts` or on a permanent error. |
| G2 | Fenced settlement. Only the current attempt can settle a job; each attempt settles once; no recorded outcome is ever overwritten. |
| G3 | At most one successful attempt per job. |
| G4 | Idempotent settlement. A retry of an applied settlement returns OK with `replayed = true`. A different outcome for the same attempt, or an attempt someone else settled, returns `STALE_FENCE`. |
| G5 | A schedule fires at most once per slot, however many schedulerd instances run. |
| G6 | Idempotent submission per `(queue, idempotency_key)`. The same key with a different request is rejected. |
| G7 | Only legal state transitions, enforced by a trigger and CHECK constraints. |

**Not promised**

- **Exactly-once side effects.** A frozen worker and its replacement can both run the job body. Use `job.ID` as the idempotency key toward external systems, and pass `job.Fence` to anything that can reject stale writers.
- **Ordering.** Best-effort `run_at` order within a queue. Priority comes from the order of queues a worker claims from.
- **Hard real-time dispatch.** Dispatch delay is measured, not guaranteed.
- **Idempotency forever.** An idempotency key is honoured while its job row exists. Succeeded and cancelled jobs are deleted after `retention_age` (default 7 days), and that retention period is the idempotency window. `dead` jobs are never deleted automatically.

## Quickstart

```sh
make up                       # postgres, 2 x schedulerd, 2 x worker, prometheus, grafana
open http://localhost:3000    # Grafana, dashboard "jobsched" (anonymous viewer)

go run ./cmd/jobctl submit --kind sleep --payload '{"ms":500}'
go run ./cmd/jobctl get 1
go run ./cmd/jobctl schedule upsert --name tick --kind noop --interval-seconds 5

go run -tags bench ./cmd/bench load --addr 127.0.0.1:7070 --rate 100 --duration 2m
docker compose -f deploy/docker-compose.yml kill -s SIGKILL worker-1   # watch the lease-expiry panel
docker compose -f deploy/docker-compose.yml start worker-1
go run ./cmd/jobctl check --database-url 'postgres://postgres:postgres@127.0.0.1:5432/jobsched?sslmode=disable' --terminal
make down
```

Ports: gRPC on `7070` (and `7071` for the second instance), schedulerd metrics on `9090` and `9092`, Prometheus on `9095`, Grafana on `3000`.

## Writing a worker

```go
w, err := worker.New(worker.Config{
    Conn:     conn,                 // a grpc.ClientConn to schedulerd
    WorkerID: "billing-1",
    Queues:   []string{"urgent", "default"},
    Slots:    16,
    Handlers: map[string]worker.Handler{
        "charge": func(ctx context.Context, job worker.Job) ([]byte, error) {
            if err := charge(ctx, job.ID, job.Payload); err != nil {
                if errors.Is(err, errCardDeclined) {
                    return nil, worker.Permanent(err) // straight to dead, no retries
                }
                return nil, err                       // retried with backoff
            }
            return []byte(`{"ok":true}`), nil
        },
    },
})
err = w.Run(ctx) // returns after SIGTERM-style cancellation and a graceful drain
```

The library claims only as many jobs as it has free slots, heartbeats all running jobs in one batched RPC every `lease/3`, cancels a job's context the moment its lease is lost and never settles it afterwards, and releases unfinished jobs on shutdown so their attempt is refunded.

## Testing

```sh
make lint            # golangci-lint, go vet (normal and bench builds)
make test            # end-to-end suite against PostgreSQL 18 in Docker, -race
make chaos-smoke     # seeded fault schedules against real processes, I1..I10
make chaos-sweep     # random seeds; failing seeds are replayed, shrunk and reported
```

The e2e suite drives the system through gRPC: double claims under 100 concurrent claimers, the frozen-worker and lost-response scenarios, reaper-versus-settlement races, overlapping heartbeat batches, release caps, schedule policies, trigger tampering, the claim plan under a 50,000-row future backlog, and the worker library's lease-loss, shutdown, panic and unknown-kind paths.

The chaos harness kills and freezes workers, kills schedulerd, restarts and pauses PostgreSQL, and drops or delays RPCs, all from a seed. Afterwards it checks that every job is terminal and that the ten invariants in §12.4 of the design hold, including that no worker was ever told `STALE_FENCE` for an outcome that was in fact recorded.

## Measured results

See [`docs/benchmarks.md`](docs/benchmarks.md) for every experiment, the method and the full environment. A summary of the headline numbers, measured on a 4-core cloud VM (Xeon 2.3 GHz) with PostgreSQL 18.7 in Docker. These are small-machine numbers, not a ceiling:

| Experiment | Result |
|---|---|
| E1 throughput, 1 schedulerd, noop jobs | 1,796 jobs/s with 1 worker, 2,790 jobs/s with 16 workers (8 slots each) |
| E1 dispatch delay at half load | p50 0.9 to 2.3 ms, p99 4.1 to 7.8 ms |
| E2 claim batching | batch 10 gives 1.7x the throughput of batch 1 (3,003 vs 1,750 jobs/s) |
| E3 heartbeat batching | 4 heartbeat RPCs/s instead of 373 for 400 running jobs; DB CPU 2.0% vs 22.6% |
| E4 recovery after `kill -9` | about the lease length (4.1 s at 5 s, 29.6 s at 30 s); no false expiries at any lease |
| E7 overload at 2x capacity | completions fall to 64% of nominal, dispatch p99 13.5 s, no backpressure |
| E9 idle long-poll | 10.3 DB statements/s at 256 idle workers (was 1,055.8 before E8), wake-up p50 1.6 ms |
| E8 hub ticker change | about 100x fewer idle statements, wake-up latency unchanged |
| E10 cost of the `attempts` row | about 13% of raw claim throughput |

Adding schedulerd instances lowered throughput on this 4-core machine (E5). The one-hour soak (E6) at 300 jobs/s kept dispatch p99 between 2.2 and 4.2 ms, with the `jobs` table flat at about 23 MB (indexes 8.5 MB) once retention reached steady state.

## Known limitations

- **Single PostgreSQL node.** Losing the database means no progress until it returns. Leases expire while it is away, so jobs that were running are rerun.
- **Throughput ceiling is PostgreSQL.** Each settlement is its own committed transaction. See E1 and E5.
- **Idle long-poll cost.** Idle workers no longer cost claim statements: the hub ticker runs one readiness query per tick (E8). A waiting worker does not hold a connection.
- **No cancellation of running jobs**, no cron expressions, no per-queue concurrency limits, no authentication or TLS.

## Findings

Bugs found while building and testing are in [`docs/findings.md`](docs/findings.md).

## License

Apache-2.0. See [`LICENSE`](LICENSE).
