# Benchmarks

Every number here was produced by `make bench` (`go run -tags bench ./cmd/bench run`), 3 repetitions per point, reported as median (min to max). The raw report is reproduced below unchanged apart from ordering. These are numbers from a small 4-core VM with PostgreSQL in Docker on an overlay filesystem. Read them as relative, not as a ceiling.

## What the numbers say

- **Steady state held for an hour at 300 jobs/s** (E6). Dispatch p99 stayed between 2.2 and 4.2 ms, the `jobs` table levelled off at about 23 MB and its indexes at 8.5 MB, dead tuples stayed near 26,000 with autovacuum running about once a minute (60 runs), and the ready queue was empty or one job at every sample. One run, one machine.
- **PostgreSQL is the bottleneck, as expected.** Throughput tops out near 2,800 jobs/s with one schedulerd (E1). Adding schedulerd instances lowers it (E5: 2,764, then 2,370, then 2,165 jobs/s), because on 4 cores the extra pools only add connections contending for the same CPU and row locks. On this machine more schedulerd instances buy availability, not throughput.
- **Claim batching pays off up to about 10 to 50.** Batch 10 gives 1.7x the throughput of batch 1 at lower DB CPU (E2). Batch 200 is worse and much noisier, because one claimer holds many rows while others find little to take.
- **Heartbeat batching cuts RPCs about 90x and DB CPU about 11x** (E3). It does not cut row writes: every running job's lease is still updated once per round, so DB writes/s are similar in both modes. The per-job mode wrote slightly less because it fell behind its own schedule (373 of a target 400 RPCs/s).
- **Recovery after `kill -9` is the lease, minus the time already elapsed** (E4). It was killed 1 s after its jobs were running, so recovery comes in at about the lease minus 1 s. There were no false expiries at any lease length under a 200 ms job load, so the 30 s default could be lowered for faster recovery without false expiries on this workload.
- **Overload degrades throughput.** At twice nominal capacity, completions drop to 1,023/s, 64% of nominal 1,600/s, and dispatch p99 climbs to 13.5 s as the ready queue grows by about 2,180 jobs/s (E7). Submission has no backpressure: the queue absorbs the excess, and claims slow as the backlog grows. Submission-side rate limiting is out of scope for the brief.
- **Idle long-polling cost about 4 statements/s per idle worker** (E9), from the 250 ms hub tick re-running each waiter's claim. E8 replaced that with one readiness query per tick: 1055.8 to 10.3 statements/s at 256 idle workers, wake-up latency unchanged near 1.5 ms. See D-14 in `decisions.md`.
- **The `attempts` row costs about 13% of raw claim throughput** (E10: 39,733 against 45,527 claims/s). The WAL-per-claim difference is too noisy to read: the disabled build's range (687 to 963 B) contains the normal build's 914 B.

## Reproducing

```sh
make bench                                            # all experiments, 3 reps, report in bench-out/report.md
go run -tags bench ./cmd/bench run --exp E1,E4 --reps 1 --out /tmp/b
```

The bench binary starts its own PostgreSQL 18 container and runs schedulerd and workers in-process, except E4, which runs a worker subprocess so it can be killed with `SIGKILL`.

## Environment

| | |
|---|---|
| Date | 2026-12-12 |
| CPU | Intel(R) Xeon(R) Processor @ 2.30GHz, 4 logical cores |
| RAM | 15.7 GiB |
| Disk | /dev/vda 252G (PostgreSQL data on the container overlay filesystem) |
| OS | Ubuntu 24.04.5 LTS, kernel 6.18.44-fc-v1607 |
| Go | go1.27.5 |
| PostgreSQL | 18.7 in Docker |
| Non-default PG settings | application_name=psql, autovacuum_worker_slots=16, DateStyle=ISO, MDY, default_text_search_config=pg_catalog.english, dynamic_shared_memory_type=posix, listen_addresses=*, log_timezone=UTC, max_connections=400, max_wal_size=1024, min_wal_size=80, shared_buffers=131072, shared_preload_libraries=pg_stat_statements, synchronous_commit=on, TimeZone=UTC |
| Processes | PostgreSQL in one container; schedulerd and workers in-process in the bench binary, talking gRPC over loopback TCP |

## E1 Throughput scaling

One schedulerd, workers with 8 slots each, noop handler. Throughput is the drain rate of a 10000-job backlog. Dispatch delay is measured afterwards under an open-loop submit at half the measured throughput for 10 s. Median (min to max) of 3 runs.

| Workers | Jobs/s | Dispatch p50 | Dispatch p99 |
|---|---|---|---|
| 1 | 1796 (1746 to 1960) | 0.9 ms (0.6 to 1.0) | 4.1 ms (3.6 to 29.2) |
| 4 | 2425 (2242 to 2471) | 1.1 ms (0.9 to 1.1) | 4.6 ms (3.6 to 5.1) |
| 16 | 2790 (2513 to 3281) | 2.3 ms (2.0 to 2.9) | 7.8 ms (5.9 to 72.3) |
| 64 | 2530 (2317 to 2741) | 2.3 ms (2.2 to 2.3) | 7.4 ms (6.4 to 7.5) |

