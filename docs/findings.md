# Findings

One entry per bug found while building and testing. The brief asks for bugs found by the chaos harness; none has been found by it so far. The entry below was found by a manual smoke run of the real binaries before the harness existed, and is kept because it is exactly the class of bug the harness looks for.

## F-1 Worker heartbeats started one default-lease interval too late

- **Found by.** Manual smoke run: `schedulerd --lease 3s`, one `cmd/worker`, a `sleep` job of 20 s. Not by the harness, so there is no seed or reproduction rate.
- **Symptom.** The worker logged `lease lost: local deadline passed` 3 s after claiming, then the reaper expired the job, and it was rerun on every attempt.
- **Root cause.** The heartbeat loop slept `lease/3` before its first beat, using the worker's initial lease of 30 s, because the real lease is only learned from the first `Claim` response. With a 3 s server lease, the first heartbeat went out at 10 s, long after the 3 s local deadline.
- **Fix.** The claim loop signals the heartbeat loop whenever the lease it receives differs from the one it holds, and the heartbeat loop restarts its timer at the new `lease/3` (`pkg/worker/worker.go`).
- **Regression test.** `TestWorker_LeaseLoss_CancelsAndNeverSettles` runs with a 3 s lease and would cancel the job before the server expired it if heartbeats started late. Every chaos run uses a 2 s lease with 300 to 1,200 ms jobs that span heartbeats.
