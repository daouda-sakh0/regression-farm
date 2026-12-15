# Mini EDA regression farm: build plan for a coding agent

**What to build:** a small, working version of an EDA chip-verification regression farm, running on a local **kind** Kubernetes cluster on an Apple Silicon Mac (M1 Max, 64 GB). Write it in **Go**.

**Why it exists:** it recreates a system design the owner worked through for NVIDIA EDA Infrastructure interviews. The design's central claim is that **simulator licenses, not CPU cores, are the scarce resource**. The farm has to treat licenses as a first-class schedulable resource, tolerate competition from users outside the system, absorb infrastructure failures without blaming engineers, and report regression turnaround.

> **Note to the owner:** to give the agent something buildable, this plan makes calls that your drill hadn't reached yet: relationships, the hot path, API, data model, invariants and feedback loops. Each one is marked **[DESIGN CALL]**. If you'd rather work those out on paper first, do that before you read sections 6–9, then compare.

---

## 0. Instructions for the coding agent

1. Work **milestone by milestone** (section 10). Don't start a milestone until the previous one's acceptance checks pass.
2. Commit after each milestone, with a message naming it (e.g. `M2: farmd API, store, runner events`).
3. Keep `README.md` current: prerequisites, `make` targets, and how to run each demo.
4. Never skip, disable or weaken a test or an invariant check to make a milestone pass. If something can't be done as written, stop and explain why.
5. Prefer the standard library plus a few well-known dependencies (listed in section 4). Don't add a message broker, service mesh or web framework unless a milestone asks for one.
6. Everything has to run on **arm64** (Apple Silicon). Build images for `linux/arm64` and load them into kind with `kind load docker-image`. Don't push to a registry.
7. Pin tool and chart versions to the latest stable releases at build time, and record them in `README.md`. Check the current Kueue docs for its API version and its config for fair sharing and preemption, rather than trusting this plan's field names.

---

## 1. The problem being modelled

> "Design a system that runs nightly chip-verification regressions for our hardware teams. A regression is thousands of short simulation jobs. Teams share a Kubernetes compute cluster and a limited pool of EDA tool licenses. Engineers want to know as quickly as possible whether their regression passed."

### Functional requirements (from the owner's notes)
1. An engineer submits a regression (a set of simulation jobs), nightly or ad hoc, with a priority tier.
2. The system runs each job with exactly one simulator license and the compute it needs.
3. Higher tiers are scheduled ahead of lower ones (tape-out > critical > development > nightly). Within a tier, teams get a fair share.
4. The system automatically retries jobs that fail for infrastructure reasons, and reports only design failures as failures.
5. An engineer sees a regression's progress and early failures while it runs, and the final result (pass rate plus failing tests) when its last job finishes.
6. The system notifies the engineer when infrastructure retries run out, with the cause.
7. A team lead views pass/fail rates and turnaround across their team's regressions.

### Constraints
- A license is held by exactly one job at a time, and returned when the job finishes or fails.
- A job never starts running without a license.
- The license pool is shared with desk users outside the cluster, so the scheduler doesn't own it.
- A regression is done only when its **last** job finishes, so the slowest jobs set the turnaround.
- Open question, made configurable here: whether to preempt running lower-tier jobs to free licenses for tape-out.

### Real scale vs. local scale
| | Real (interview prompt) | Local default (configurable) |
|---|---|---|
| Teams | ~20 | 3 (`team-a`, `team-b`, `team-c`) |
| Jobs per regression | ~2,000 | 300 |
| Regressions per "night" | ~500 | 6–10 per demo |
| Job runtime | 5 s–10 min, median ~30 s | 1–60 s, median ~3 s (lognormal, scaled 10× down) |
| Cores | ~10,000 | kind: 1 control plane + 2 workers |
| Licenses | ~2,000 (≈5 cores per license) | **20** |
| Turnaround goal | nightly by 8 AM; ad hoc p95 ≤ 1 h | ad hoc p95 reported, not enforced |

Keep the ratio "licenses are scarcer than cores": with 20 licenses and roughly 6–8 CPUs available to kind, the CPU request per job (250m) must allow well over 20 jobs' worth of CPU, so licenses, not cores, are what limits throughput.

---

## 2. Entities → components

The owner's entity list, in their 2×2 (state / event / external / internal), mapped to what gets built.

