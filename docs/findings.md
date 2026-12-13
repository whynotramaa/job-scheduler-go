# Findings

One entry per bug found while building and testing. The brief asks for bugs found by the chaos harness; none has been found by it so far. The entry below was found by a manual smoke run of the real binaries before the harness existed, and is kept because it is exactly the class of bug the harness looks for.

## F-1 Worker heartbeats started one default-lease interval too late

- **Found by.** Manual smoke run: `schedulerd --lease 3s`, one `cmd/worker`, a `sleep` job of 20 s. Not by the harness, so there is no seed or reproduction rate.
- **Symptom.** The worker logged `lease lost: local deadline passed` 3 s after claiming, then the reaper expired the job, and it was rerun on every attempt.
- **Root cause.** The heartbeat loop slept `lease/3` before its first beat, using the worker's initial lease of 30 s, because the real lease is only learned from the first `Claim` response. With a 3 s server lease, the first heartbeat went out at 10 s, long after the 3 s local deadline.
- **Fix.** The claim loop signals the heartbeat loop whenever the lease it receives differs from the one it holds, and the heartbeat loop restarts its timer at the new `lease/3` (`pkg/worker/worker.go`).
- **Regression test.** `TestWorker_LeaseLoss_CancelsAndNeverSettles` runs with a 3 s lease and would cancel the job before the server expired it if heartbeats started late. Every chaos run uses a 2 s lease with 300 to 1,200 ms jobs that span heartbeats.

## F-2 First lease expiry on a queue was invisible on the dashboard

- **Found by.** Verifying the compose stack: `kill -9` on a worker under load. The database showed 9 expired attempts while the "Lease expiries" panel stayed at zero.
- **Symptom.** `sum(increase(sched_lease_expired_total[10m]))` returned 0 after the kill.
- **Root cause.** Per-queue counters were created on their first increment, so the `queue="bench"` series first appeared already at 9. `rate()` and `increase()` need two samples of the same series, so the jump was never counted. The same applied to retries, dead, settle rejects and replays.
- **Fix.** Label values known up front (`rpc`, `policy`) are created at zero on start-up, and the gauge loop creates every per-queue counter at zero for each queue it sees (`internal/metrics/metrics.go`, `internal/scheduler/loops.go`).
- **Verification.** Repeating the kill on the rebuilt stack, `increase(sched_lease_expired_total[3m])` reported about 6, every job ended `succeeded`, and `jobctl check --terminal` reported all invariants hold. There is no automated test, since the e2e suite does not scrape Prometheus.

## F-3 The chaos smoke command hid why a run failed

- **Found by.** Running `go test ./test/chaos/` with `JOBSCHED_CHAOS=1` after the Docker daemon had died. The test failed in 5 s with only `smoke failed for seeds [1 2 3]` and an empty output directory.
- **Symptom.** A harness error (here, `docker run` could not reach the daemon) was indistinguishable from an invariant violation, and gave no reason.
- **Root cause.** In `cmd/chaos/main.go`, the smoke loop recorded the seed as failed but discarded the error returned by `runOne`.
- **Fix.** The loop now prints the error before recording the seed.
- **Regression test.** None automated. The failure mode needs a missing Docker daemon.

## Verification runs

Chaos smoke, `JOBSCHED_CHAOS=1 JOBSCHED_CHAOS_SEEDS="1 2 3" go test -count=1 -v ./test/chaos/`, 85.6 s, all invariants held:

| Run | Faults | Jobs terminal | Stale rejects | Replays | Violations |
|---|---|---|---|---|---|
| smoke seed 1 | 12 | 170 / 170 | 4 | 9 | 0 |
| smoke seed 2 | 8 | 172 / 172 | 5 | 14 | 0 |
| smoke seed 3 | 9 | 170 / 170 | 13 | 5 | 0 |
| regression seed 2 | 8 | 172 / 172 | 4 | 22 | 0 |

Job totals exceed the configured 150 because the harness also runs a one-second `chaos-tick` schedule.

## Shrinker check against injected bugs

Three bugs were injected into a local, uncommitted build and run through the chaos harness. None of them was a real defect in the repository.

| Injected bug | Result |
|---|---|
| `Complete` ignores the fence | Not caught by chaos (0 violations across smoke seeds 1 to 5 and 12 random sweep seeds) and not caught by the e2e suite. The existing stale-fence test finished the replacement first, so the job was already `succeeded`. Added `TestSettle_StaleFenceWhileReplacementRunning_Rejected` (Complete, Fail, Release while the replacement is `running`); it fails on the broken build and passes on the real one. |
| Reaper kills a job on its first expiry | Not caught: no invariant requires `dead` only after attempts are exhausted. |
| Reaper requeues expired jobs one day ahead | Caught by I1 (22 jobs stuck in `ready` on smoke seed 2). |

Shrinking the third: 8 events, 150 jobs, 885 ms per job reduced to 1 event (`pause_pg` for about 3 s), 37 jobs, 27 ms per job, reproducing 3 of 3. Run with `--settle 8s --replays 3`; with the defaults a failing replay waits the full 60 s settle window and 20 replays take about 26 minutes.

## F-4: load generator counted one failure per run

`jobsched-bench load` reported exactly one failed submit at the end of every run (`DeadlineExceeded`), including runs with no faults. The request in flight when the run's deadline arrived could return before the parent context reported done, so it was counted. Found while running the quickstart against a fresh clone. The scheduler was not involved; fixed in `cmd/bench/load.go` by also treating a failure after the deadline as the end of the run.
