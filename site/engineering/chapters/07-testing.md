@part XIII | Proving it | A scheduler that is correct only when nothing goes wrong is not a scheduler. This part explains the ten invariants we hold the system to, the one end-to-end suite that checks them against a real PostgreSQL, and the chaos harness that kills processes and drops messages on purpose. It ends with the bugs this process found, because a test strategy is only as good as what it catches. | where13

## 49. One suite, on purpose

jobsched has no unit tests. That is a decision, not an omission, and it should be defended rather than hidden. Almost every interesting property of this system lives in the interaction between processes and a database: two claimers racing for a row, a reaper and a settle arriving in the same millisecond, a worker whose lease expires while its handler is still running. A unit test of a function that builds a SQL string tells you nothing about any of those. So the project keeps exactly two kinds of test: an **end-to-end suite** that runs the real server code against a real PostgreSQL, and a **chaos harness** that runs real processes and breaks them.

The cost of that choice is real. When a test fails, it fails at the level of "this scenario went wrong", and you have to find the function yourself. You also get no fast feedback loop for a one-line change in a pure function. We accept both costs because the alternative, a pyramid of small tests that all pass while the races go unchecked, gives confidence in the wrong place.

:::note What "end to end" means here
The e2e suite does not start separate binaries. It builds the gRPC server, the store and the background loops in the test process and talks to them over a real gRPC connection, against a real PostgreSQL started by `testcontainers` (or one you point it at with `JOBSCHED_TEST_DATABASE_URL`). That keeps it fast enough to run on every change, while still exercising every SQL statement, trigger and constraint. Killing real processes is the chaos harness's job.
:::

## 50. The ten invariants

An **invariant** is a statement that must be true at every moment, no matter what faults occurred. Naming them is the most useful testing work in the project, because every test and every fault run is judged against the same list.

| ID | Statement | Enforced or checked by |
|---|---|---|
| I1 | After faults stop and the settle period ends, every submitted job is terminal | a query over `jobs` |
| I2 | At most one `succeeded` attempt per job, and if the job is `succeeded` that attempt's fence equals `jobs.fence` | unique index and a query |
| I3 | At most one job per `(schedule_id, fire_at)` | unique index |
| I4 | `attempt` stays within bounds and only legal state transitions happen | CHECK and trigger |
| I5 | `fence` changes only on claim, and by exactly +1 | trigger |
| I6 | A job is `running` exactly when its lease columns are set | CHECK |
| I7 | A job is `running` exactly when it has one open attempt whose fence equals `jobs.fence` | a query |
| I8 | A job's attempt fences are exactly `1..jobs.fence` | a query |
| I9 | No worker ever received `STALE_FENCE` for a `(job, fence)` whose recorded outcome equals the outcome that worker sent | the workers' settle logs and the `attempts` table |
| I10 | `sched_invariant_violations_total` is 0 on every instance | scraping `/metrics` |

@fig invmap | Which mechanism guards each invariant. Orange dots are enforced as the write happens, so the database refuses a bad statement. Blue dots are checked afterwards by a query.

Read the table as three layers. The strongest layer is the database itself: I3, I4, I5 and I6 cannot be violated by any client, including a buggy scheduler, because the statement is rejected. The middle layer is queries that look for states that should be impossible, which catch the cases a constraint cannot express (I7 and I8 span two tables). The last layer, I9 and I10, checks things the database cannot know: what a worker was *told*, and whether the server's own self-check ever fired.

I9 deserves a second look because it is the one that catches the nastiest class of bug. If a worker completes a job, the response is lost, and the worker retries, the server must answer "this is a replay of something I already recorded", not "stale fence". A wrong `STALE_FENCE` would make the worker believe it lost the job and throw away successful work. So every worker writes a settle log of what it sent and what it was told, and the harness cross-checks each `STALE_FENCE` against the immutable `attempts` row.

The query-based invariants live in one package, `internal/invariants`, and are reused by the e2e suite, by the chaos harness and by an operator command, `jobctl check`. One definition means a test and production cannot disagree about what "correct" means.

## 51. The end-to-end suite

Every test starts from the same place: a template database with the schema already migrated, cloned for each test so that tests cannot see each other's rows. The suite finishes by running `goleak`, which fails the run if any goroutine started by the code under test is still alive, so a loop that does not shut down shows up as a test failure instead of a slow leak in production. Some tests use a **virtual clock** that the test advances by hand, so "a minute passes" costs no wall-clock time.

There are 19 tests. These seven show the style, and each ends by calling `checkInvariants`, so a scenario that passes its own assertion but leaves the database inconsistent still fails.