| Entity | Box | Built as |
|---|---|---|
| Regression | State | `regressions` table |
| Simulation job | State | `jobs` table (one row per test) plus one Kubernetes `Job` per attempt |
| Simulator license | State | Lives in the fake license server (`licensed`), **not** in our database: we don't own it |
| License lease | State | `license_leases` table: one row per job attempt that holds a license. The "one license, one job, always returned" rule is enforced here |
| Team share | State | Kueue ClusterQueue per team (nominal quota, borrowing) plus `team_shares` table for reporting |
| License usage snapshot | State (derived) | `license_snapshots` table, filled by polling `licensed /usage`. A **hint**, stale on arrival |
| Regression progress / result | State (derived) | `regression_progress` table, kept up to date by the aggregator |
| Job lifecycle events | Event | `job_events` table (append-only): submitted → license acquired → started → passed / failed (cause) → retried → license released |
| Engineer | External | `regress` CLI |
| Nightly trigger | External | Kubernetes `CronJob` that calls the submission API |
| Team lead | External | `regress report --team` plus a Grafana dashboard |
| Desk users | External | `deskusers` Deployment that checks licenses out of `licensed` directly, bypassing the farm |
| Simulator | External | `fakesim` binary: a black box with an exit code and logs. It checks out its own license at boot and returns it on exit |
| License server | External | `licensed`: a FlexLM-like HTTP service with failure knobs |
| Submission | Internal | `farmd` API handler: validates a regression and expands it into jobs |
| Job scheduler | Internal | **Kueue** (admission: tier, fair share, license quota) plus `farmd`'s dispatcher (creates Kubernetes Jobs in a bounded window) |
| Job runner | Internal | `runner`: the pod's entrypoint. It wraps `fakesim`, reports lifecycle events and makes sure the simulator exits on every path |
| Failure classifier | Internal | `farmd` package `classifier`: infra vs. design for each failed attempt |
| Retryer | Internal | `farmd` package `retry`: re-queues infra failures up to a limit, then hands off to the notifier |
| Aggregator | Internal | `farmd` package `aggregate`: turns events into progress, results and team metrics |
| Notifier | Internal | `farmd` package `notify`: writes `notifications` rows and logs them. Optionally posts to a webhook URL |

**Boundary rule from the design:** the simulator runs inside our pod but is **external**, because we can't change its logic. The runner is internal: it's our code around a black box. Keep that split in the code. `fakesim` must not import anything from `internal/`.

---

## 3. Architecture

```
                 ┌──────────────── kind cluster ────────────────────────────────────────┐
  Engineer       │                                                                      │
  (regress CLI) ─┼─► farmd API ──► Postgres  (regressions, jobs, events, leases, ...)    │
  Nightly        │     │   ▲                                                            │
  CronJob ───────┼─────┘   │ events (HTTP)                                              │
                 │     dispatcher ──► k8s Job (suspended, queue label) ──► Kueue        │
                 │                                                admits by tier,       │
                 │                                                fair share,           │
                 │                                                license quota         │
                 │                                                    │                 │
                 │                                                    ▼                 │
                 │                                       Pod: runner ─► fakesim         │
                 │                                                        │  checkout / │
                 │                                                        │  heartbeat /│
                 │                                                        ▼  checkin    │
                 │   deskusers ──────────(bypasses farm)──────────►  licensed (pool=20) │
                 │                                                        ▲             │
                 │   farmd snapshot poller ── GET /usage ─────────────────┘             │
                 │   farmd job reconciler ◄── watch Jobs/Pods (OOMKilled, evicted, ...) │
                 │   Prometheus + Grafana ◄── /metrics (farmd, licensed)                │
                 └──────────────────────────────────────────────────────────────────────┘
```

**[DESIGN CALL] Hot path:** a job going from *eligible* → *admitted* → *running with a license*. Nobody waits on one job, but turnaround is the sum of thousands of these, and the regression ends with its slowest job. Optimise for **license utilisation while work is queued** and **dispatch latency**, and report **regression turnaround** as the user-facing metric. Everything else (aggregation, notifications, reports) is async and must never block dispatch.

---

## 4. Tech stack

