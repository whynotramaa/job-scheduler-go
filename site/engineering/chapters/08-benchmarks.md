@part XIV | What it costs | Claims about performance are worth only what the measurement behind them is worth. This part reports every experiment we ran, with the machine, the method and the spread between runs, and says plainly what each result does and does not show. The theme that comes out of it is that PostgreSQL is the limit, so most design choices are about asking it fewer, bigger questions. | where14

## 55. How to read these numbers

Every figure in this part came from one command, `make bench`, which starts its own PostgreSQL 18 container, runs `schedulerd` and the workers in the same process (except one experiment that needs a killable subprocess), and repeats each point three times. Bars show the **median** and whiskers show the **minimum to maximum**, because with three runs a mean hides the thing you most want to know, which is how much a result wobbles.

:::note The machine
A 4-core Intel Xeon VM at 2.30 GHz with 15.7 GiB of RAM, Ubuntu 24.04, Go 1.27.5, PostgreSQL 18.7 in Docker with its data on the container's overlay filesystem, `shared_buffers` set to 131072 pages of 8 kB (1 GiB), `max_connections` 400 and `synchronous_commit` left on. The load generator, the scheduler and the database share those four cores. Read every number as relative to the others, never as a ceiling for production hardware.
:::

Two habits kept the numbers honest. Dispatch delay (the time from a job's `run_at` to the moment it is first claimed) is measured with an **open-loop** generator that submits at a fixed rate regardless of how the system responds, because a closed-loop generator slows down when the system does and hides queueing. And every experiment reports the thing it was designed to isolate, not a blended score.

## 56. Throughput and batching

@fig e1 | E1: how fast one schedulerd drains a 10,000-job backlog of no-op jobs as the number of workers grows. Throughput rises from 1,796 to 2,790 jobs per second and then falls at 64 workers.

One worker with eight slots drains 1,796 jobs per second. Sixteen workers reach 2,790, and sixty-four do worse, 2,530. The curve flattens because the work is not the handler (these jobs do nothing), it is the database: each job costs a claim, a settle, and the row locks and WAL that go with them, and four cores can only do so many. Dispatch latency stays small throughout: p50 0.9 ms with one worker and 2.3 ms with sixteen or sixty-four, p99 between 4.1 and 7.8 ms at the median.

The first lever on that ceiling is **batching the claim**: take several jobs in one statement instead of one.

@fig e2 | E2: eight claim loops draining a 10,000-job backlog at different batch sizes. Batches of 10 and 50 are about equally good and clearly better than batch 1.

Batch 1 gives 1,750 jobs per second at 137% database CPU (more than one core). Batch 10 gives 3,003 at 116%, which is 1.7 times the throughput for less CPU. Batch 50 is the same within noise, 2,984. Batch 200 is *worse* and unstable: a median of 2,415 but a range from 799 to 2,567. The explanation we infer is that one claimer holding 200 rows leaves the others finding little to take, so the batch you grab starves your peers; we did not instrument that directly. The default is therefore a cap of 100 on what a worker may ask for, with the library asking only for as many jobs as it has free slots.

:::interview Interview lens
**"Why does batching help, and why does it stop helping?"** Each round trip pays fixed costs, a network hop, a transaction begin and commit, a WAL flush, that do not depend on how many rows it carries, so carrying ten rows instead of one divides those costs by ten. It stops helping when the fixed cost is already small next to the per-row cost, and it starts hurting when a big batch holds locks or rows that other workers could have used. The honest answer to "what batch size" is "measure it, and expect a plateau, not a peak".
:::

## 57. Heartbeats and lease length

Heartbeats are the standing cost of the lease design: a running job must be touched periodically or the reaper takes it back. E3 measures what batching them per worker buys.

@fig e3 | E3: 400 running jobs on four workers with a 3 s lease. One heartbeat RPC per job costs 373 RPCs per second and 22.6% of a database core. One batched heartbeat per worker costs 4 RPCs and 2.0%.

That is about 90 times fewer RPCs and about 11 times less database CPU. It is worth being exact about what did *not* improve: the number of rows written per second is about the same, 370 per second per-job against 433 batched, because every running job's lease still has to be extended once per round. Batching removes the overhead around the writes, not the writes themselves. (The per-job mode wrote slightly fewer rows only because it fell behind its own schedule: it managed 373 of a target 400 RPCs per second.)

The other cost of a lease is how long you wait after a crash. E4 killed a worker with `kill -9` and timed how long until a surviving worker had claimed all of its jobs again.

@fig e4 | E4: recovery after `kill -9` follows the lease almost exactly. The worker was killed about a second after its jobs started, so recovery is the lease minus about a second.

Recovery was 4.1 s for a 5 s lease, 14.1 s for 15 s, 29.6 s for 30 s and 59.3 s for 60 s. There were **zero false expiries** at every lease length, measured separately over 20 s of 2,000 jobs of 200 ms on 16 workers with no faults injected. So on this workload the 30 s default is conservative: a shorter lease would recover faster without expiring healthy jobs. We kept 30 s because a handler that stalls for a few seconds under a noisy neighbour is common in real systems and the experiment's 200 ms jobs are not, which is a judgement, not a measurement.

## 58. Scaling out, and what happens when you are overloaded

The intuition that more scheduler instances means more throughput is wrong here, and the experiment shows why.

@fig e5 | E5: 16 workers draining the same backlog through 1, 2 or 4 schedulerd instances, each with its own connection pool. Throughput fell as instances were added.

One instance drains 2,764 jobs per second, two drain 2,370 and four drain 2,165. The mean claim statement time went from 17.0 ms to 19.2 ms to 18.3 ms, so contention on the same rows rose a little. On a 4-core machine where the database is the bottleneck, extra schedulers add connections that fight for the same CPU and the same row locks. What more instances buy is **availability**, because the system survives losing one, not speed. On a machine where the database had spare capacity the picture could differ, and we did not test one.

@fig e7 | E7: four workers with eight slots and a 20 ms handler have a nominal capacity of 1,600 jobs per second. Jobs submitted at twice that rate pile up in the queue, and throughput falls below nominal.

Under double load the system completed 1,023 jobs per second, which is 64% of nominal capacity, while the ready queue grew by about 2,180 jobs per second and dispatch p99 for claimed jobs climbed to 13.5 s. Two things are worth drawing out. Throughput *drops* when overloaded, rather than holding at capacity, because claiming from a long queue under contention costs more than claiming from a short one. And there is no backpressure: the submit API accepts everything and the backlog absorbs it. Rate limiting at the door is outside what the brief asked for, so it is a known limitation, not an oversight. The practical alarm is the dispatch-delay panel, not queue depth.

## 59. Waiting, and the price of correctness

Section 32 told the story of E9 and E8: an idle long-polling worker cost about 4 database statements per second until the hub ticker was changed to run one readiness query per tick. At 256 idle workers that is 1,055.8 statements per second before and 10.3 after, with wake-up latency unchanged near 1.5 ms. That is the largest single improvement in the project, and it came from a measurement, not from a guess.

The last experiment prices the design's most controversial choice, the immutable `attempts` table that gets one insert per claim.

@fig e10 | E10: eight goroutines claiming a 20,000-job backlog directly from the store. A bench-only build with the claim-time insert disabled reaches 14.6% more throughput, which means the insert costs about 12.7% of the throughput it is compared with.

With the insert, the store does 39,733 claims per second. With a bench-only build that skips it (and therefore breaks several invariants, so it can never ship), 45,527. That is roughly 13% of raw claim throughput. We consider it cheap for what it buys: replay detection that stays correct after later attempts, plus invariants that become constraints. The WAL bytes per claim were too noisy to interpret: 914 B with the insert and 855 B without, but the disabled build's own range, 687 to 963 B, contains the normal build's value.

## 60. What we did not measure

A benchmark section that lists only its wins is advertising. These are the gaps.

The one-hour soak (experiment E6) ran once, at 300 jobs per second with retention keeping rows for five minutes, and it is a single run on one machine. Over its twelve samples dispatch p99 stayed between 2.2 and 4.2 ms, the `jobs` table levelled off at about 23 MB with 8.5 MB of indexes after the first ten minutes, dead tuples hovered near 26,000, and autovacuum ran 60 times, about once a minute. The `attempts` table grew from 15 MB to about 20 MB and then stopped growing. So the retention loop and autovacuum together keep up with this rate. What the run does not show is a longer horizon (days), a higher rate, or a long-running transaction holding back vacuum, none of which we tried. We measured one PostgreSQL node on a small VM, so nothing here says how the design behaves with replication lag, a managed database with network latency to the scheduler, or many more cores. All jobs were no-ops or 20 ms and 200 ms sleeps, so real handlers with real variance are untested. And every experiment ran three times, which is enough to see wobble and not enough for a confidence interval.

:::key In one breath
PostgreSQL is the ceiling, at about 2,800 jobs per second on four shared cores. Batching the claim to 10 to 50 jobs gives 1.7 times the throughput of batch 1, and batching heartbeats per worker cuts RPCs about 90 times and database CPU about 11 times without reducing the rows written. Recovery after a crash equals the lease, with no false expiries at any lease length tested. More scheduler instances reduced throughput on this machine and buy availability only; at double load throughput falls to 64% of nominal and the queue grows without backpressure. The attempts row costs about 13% of raw claim throughput, and the hub ticker fix cut idle database load about 100 times. The one-hour soak stayed flat at 300 jobs per second; replication, real handlers and longer horizons were not measured.
:::
