@part XV | Shipping it | A system you cannot start is a system you cannot trust. This part covers the container image, the compose stack that brings up the whole thing with one command, the CI pipeline that is supposed to keep it honest, and the things you would change before running it for real. | where15

## 61. The image

There is one `Dockerfile` and it builds one image that contains every binary: `schedulerd`, `worker`, `jobctl` and the benchmark tool. The first stage compiles on `golang:1.27-alpine` with `CGO_ENABLED=0`, `-trimpath` and stripped symbols, so the output is a set of static executables with no build paths baked in. The second stage starts from plain `alpine:3`, creates an unprivileged user (uid 10001), copies the binaries in and runs as that user. There is no entrypoint; each service in compose chooses its own command.

Two caveats are worth stating, because an interviewer will ask. First, the bench binary ships in the same image as the server. That is convenient for the compose demo, where the load generator runs from the same image, but a production image should not carry a tool that is built with a special tag to break invariants for measurement. Splitting it into a second image or stage is a small change we have not made. Second, the base images come from `mirror.gcr.io` because anonymous pulls from Docker Hub are rate limited, which we hit while building this. It is the same content, served from a different registry.

:::warn Watch out
`CGO_ENABLED=0` matters twice. It lets the binary run on Alpine, which uses musl, without a matching C library, and it removes a whole class of "works in the builder, crashes in the runtime image" failures. The price is that anything needing cgo (some DNS resolution modes, some database drivers) is unavailable. The pgx driver we use is pure Go, so we lose nothing.
:::

## 62. The compose stack

`make up` runs `docker compose up -d --build` and brings up eight containers. The point of the stack is that the dashboard is not an afterthought: it works on the first start with no clicking.

@fig composemap | The compose stack. Workers dial both schedulerd instances, both instances share one PostgreSQL, and Prometheus scrapes all four processes for Grafana to draw.

Several choices in the file carry a reason.

**Postgres starts first and is waited for.** The schedulers depend on the database being *healthy*, not merely started, using `pg_isready` every 2 s for up to 30 tries. Without that, the first schedulerd would race the database's startup and exit.

**Both schedulers run migrations on start.** Each is configured with `JOBSCHED_MIGRATE=true`, which sounds like a recipe for two processes migrating at once. It is safe because migrations take a PostgreSQL advisory lock for the session, so the second instance waits, finds nothing to do and carries on.

**Workers list both scheduler addresses**, and the worker's gRPC client round-robins across them, so killing one schedulerd leaves the workers working against the other. **The worker's stop grace period is 30 s**, longer than the worker's own 20 s shutdown grace, so Docker does not `SIGKILL` a worker that is politely releasing its jobs.

**Every published port is bound to `127.0.0.1`.** Nothing in the stack is reachable from outside the host by default. Grafana allows anonymous viewing and uses `admin` as the admin password, which is a demo convenience and the first thing to change anywhere real.

A full stack run was verified by hand on this machine: all services came up, both schedulers answered `/readyz`, a submitted job settled, and the dashboard rendered live data. The failure test was `kill -9` on one worker under load. The database showed 9 expired attempts, the jobs were retried to success, and `jobctl check --terminal` reported that all invariants hold. That run is also how finding F-2 appeared: the dashboard's lease-expiry panel read zero while nine expiries had really happened, which section 48 explains.

## 63. CI, and an honest status

The pipeline has four jobs that run on every push and pull request, plus one that runs overnight.

@fig cipipeline | The CI pipeline. Four jobs run in parallel on every push. A nightly workflow sweeps many random chaos seeds and uploads the artifacts of any failure.

The **lint** job is stricter than most. It runs `buf lint` on the protobuf definitions, `buf breaking` against the main branch (which fails a change that would break wire compatibility), regenerates the Go code and fails if `git diff` shows any difference (so generated code can never be stale), then `golangci-lint` and `go vet`, once plain and once with the `bench` build tag so the benchmark code is also checked. The **test** job runs the e2e suite under the race detector. The **chaos-smoke** job runs the opt-in chaos test with seeds 1, 2 and 3 plus the stored regression schedule, with a 25-minute cap. The **docker** job builds the image without pushing it, which catches a broken Dockerfile.

The **nightly** workflow, at 03:17 UTC, runs 30 random seeds of 45 s each with 5 replays of any failure, and on failure uploads the schedule, the shrunk schedule, the report and the logs.

:::warn Watch out
The `ci` workflow has run on every push to the branch. On the latest commit we checked, all four jobs passed on GitHub's hosted runners: lint, test, chaos-smoke (about two minutes) and docker. That includes the e2e job starting PostgreSQL through `testcontainers` on a hosted runner, which was the part we could not be sure of locally. What has not happened is a scheduled nightly run, so the wider chaos sweep is configured but unmeasured.
:::

## 64. Before you run it for real

The compose stack is a demo. The list below is what we would change first, in the order we would change it, and the reasons are the same ones an interviewer is probing for.

| Change | Why |
|---|---|
| Replace the demo database password and the Grafana admin password with real secrets | They are literal values in a file that is checked in |
| Turn on TLS for gRPC | The scheduler API carries job payloads in the clear, and there is no authentication at all, which the brief lists as a non-goal |
| Run PostgreSQL as a managed or replicated service | A single node is the single point of failure for the whole system; the schedulers are stateless, the database is not |
| Add a pooler such as PgBouncer in transaction mode only if instance count grows | Each schedulerd keeps its own pool, and E5 showed extra connections do not buy throughput |
| Split the bench tool out of the runtime image | It does not belong in production |
| Put backpressure or rate limiting in front of submit | E7 showed the queue grows without bound at double load |
| Set a retention age that matches your storage budget | The default of 7 days keeps terminal jobs for a week; the soak that would tell you what that costs was not completed |

:::interview Interview lens
**"How would you deploy this and what would worry you?"** Stateless schedulers and workers scale horizontally and can be killed freely, because the lease and fence design makes that safe, so I would run them as a plain deployment with a few replicas for availability. What worries me is the one stateful piece: a single PostgreSQL is the throughput ceiling and the availability ceiling. I would put it on a managed service with a standby, watch pool acquire time and dispatch delay as the early warnings, and size the pool per instance so the total stays under the database's connection limit.
:::

:::key In one breath
One image holds every binary, built static on Alpine and run as an unprivileged user. `make up` starts eight containers: a health-checked PostgreSQL, two schedulers that migrate safely under an advisory lock, two workers with a stop grace longer than their own shutdown, and a provisioned Prometheus and Grafana, all bound to localhost. CI lints, checks generated code and wire compatibility, runs the e2e suite under the race detector, runs chaos smoke seeds and builds the image, and passes on GitHub's hosted runners, with a nightly sweep for wider chaos coverage that has not yet had a scheduled run. Passwords, TLS, authentication, a replicated database, backpressure and an image without the bench tool are what changes before real use.
:::