- Go (latest stable). Modules: `k8s.io/client-go` and `sigs.k8s.io/controller-runtime` (Job/Pod watching, typed Kueue objects if convenient), `github.com/jackc/pgx/v5`, `github.com/prometheus/client_golang`, `github.com/spf13/cobra` (CLI only). `net/http` for servers.
- Postgres 16 in-cluster (a single StatefulSet, or the Bitnami chart), with migrations as plain SQL run by `farmd` at startup.
- Kueue (latest release, installed from its release manifest), with fair sharing enabled in its config.
- kube-prometheus-stack (Helm) for Prometheus and Grafana. Dashboards are provisioned from JSON in the repo.
- kind with 1 control-plane node and 2 worker nodes. Raise `maxPods` on the workers (e.g. 250) through `kubeadmConfigPatches`.
- Mac prerequisites: Docker Desktop or Colima with at least 8 CPUs and 16 GB of RAM, plus `kind`, `kubectl`, `helm` and `go`.

### Repository layout
```
regression-farm/
  cmd/
    farmd/       # API, dispatcher, reconciler, classifier, retryer, aggregator, notifier, snapshot poller
    runner/      # pod entrypoint wrapping fakesim
    fakesim/     # the black-box "simulator"
    licensed/    # fake FlexLM-style license server
    deskusers/   # competing desk-user load
    regress/     # CLI: submit, status, failures, report, check
  internal/
    api/ store/ dispatch/ reconcile/ classifier/ retry/ aggregate/ notify/ snapshot/ licenseclient/ metrics/
  migrations/    # SQL
  deploy/
    kind/kind-config.yaml
    kueue/       # ResourceFlavor, ClusterQueues, Cohort, LocalQueues, WorkloadPriorityClasses, config
    farm/        # farmd, licensed, deskusers, postgres, cronjob, RBAC
    monitoring/  # helm values, dashboards
  scripts/       # node patch for the extended resource, demo drivers
  Makefile
  README.md
  docs/design.md # the design in prose: entities, hot path, invariants, loops, tradeoffs
```

---

## 5. Component specs

### 5.1 `licensed`: fake license server (external)
- In-memory pool of `POOL_SIZE` licenses (default 20) for one feature, `vcs`.
- `POST /checkout {holder}` → `200 {token}` or `409 {error:"no_license"}`. Each holder string is opaque to the server.
- `POST /heartbeat {token}` → 200, or 404 if the token was reclaimed.
- `POST /checkin {token}` → 200 (idempotent: a second check-in is a no-op).
- **Lease TTL:** a token with no heartbeat for `LEASE_TTL` (default 30 s) is reclaimed. This simulates how a dead job's license leaks until the server times it out.
- `GET /usage` → `{total, in_use}`. **Aggregate only:** no per-holder breakdown, so the farm can't tell its own checkouts from desk users' except by subtracting its own leases.
- Fault knobs, settable at runtime with `POST /admin/faults`: `latency_ms`, `error_rate` (returns 503), `down` (refuse all requests).
- Prometheus: `licensed_in_use`, `licensed_checkouts_total{result}`, `licensed_reclaimed_total`.

### 5.2 `fakesim`: the simulator (external, black box)
Arguments: `--test NAME --seed N --license-server URL`. Behaviour:
1. Checks out a license at boot. If none is free, it prints `LICENSE ERROR: no license available` and exits with code **3**. A real simulator doesn't wait politely, which is the whole reason gating matters.
2. Prints `LICENSE CHECKOUT token=<t>` to stdout. This is how the runner learns the token, the way a real tool logs its checkout.
3. Heartbeats every 5 s.
4. Sleeps for a runtime drawn from a lognormal distribution (median `RUNTIME_MEDIAN`, default 3 s; clipped to 1–60 s). It writes a few small files to `$WORKDIR`.
5. Decides the outcome:
   - **Design failure** is deterministic per `(test, seed)`: `hash % 100 < DESIGN_FAIL_PCT` (default 3). It prints `TEST FAILED: assertion ...` and exits with code **1**. The same test fails again on retry.
   - **Flaky:** tests whose hash falls in a `FLAKY_PCT` band (default 1) fail randomly half the time, with the same message.
   - Otherwise it prints `TEST PASSED` and exits with code **0**.
6. Checks its license back in on a normal exit.
7. Fault injection through environment variables (all default to 0): `CRASH_PCT` (SIGKILL itself mid-run without checking in, which leaks the license), `OOM_PCT` (allocates past its memory limit), `HANG_PCT` (sleeps forever), `TOOL_CRASH_PCT` (exits with code 139 and a segfault message).