| Test | Setup | What it proves |
|---|---|---|
| `TestClaim_Concurrent_NoDoubleClaim` | 10,000 jobs, 100 workers each claiming batches of 10 | Every job is claimed exactly once, none twice, none lost |
| `TestHeartbeat_OverlappingBatches_NoDeadlockEscapes` | 300 running jobs, 16 goroutines each sending 20 heartbeats of 200 jobs in shuffled order | Batches that touch the same rows in different orders do not deadlock and never report a live job as lost |
| `TestReap_SettleRace_ExactlyOneWins` | 200 jobs with a 50 ms lease, all completed at the same instant the reaper runs | For each job either the complete succeeded, or it got `STALE_FENCE` and the job is back in `ready` with an `expired` attempt. Never both, never neither |
| `TestTriggers_RejectTampering` | Seven hand-written `UPDATE` statements that break the rules (succeeded back to ready, bumping the fence, changing `kind`, rewriting an outcome) | The database refuses every one, so the guarantees do not depend on the Go code being right |
| `TestClaimPlan_FutureDatedBacklog_Bounded` | 50,000 jobs scheduled for tomorrow plus 100 due now, then `EXPLAIN (ANALYZE, BUFFERS)` of the claim | The claim uses the `jobs_claim` index and touches a bounded number of buffers regardless of the future backlog |
| `TestWorker_LeaseLoss_CancelsAndNeverSettles` | Virtual clock, 3 s lease, then advance one minute | The handler's context is cancelled with a "lease lost" cause, the worker sends no settle at all, and the attempt ends `expired` |
| `TestWorker_Shutdown_ReleasesRunningJobs` | A blocking handler, then stop the worker | The job returns to `ready` with its attempt counter refunded, recorded as `released` |

The query-plan test is unusual and worth copying. Performance properties rot silently, and a test that asserts on a plan (here: uses `jobs_claim`, and a buffer count below fixed bounds) turns "someone dropped an index" into a red build.

:::warn Watch out
`make test` runs the e2e suite, but the chaos test inside the same package tree is **opt-in**: it skips itself unless `JOBSCHED_CHAOS=1` is set. We learned the hard way what that means. A "passing" `make test` finishes in about a second for that package because it did nothing. If you want the chaos result, set the variable.
:::

## 52. The chaos harness

The e2e suite proves single scenarios. The chaos harness (`cmd/chaos`) proves the system survives *combinations*. It starts a real PostgreSQL in Docker, two `schedulerd` processes and three `worker` processes, submits jobs, and then plays a schedule of faults against them.

@fig chaosrig | The chaos harness. A schedule generated from a seed drives faults against real processes. When the faults stop it waits for every job to finish and checks all ten invariants.

The fault vocabulary is small and maps to real failures.

| Fault | How it is done | What it models |
|---|---|---|
| `kill_worker` | `kill -9` | a crashed or OOM-killed worker |
| `kill_scheduler` | `kill -9` | a crashed server instance |
| `freeze_worker` | `SIGSTOP`, later `SIGCONT` | a long GC pause or a stalled VM; the process is alive but silent |
| `restart_pg` | `docker restart` | a database restart, dropping every connection |
| `pause_pg` | `docker pause` | a database that stops answering without closing connections |
| `rule_drop_request` | an interceptor in the worker fails the call as unavailable before it is sent | a lost request |
| `rule_drop_response` | an interceptor in the server discards the reply after the handler has committed | the hardest case: the work happened, the worker does not know, and it must retry |
| `rule_delay` | the same interceptors add a fixed 300 ms to a call | a slow network |

The three rule faults exist only in a process started with `--chaos-mode`, and the configuration check refuses that flag unless `JOBSCHED_ALLOW_CHAOS=1` is also set, so a normal deployment cannot enable them by accident. The server-side interceptor only touches worker RPCs (claim, heartbeat and the settle calls), never the submit API.

A schedule is a **pure function of its seed**: the same seed gives the same list of events at the same times. That is what makes a failure reproducible, and it is why a failing seed can be saved as a fixed regression schedule. One is checked in at `test/chaos/schedules/all-faults-seed2.json`.

@fig faultline | The checked-in regression schedule for seed 2: 150 jobs of 885 ms on 3 workers with a 2 s lease. Three message faults run for the whole run, while a worker is killed at 0.16 s, the database restarted at 5.21 s, a scheduler killed at 8.69 s, and a worker frozen and the database paused around 11.3 s.

The lease is deliberately short, 2 s, and the jobs are 300 to 1,200 ms long, so a lost heartbeat or a freeze really does cross a lease boundary within a 15 s run. Long leases would make the test slow and the faults harmless.

:::numbers Measured
`go test ./test/chaos/` with `JOBSCHED_CHAOS=1`, three smoke seeds of 15 s plus the checked-in regression schedule, completed in 85.6 s in total. Seed 1: 12 faults, 170 of 170 jobs terminal, 4 stale rejections, 9 replays, 0 violations. Seed 2: 8 faults, 172 of 172, 5 stale, 14 replays, 0 violations. Seed 3: 9 faults, 170 of 170, 13 stale, 5 replays, 0 violations. Regression schedule: 8 faults, 172 of 172, 4 stale, 22 replays, 0 violations. A stale rejection means a worker whose lease had already been taken away correctly got refused. A replay means a retried settle was recognised as already done. Both being non-zero shows the faults reached the code paths they were meant to reach. The job totals sit above the configured 150 because the harness also runs a one-second `chaos-tick` schedule, whose jobs are checked like any other. Without the override, the default seed list is `1 2 3 4 5`; CI sets `1 2 3`.
:::