## E2 Claim batching

8 raw claim loops, each claiming `max_jobs = batch` and completing every job one RPC at a time. Jobs/s is the drain rate of a 10000-job backlog. DB CPU is the mean of `docker stats` samples for the PostgreSQL container during the drain (100% = one core). p99 dispatch delay is under a 500/s open-loop submit with the same loops polling every 5 ms when empty. Median (min to max) of 3 runs.

| Batch | Jobs/s | DB CPU | Dispatch p99 |
|---|---|---|---|
| 1 | 1750 (1596 to 1957) | 137% (132 to 153) | 8.3 ms (4.4 to 15.1) |
| 10 | 3003 (2883 to 3039) | 116% (114 to 119) | 2.9 ms (2.5 to 3.0) |
| 50 | 2984 (2837 to 3537) | 120% (111 to 151) | 2.8 ms (2.6 to 3.4) |
| 200 | 2415 (799 to 2567) | 98% (47 to 120) | 6.4 ms (3.1 to 14.6) |

## E3 Heartbeat batching

400 running jobs spread over 4 workers, lease 3 s, so one heartbeat round per second. Measured over a 15 s window. DB writes/s is the delta of `tup_inserted + tup_updated + tup_deleted` in `pg_stat_database`. Median (min to max) of 3 runs.

| Mode | Heartbeat RPCs/s | DB writes/s | DB CPU |
|---|---|---|---|
| per-job | 373 (354 to 373) | 370 (370 to 373) | 22.6% (17.9 to 23.0) |
| per-worker batch | 4 (4 to 4) | 433 (393 to 453) | 2.0% (1.8 to 3.0) |

## E4 Lease length

Recovery: 20 long jobs run on a worker subprocess that gets `kill -9`; recovery is the time from the kill until the last of them is claimed again by a surviving worker (reaper interval 1 s). False expiries: lease expiries during a 20 s run of 2,000 jobs of 200 ms on 16 workers with 8 slots, with no faults injected. Median (min to max) of 3 runs.

| Lease | Recovery after kill -9 | False expiries under load |
|---|---|---|
| 5s | 4.1 s (4.0 to 4.2) | 0 (0 to 0) |
| 15s | 14.1 s (14.0 to 14.1) | 0 (0 to 0) |
| 30s | 29.6 s (29.6 to 29.6) | 0 (0 to 0) |
| 1m0s | 59.3 s (59.2 to 60.0) | 0 (0 to 0) |

## E5 Scheduler fan-out

16 workers with 8 slots each, round-robin across the schedulerd instances, each instance with its own 20-connection pool. Drain of a 10000-job noop backlog. Claim latency is the mean of `sched_claim_duration_seconds` across instances, as a proxy for row-lock contention. Median (min to max) of 3 runs.

| schedulerd instances | Jobs/s | Mean claim statement |
|---|---|---|
| 1 | 2764 (2724 to 2919) | 16.99 ms (15.92 to 17.44) |
| 2 | 2370 (2367 to 2732) | 19.21 ms (16.82 to 19.39) |
| 4 | 2165 (1951 to 2398) | 18.34 ms (16.83 to 21.98) |

## E7 Overload

4 workers with 8 slots and a 20 ms sleep handler, so a nominal capacity of 1,600 jobs/s. Submits arrive open-loop at twice that for 20 s. Growth and completions are measured between t=2 s and t=17 s. Median (min to max) of 3 runs.

| Nominal capacity | Submit rate | Completions/s during overload | Ready-queue growth/s | Dispatch p99 of claimed jobs |
|---|---|---|---|---|
| 1600/s (1600 to 1600) | 3200/s | 1023 (1006 to 1035) | 2180 (2166 to 2195) | 13.50 s (13.50 to 13.56) |

## E9 Idle long-poll

One schedulerd, hub tick 250 ms, idle workers with 1 slot each long-polling with `wait = 30s`. DB statements/s is the delta of `pg_stat_statements.calls` over 10 s with an empty queue (it includes the background loops). Pool acquire is the mean of `db_pool_acquire_seconds` over the same 10 s window. Wake-up latency is the median dispatch delay of 20 jobs submitted 200 ms apart. Median (min to max) of 3 runs. These are the numbers for the current code, after the E8 change.