### 5.3 `runner`: the job runner (internal)
The pod's entrypoint: `runner -- fakesim <args>`.
- Before starting: POSTs a `started` event to `farmd` (job id, attempt and pod name come from env/downward API).
- Runs `fakesim` in its own process group, tees stdout/stderr, and keeps the last 4 KB.
- When it sees `LICENSE CHECKOUT token=...`, it POSTs a `license_acquired` event with the token.
- Enforces `JOB_TIMEOUT` (default 120 s): on timeout it sends SIGTERM to the process group, then SIGKILL after 5 s, and reports `timeout`.
- On exit: POSTs a `finished` event with the exit code, signal, timed-out flag, log tail and, if it saw one, the token. Then it calls `licensed /checkin` for that token. **Belt and braces:** the runner makes sure the license goes back on every path it controls. Check-in is idempotent, so a double return is harmless.
- If `farmd` is unreachable, it retries events with backoff for up to 30 s, then exits with the simulator's exit code. The reconciler (5.5) covers the gap.
- The runner reports **facts only**. Classification happens in `farmd`.

### 5.4 `farmd` API (Submission plus read paths)
JSON over HTTP. Mutating calls take an `Idempotency-Key` header.

| Endpoint | Purpose |
|---|---|
| `POST /v1/regressions` `{owner, team, tier, type: nightly\|adhoc, tests: N or [{name, seed}]}` | Validate, expand into `jobs`, return `202 {id}` |
| `GET /v1/regressions/{id}` | Progress: counts by status, pass rate, elapsed time, done flag |
| `GET /v1/regressions/{id}/failures` | Design failures (and infra-exhausted ones, labelled separately), with log tails |
| `GET /v1/teams/{team}/report?since=` | Turnaround p50/p95, pass rates, infra retry rates |
| `GET /v1/notifications?owner=` | Notifications |
| `POST /v1/events` | Runner → farmd lifecycle events (idempotent on `(job_id, attempt, type)`) |
| `GET /metrics`, `GET /healthz` | |

Validation: tier ∈ {tapeout, critical, development, nightly}; team must exist; 1 ≤ tests ≤ 5,000.

### 5.5 `farmd` background loops
Each loop is its own goroutine with a clear interval. Each one records its last run time and duration as metrics.

| Loop | Triggered by | Reads | Writes | Timing |
|---|---|---|---|---|
| **Dispatcher** | Timer (1 s) | `jobs` in `pending`, team and tier | Kubernetes `Job` objects (with the Kueue queue label and priority class); job → `dispatched` | Async. Keep at most `DISPATCH_WINDOW` (default 200) unfinished Kubernetes Jobs per ClusterQueue, so etcd isn't flooded. At real scale you'd never create 1M Job objects up front |
| **Job reconciler** | Watch on Jobs/Pods (level-triggered, plus a resync every 30 s) | Kubernetes Job/Pod status, `jobs` | Synthesises a `finished` event when the pod died without the runner reporting (OOMKilled, Evicted, node lost, image pull error). Deletes Kubernetes Jobs once they're recorded | Async |
| **Classifier** | `finished` events | Event plus pod reason | Cause on the failed event: `design`, `infra:license`, `infra:oom`, `infra:node`, `infra:timeout`, `infra:tool_crash`, `infra:unknown` | Inline with event ingestion (cheap and deterministic) |
| **Retryer** | Classified failures | Attempt count | Job → `pending` with attempt+1 after a backoff (2 s, 4 s, 8 s ± jitter), or → `infra_exhausted` | Async |
| **Aggregator** | New events | `job_events` | `regression_progress`, `team_shares` usage | Async, batched every 1 s. Progress staleness of a couple of seconds is fine |
| **Notifier** | `infra_exhausted` | Job, regression owner | `notifications` row, log line, optional webhook | Async |
| **Snapshot poller** | Timer (5 s) | `licensed /usage`, active `license_leases` | `license_snapshots` (`in_use − ours = desk_estimate`) | Async |
| **Quota adjuster** (M6) | New snapshot | Latest snapshot | Patches the Kueue ClusterQueues' license quota | See section 8 |

**Classifier rules [DESIGN CALL]** (keep them in one table-driven function, with unit tests per row):

| Facts | Cause |
|---|---|
| exit 0 | pass |
| exit 1 and log contains `TEST FAILED` | design |
| exit 3 or log contains `LICENSE ERROR` | infra:license |
| pod reason `OOMKilled` | infra:oom |
| pod `Evicted`, node lost, or no runner events and the pod is gone | infra:node |
| runner reports a timeout | infra:timeout |
| exit 139 or `segfault` in the log | infra:tool_crash |
| anything else | infra:unknown |