## 53. Shrinking a failure

A failing 15 s run with a dozen faults tells you something broke, not why. The harness therefore includes a **shrinker** based on delta debugging (`ddmin`), which finds a smaller schedule that still fails.

@fig ddmin | The shrinking idea on an illustrative case where only the sixth fault matters. The shrinker removes chunks of the fault list, keeps a removal only if the run still fails, and puts the chunk back if it passes.

The procedure has three stages, in this order. First it runs ddmin over the list of faults, removing halves and then smaller chunks. Then it halves the number of jobs while the run still fails. Finally it halves the job duration. Because the bugs it hunts are races, a single replay proves little, so a candidate counts as "still failing" if any of 3 replays fails. The result is written out as `minimal.schedule.json` next to a `report.md` that records how often the original failed on replay. That report has a template for root cause, fix and regression test, which a person has to fill in.

No real failure has been shrunk, because no run of the real code has failed an invariant. We did test the shrinker once against an injected bug, kept out of the repository: the reaper was changed to requeue an expired job a day into the future instead of now. Smoke seed 2 failed I1 with 22 jobs stuck in `ready`. The shrinker, with three replays per candidate, reduced 8 faults, 150 jobs and 885 ms per job to one fault (`pause_pg` for about 3 s), 37 jobs and 27 ms per job, and the minimal schedule reproduced 3 times out of 3. That is the right answer for that bug: any stall longer than the lease makes the reaper act, and killing a worker was not needed. It shows the shrinker finds a small trigger, not that it would find a subtle real one.

The same exercise showed a gap. An injected bug that removed the fence check from `Complete` survived 5 smoke seeds and 12 random seeds with zero violations, and, more embarrassingly, it also survived the whole e2e suite. The test we had for stale fences, `TestComplete_StaleFenceAfterReap_Rejected`, lets the replacement worker finish first, so the stale worker is refused because the job is already `succeeded`, not because of its fence. We added `TestSettle_StaleFenceWhileReplacementRunning_Rejected`, where the stale worker tries to complete, fail and release while the replacement still holds the job `running`, and checked that it fails against the broken build and passes against the real one. The lesson is to break your own code on purpose and see which test complains. The brief also has no invariant requiring that a job only dies after exhausting its attempts, and an injected bug that killed jobs on first expiry passed too; that one is still open.

:::interview Interview lens
**"How do you test a distributed system for race conditions?"** You cannot reliably find them by thinking, so make the system produce them. Run the real processes, inject the faults that cause races (kills, freezes, lost responses, a stalled database), and check invariants afterwards instead of asserting a particular outcome, because the outcome is nondeterministic and the invariants are not. Generate the fault schedule from a seed so any failure replays, and shrink failing schedules so a human gets a three-event reproduction instead of a twelve-event one.
:::

## 54. What testing found

The honest scorecard is short. Three bugs were found while building and verifying, none of them by the chaos harness catching an invariant violation.

| Finding | Found by | Class |
|---|---|---|
| F-1 | A manual smoke run: workers started heartbeating one default-lease interval too late when the server lease was shorter | Protocol timing |
| F-2 | Killing a worker under load while watching the dashboard: nine real lease expiries were invisible because a labelled counter appeared already incremented | Observability |
| F-3 | A chaos run with the Docker daemon down: the smoke command discarded the harness error, so a missing daemon looked like an invariant failure with no reason | Test tooling |

Two of the three would never be caught by a unit test, and the third is a bug in the testing tool itself, which is a useful reminder that the harness needs the same scrutiny as the product. A fair reading of "no invariant has ever been violated by a chaos run" is two things at once: the design is holding, and we have run only a few seeds locally. The same smoke job also runs in CI on every push, on a hosted runner, and passed on the latest commit we checked. The nightly workflow is set up to run a wider sweep of 30 runs of 45 s with 5 replays each, but no scheduled run has happened yet, so treat that sweep as designed, not measured.

:::key In one breath
Ten named invariants, enforced by the database where possible and checked by shared queries, the workers' settle logs and a metric where not, are the single definition of correct. One end-to-end suite of 19 tests runs the real server against a real PostgreSQL and ends every scenario by checking all of them. The chaos harness kills, freezes, restarts and delays real processes on a seeded schedule, judges the result by the same invariants, and shrinks any failing schedule with ddmin. All three smoke seeds and the checked-in regression schedule pass with zero violations. Testing found three bugs, one of them in the harness itself.
:::