| Idle workers | DB statements/s | Pool acquire (mean) | Wake-up latency p50 |
|---|---|---|---|
| 0 | 6.2 (6.2 to 6.5) | 36 µs (9 to 40) | n/a |
| 16 | 10.3 (10.3 to 10.3) | 8 µs (8 to 12) | 1.3 ms (1.2 to 1.4) |
| 64 | 10.3 (10.3 to 10.3) | 7 µs (7 to 10) | 1.6 ms (1.4 to 1.7) |
| 256 | 10.3 (10.3 to 10.6) | 8 µs (7 to 15) | 1.6 ms (1.6 to 1.9) |

## E10 Attempts table cost

8 goroutines call the store's claim directly (batch 50) until a 20,000-job backlog is empty. No settlement, because the disabled build cannot settle. WAL bytes per job is the `pg_current_wal_lsn` delta divided by jobs claimed, after a CHECKPOINT. Median (min to max) of 3 runs.

| Build | Claims/s | WAL bytes per claim |
|---|---|---|
| attempts row per claim (normal build) | 39733 (35856 to 40211) | 914 B (912 to 916) |
| claim-time insert disabled (bench-only, breaks invariants) | 45527 (44870 to 48287) | 855 B (687 to 963) |

## E6 Soak

One schedulerd, 4 workers with 8 slots and a noop handler. Open-loop submits at 300/s for 1h0m0s. Retention age 5m0s, retention loop every 30 s, so the table reaches a steady size. One run, sampled 12 times; dispatch columns cover jobs first claimed since the previous sample.

| Elapsed | Ready | Live tuples | Dead tuples | Autovacuum runs | jobs table MB | jobs indexes MB | attempts MB | Dispatch p50 ms | Dispatch p99 ms |
|---|---|---|---|---|---|---|---|---|---|
| 5m0s | 1 | 89926 | 18105 | 5 | 16.8 | 5.8 | 15.0 | 0.8 | 3.2 |
| 10m0s | 0 | 95384 | 27888 | 10 | 23.1 | 7.6 | 19.3 | 0.9 | 3.6 |
| 15m0s | 1 | 92703 | 27565 | 15 | 23.1 | 8.3 | 19.6 | 0.9 | 3.4 |
| 20m0s | 1 | 91875 | 26653 | 20 | 23.0 | 8.4 | 19.3 | 0.9 | 3.8 |
| 25m0s | 0 | 90605 | 26159 | 25 | 22.5 | 8.4 | 19.3 | 1.0 | 3.8 |
| 30m0s | 1 | 91013 | 26020 | 30 | 23.0 | 8.4 | 20.5 | 1.0 | 3.5 |
| 35m0s | 0 | 97852 | 27224 | 35 | 23.2 | 8.5 | 20.6 | 1.1 | 4.2 |
| 40m0s | 0 | 97329 | 26744 | 40 | 23.4 | 8.5 | 20.6 | 0.9 | 3.5 |
| 45m0s | 0 | 97285 | 26395 | 45 | 23.4 | 8.5 | 20.6 | 0.8 | 3.5 |
| 50m0s | 0 | 95940 | 25804 | 50 | 23.4 | 8.5 | 20.6 | 0.8 | 3.3 |
| 55m0s | 0 | 94644 | 26770 | 55 | 23.2 | 8.5 | 20.5 | 0.8 | 2.4 |
| 1h0m0s | 0 | 93434 | 25628 | 60 | 22.9 | 8.5 | 20.3 | 0.8 | 2.2 |

## E8 Optimisation

The hotspot is the hub ticker (E9, D-14). Every 250 ms tick woke every waiting Claim, and each waiter ran its own claim query, so an empty queue cost about 4 statements/s per idle worker. The change: each tick runs one `ReadyQueues` query over the queues that have waiters (an `EXISTS` per queue) and wakes only queues with claimable work. If that query fails, the tick wakes everyone, so a wake-up is never lost.

Same bench code, same machine, same E9 procedure, baseline binary built from the previous commit. Median of 3 runs.

| Idle workers | Statements/s before | Statements/s after | Pool acquire before | Pool acquire after | Wake-up p50 before | Wake-up p50 after |
|---|---|---|---|---|---|---|
| 0 | 6.2 | 6.2 | 32 µs | 36 µs | n/a | n/a |
| 16 | 71.8 | 10.3 | 5 µs | 8 µs | 1.2 ms | 1.3 ms |
| 64 | 268.6 | 10.3 | 1385 µs | 7 µs | 1.5 ms | 1.6 ms |
| 256 | 1055.8 | 10.3 | 5079 µs | 8 µs | 1.4 ms | 1.6 ms |

At 256 idle workers the idle cost drops by about 100x, and pool acquire under idle polling goes from about 5 ms to a few microseconds. Wake-up latency is unchanged within run-to-run spread (the before and after ranges overlap).

A measurement mistake worth recording: the first version of E9 reported pool acquire as the mean since cluster start. That included the startup burst, where 256 workers polled at once on a 20-connection pool, so the after run looked worse (39.6 ms) only because there were far fewer cheap acquires to dilute the burst. E9 now measures acquire over the 10 s window only.