**Retry policy [DESIGN CALL]:** retry `infra:*` up to `MAX_ATTEMPTS` (default 3). Never retry `design`, except when `FLAKE_RERUN=true`: then rerun a design failure once, and if it passes, mark the job `flaky` (reported separately, not as a pass or a failure).

---

## 6. Kueue setup (scheduler)

- **License as an extended resource.** Patch every worker node to advertise a large capacity of `example.com/vcs-license` (e.g. 1,000) with `scripts/advertise-licenses.sh`, so nodes never limit it. **The Kueue quota is the real limit.** Every fakesim pod requests `example.com/vcs-license: 1`, plus `cpu: 250m` and `memory: 128Mi` (limit 256Mi, so `OOM_PCT` actually triggers OOMKilled).
- **ResourceFlavor** `default`.
- **Cohort** `farm`, with one **ClusterQueue per team**: nominal quota for licenses ≈ pool / teams (7 + 7 + 6 = 20), generous CPU and memory, borrowing allowed within the cohort. Turn on Kueue **fair sharing**, so an idle team's share flows to busy teams and is reclaimed when they come back.
- **LocalQueue** per team in namespace `farm-jobs`.
- **WorkloadPriorityClasses:** `tapeout` 1000, `critical` 500, `development` 100, `nightly` 10.
- **Preemption [DESIGN CALL, configurable]:** default `withinClusterQueue: LowerPriority` and `reclaimWithinCohort: Any`, with preemption of running jobs allowed only for `tapeout`. Document the tradeoff in `docs/design.md`: preemption wastes partial runs and releases licenses mid-run, but it lets tape-out work start sooner.
- Kubernetes Jobs: `suspend: true` at creation (Kueue un-suspends on admission), `backoffLimit: 0` (our retryer owns retries, not Kubernetes), `ttlSecondsAfterFinished: 300`, labels `farm/regression`, `farm/job`, `farm/attempt`, `farm/team`, `farm/tier`.

**Ungated mode (M1b demo):** a flag on `farmd` (`GATING=off`) sends Jobs to a ClusterQueue with no license quota, so every dispatched pod starts immediately and fakesims race for 20 licenses. Most will exit with code 3, and the retryer will thrash.

---

## 7. Data model (Postgres)

```sql
regressions(id uuid pk, owner text, team text, tier text, type text,
            idempotency_key text unique, submitted_at timestamptz, finished_at timestamptz null)
jobs(id uuid pk, regression_id uuid fk, test_name text, seed bigint,
     status text,              -- pending|dispatched|running|passed|failed_design|flaky|infra_exhausted
     attempt int, last_cause text null, updated_at timestamptz,
     unique(regression_id, test_name))
job_events(id bigserial pk, job_id uuid fk, attempt int, type text, cause text null,
           exit_code int null, detail jsonb, at timestamptz,
           unique(job_id, attempt, type))           -- idempotent ingestion
license_leases(job_id uuid, attempt int, token text, acquired_at timestamptz, released_at timestamptz null,
               primary key(job_id, attempt))
  -- partial unique indexes enforce the lease rules atomically in storage:
  create unique index one_active_lease_per_job   on license_leases(job_id) where released_at is null;
  create unique index one_job_per_active_license on license_leases(token)  where released_at is null;
team_shares(team text pk, nominal_licenses int, borrowing_limit int)
license_snapshots(at timestamptz pk, total int, in_use int, ours int, desk_estimate int)
regression_progress(regression_id uuid pk, queued int, running int, passed int, failed_design int,
                    flaky int, infra_exhausted int, pass_rate numeric, done bool, updated_at timestamptz)
notifications(id bigserial pk, owner text, regression_id uuid, job_id uuid, cause text, at timestamptz, sent bool)
```

Status changes on `jobs` use conditional updates (`UPDATE ... WHERE status = $expected`), so two loops racing on the same job can't both win.

---

## 8. Invariants and feedback loops [DESIGN CALL]

### Invariants (checked by `regress check` and by the e2e tests)
1. **One license, one job:** a token is held by at most one active lease, and a job attempt holds at most one license. *Guard:* the partial unique indexes in section 7.
2. **Always returned:** every finished attempt's lease is released within `LEASE_TTL` + 10 s. *Defence:* runner check-in (guard on normal paths), plus the license server's TTL reclaim and the reconciler closing out leases for dead pods (loop).
3. **Gated jobs don't start without a license:** in gated mode with no desk users, `licensed_checkouts_total{result="no_license"}` stays at 0.
4. **Infra failures are never reported as design failures:** no job in `failed_design` has an `infra:*` cause on its last attempt.
5. **Done means done:** `regression_progress.done` ⇔ every job in the regression is terminal (`passed`, `failed_design`, `flaky` or `infra_exhausted`).
6. **Counts add up:** for every regression, queued + running + terminal = number of jobs.

### Feedback loops
| Pressure | Measure | Target | Act | Latency |
|---|---|---|---|---|
| Desk users take licenses outside the farm | `desk_estimate` from snapshots | Our quota + desk usage ≤ pool − headroom (1) | Quota adjuster patches the ClusterQueue license quotas down or up (keeping the fair-share ratios) | Snapshot interval (5 s) + Kueue reconcile. A **hint**, not a guarantee: the simulator's own checkout is the real test, and a lost race shows up as `infra:license` and a retry |
| License server slow or down | Checkout error rate and latency | Error rate < 5% | Pause the dispatcher (stop creating new Jobs) until the error rate recovers. Don't pile retries onto a sick server | 10–30 s |
| Retry storm after an infra blip | Retries per minute | Below a retry budget (e.g. 20% of attempts) | Stretch the backoff; above budget, send new failures straight to `infra_exhausted` with cause `retry_budget` | 1 min window |
| Starvation of low tiers | Age of the oldest pending `nightly` job | < `STARVATION_AGE` (default 10 min) | Raise that regression's priority one step (aging) | Measured every 30 s |
| Backlog in event processing | Age of the oldest unaggregated event | < 5 s | Batch more per tick. Don't add goroutines if Postgres is the bottleneck | 1 s ticks |

Guard vs. loop, as the owner's study guide puts it: guards protect an invariant at request time, and loops restore it after it breaks. Write both columns into `docs/design.md`.

---

## 9. Observability

Prometheus metrics from `farmd` (names may vary slightly; keep labels low-cardinality):
- `farm_queue_wait_seconds` histogram {tier, team}: Job created → pod running.
- `farm_dispatch_latency_seconds` histogram: Kueue admission → runner `started`. Pod startup cost is comparable to the 3 s median runtime, so call it out: it's the "a 5 s job waiting 30 s" problem.
- `farm_job_runtime_seconds` histogram {result}.
- `farm_regression_turnaround_seconds` histogram {tier, type}: submission → last job terminal.
- `farm_jobs_total` {result, cause}, `farm_retries_total` {cause}, `farm_infra_exhausted_total` {cause}.
- `farm_license_leases_active`, `farm_license_desk_estimate`, `farm_license_quota` {team}.
- `farm_oldest_pending_age_seconds` {tier}, `farm_event_backlog_age_seconds`.
- `farm_loop_last_run_timestamp` {loop}.

One Grafana dashboard, **"Regression farm"**, that tells the story in 30 seconds: license utilisation (ours vs. desk vs. free), queue wait p50/p95 by tier, jobs per minute, regression turnaround, infra failures by cause, retries, oldest pending age, and a table of running regressions with progress.

Alerts (as Prometheus rules; no paging): license utilisation > 90% for 30 min; license-caused queue wait > 30 min; utilisation < 50% while work is queued (over-gating); event backlog age > 30 s.

---

## 10. Milestones

| # | Deliverable | Done when |
|---|---|---|
| **M0** | Repo scaffold, kind config, `make up` / `make down`, Kueue and Postgres installed, the extended resource advertised on the workers | `make up` on a clean Mac gives a ready cluster; `kubectl get clusterqueues` lists the team queues |
| **M1** | `licensed` and `fakesim`, with unit tests; images built and loaded | A one-off pod running fakesim checks out, heartbeats and checks in. `CRASH_PCT=100` leaks a license that's reclaimed after the TTL |
| **M2** | `farmd` (API, store, migrations, event ingestion), `runner`, and the `regress submit/status` CLI. Dispatcher creates Kubernetes Jobs; the reconciler records outcomes | `regress submit --team team-a --tier development --tests 50` runs to completion; `regress status` shows correct counts; invariants 1, 5 and 6 pass |
| **M3** | Kueue gating, tiers and fair share, wired up | 300 jobs never have more than 20 running with a license. A `tapeout` regression submitted mid-run starts ahead of queued `nightly` work. With two teams busy, license use converges toward the configured shares |
| **M1b** | Ungated "before" demo (`make demo-ungated`) | Shows `no_license` exits, retry thrash and wasted pod-seconds, compared with `make demo-gated` on the same workload. Print a side-by-side summary |
| **M4** | Classifier, retryer and notifier, plus fault injection | With `OOM_PCT`, `CRASH_PCT`, `HANG_PCT` and `TOOL_CRASH_PCT` set to 2 each, every injected fault is classified as `infra:*` and retried. Design failures are never retried (unless `FLAKE_RERUN`). Exhausted retries produce a notification with the cause. Invariants 2 and 4 pass |
| **M5** | Aggregator, `regress failures`, `regress report --team`, and the nightly CronJob | Progress updates while a run is going; failing tests are listed with log tails; the team report shows turnaround p50/p95 and pass rates |
| **M6** | `deskusers` (holds a varying 0–8 licenses on a slow wave), snapshot poller, quota adjuster, and the license-server-health loop | With desk users active, `no_license` exits stay rare and quotas visibly track desk usage. With `licensed` set to `down`, the dispatcher pauses and resumes on recovery, and no jobs are charged as design failures |
| **M7** | Prometheus metrics, Grafana dashboard, alert rules | `make demo-night` (submits 6–10 regressions across teams and tiers, injects a tape-out mid-run, turns on desk users) and the dashboard tells the story |
| **M8 (stretch)** | (a) In-cluster NFS server, with fakesim doing a small-file storm on it and filer capacity modelled as a second extended resource; (b) MultiKueue to a second kind cluster as "cloud burst" (licenses don't burst: show the second cluster idle without them); (c) a fake GPU flavor; (d) cost per regression | Each piece has its own `make demo-*` and a short write-up in `docs/` |

### Make targets
`up`, `down`, `images`, `deploy`, `test` (unit), `e2e`, `check` (runs `regress check` invariants), `demo-gated`, `demo-ungated`, `demo-tapeout`, `demo-chaos`, `demo-desk`, `demo-night`, `dashboard` (port-forwards Grafana and prints the URL).

---

## 11. Testing

- **Unit:** classifier table, retry backoff and budget, lognormal runtime sampler, license server TTL and idempotent check-in, the aggregator's counting from an event sequence (including duplicate and out-of-order events), the quota adjuster's maths.
- **Store:** run against a real Postgres (testcontainers or the kind one). Prove that the partial unique indexes reject a second active lease for the same job and the same token, and that conditional status updates prevent double transitions.
- **e2e (in kind):** one test per milestone's "done when" line, plus `regress check` after every e2e run. Failures print the regression id and the failing invariant.

---

## 12. `docs/design.md` (written by the agent, kept short)

1. Problem and scale (real vs. local).
2. Entities (the table in section 2) and the external/internal boundary.
3. Hot path and core metric.
4. Invariants: guard vs. loop for each.
5. Feedback loops: pressure → measure → target → act → latency.
6. Tradeoffs, each in the form "Option A gives ___ at the cost of ___; we chose ___ because ___":
   - Kueue vs. a custom Go scheduler vs. LSF/Slurm.
   - One pod per job vs. long-lived workers pulling from a queue (pod startup vs. a 3 s job).
   - Strict priority vs. fair share; preempting running jobs vs. waiting.
   - Polling a stale license snapshot (hint) vs. trusting the checkout (truth).
7. What changes at real scale (1M jobs/night, 2,000 licenses): not creating a Job object per test, batching dispatch, sharding the event store, and filers as the next bottleneck.

---

## 13. Interview story this should support

"EDA infra cost is dominated by licenses, not cores. I built a small regression farm on Kubernetes where licenses are a first-class scheduler resource: Kueue quotas on an extended resource, priority tiers for tape-out vs. nightly, and fair share across teams. Without gating, most jobs burned a pod start just to fail a license checkout and retry. With gating, license utilisation stayed high and turnaround dropped. Desk users outside the system made the license count a hint rather than a guarantee, so a feedback loop adjusts quota from a polled snapshot, and the simulator's own checkout stays the real test. Infra failures are classified and retried, so engineers only see design failures."

Only tell the parts that have actually been built and demoed.
