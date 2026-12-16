# Design: mini EDA regression farm

## 1. Problem and scale

A chip team runs regressions: thousands of short simulator runs (tests × seeds) per night,
plus ad-hoc runs during the day and an occasional tape-out that must jump the queue. The
simulator needs a **floating license** for the whole run, and licenses (not cores) are the
scarce, expensive resource. Engineers also run the simulator from their desks, from the same
pool, outside any scheduler.

| | real | here (kind on a laptop) |
|---|---|---|
| jobs per night | ~1,000,000 | a few thousand |
| licenses | ~2,000 | 20 (`licensed` POOL_SIZE) |
| job runtime | seconds to hours | lognormal, median 3 s (`fakesim`) |
| teams | dozens | 3, shares 7 / 7 / 6 |
| desk users | hundreds | `deskusers`, 0–8 licenses on a slow wave |

## 2. Entities and the external/internal boundary

**External** (we do not control them; modelled as black boxes):
- `licensed`: FlexLM-style server. Checkout, heartbeat, check-in, `/usage`, TTL reclaim, and
  fault injection (`/admin/faults`: latency, error rate, down).
- `fakesim`: the simulator. Checks out its own license (exit 3 if it can't), heartbeats, and
  fails in the ways real tools do (design failure, flake, OOM, segfault, hang, crash).
  It imports nothing from `internal/`.
- `deskusers`: engineers outside the farm, competing for the same pool.

**Internal:**
- `farmd`: the system of record (Postgres) and every control loop:
  - submission API and event ingestion;
  - dispatcher and reconciler;
  - classifier, retry policy and notifier;
  - aggregator;
  - snapshot poller, quota adjuster, license-health gate and starvation aging;
  - metrics.
- `runner`: the pod entrypoint. It wraps `fakesim`, reports `started`, `license_acquired` and
  `finished`, enforces the timeout, always checks the license back in, and turns SIGTERM
  (preemption) into a clean check-in with no `finished` event.
- Kueue is the scheduler: a license quota on an extended resource, a ClusterQueue per team,
  priority tiers and fair sharing.
- `regress` is the CLI. The nightly CronJobs use it too.

The boundary matters because the farm can never *know* license state. It can only hold a
quota (a hint) and let the simulator's own checkout be the test.

## 3. Hot path and core metric

```
regress submit ─▶ farmd: validate, expand into jobs (pending)
dispatcher (1 s, ≤200 unfinished Kubernetes Jobs per team) ─▶ suspended Kubernetes Job,
    with a queue label and a priority class
Kueue: admit when the team's license quota allows ─▶ pod ─▶ runner ─▶ fakesim: checkout,
    run, check-in
runner ─▶ POST /v1/events  (started, license_acquired, finished)
farmd: classify ─▶ pass | design | infra:* ─▶ retry policy ─▶ terminal or pending(attempt+1)
aggregator (1 s) ─▶ regression_progress ─▶ regress status / failures / report, dashboard
```

**Core metric: regression turnaround** (submission to last job terminal), by tier. It is
watched together with **license utilisation** (ours vs. desk vs. free) and **queue wait**.
Each job pays a pod-startup tax that is easy to forget: dispatch latency (Kueue admission to
runner started) is about 1–2 s against a 3 s median job.

## 4. Invariants: guard vs. loop

Guards protect an invariant at write time. Loops restore it after something breaks.
`regress check` (`GET /v1/check`) evaluates them.

| # | Invariant | Guard (at request time) | Loop (restores after a break) |
|---|---|---|---|
| 1 | One license, one job | Partial unique indexes: one active lease per job, one job per active token | — (the guard makes a violation impossible) |
| 2 | Licenses are always returned | Runner always checks in, including on timeout and SIGTERM | `licensed` TTL reclaim (30 s). The reconciler synthesises `finished` for pods that died silently, which closes the lease. |
| 3 | Gated jobs don't start without a license | Kueue admits only within the license quota | Quota adjuster shrinks quotas as desk use grows. The checkout itself is the final test (exit 3 → `infra:license` → retry). |
| 4 | Infra failures never become design failures | Ordered classifier table; `design` requires exit 1 **and** `TEST FAILED` in the log | The retry policy only retries `infra:*`. `regress check` flags any `failed_design` with an infra cause. |
| 5 | Done means done | `FinishRegressionIfDone` is one conditional UPDATE | The aggregator recomputes `regression_progress` from the event log every second. The check has a 5 s grace for the gap. |
| 6 | Counts add up | Status changes are conditional updates (`WHERE status = $expected`); events are idempotent on `(job, attempt, type)` | The aggregator's fold puts every job in exactly one bucket. The check compares each row with the job count. |

The fold behind invariants 5 and 6 is built to be indifferent to duplicates and to order:
- Each job's state is its event with the highest (attempt, rank).
- An `outcome` event is written in the **same transaction** as the job's terminal or retry
  transition, so the event log and the `jobs` table cannot disagree.

## 5. Feedback loops

| Pressure | Measure | Target | Act | Latency |
|---|---|---|---|---|
| Desk users take licenses | `desk_estimate = in_use − our active leases`, median of 3 snapshots taken every 5 s | Our quota + desk ≤ pool − 1 | Set team license quotas to their share of `pool − 1 − desk` (largest remainder, ratios kept). This is level-triggered against the live ClusterQueue. | ~10–15 s |
| License server slow or down | Error rate of farmd's 1 s probes over the last 20 (a non-200 or >1 s counts as an error) | ≤ 5% | Close the dispatch gate **and** hold all license quotas at 0, so Kueue admits none of the Jobs already queued. Reopen as failures age out of the window. | 1–2 s to pause, ≤5 s to hold, ~20 s to resume |
| Retry storm | Infra failures / finished attempts over 1 min | < 20% | Stretch backoff toward the budget. Above it, new failures go to `infra_exhausted` with cause `retry_budget`. | 1 min window |
| Low-tier starvation | Age of the oldest regression with pending nightly jobs | < `STARVATION_AGE` (10 min) | Raise that regression one tier, once. This affects dispatch order and the priority of newly created Jobs. | 30 s |
| Event-processing backlog | Age of the oldest event after the aggregator's watermark | < 5 s (alert at 30 s) | Each tick recomputes every touched regression. Add batching before adding goroutines. | 1 s ticks |

Measured (M6 e2e):
- Desk use peaked at 8, and team quotas followed it between 11 and 19 in total.
- The farm saw 4 license exits in 805 attempts while desk use moved.
- With `licensed` down for 30 s, quotas went to 0 and pending stayed flat (10 → 10).
- Dispatch resumed on recovery, and no job was charged as a design failure.

**A tension found while testing.** During that 30 s outage, 16 attempts that were already
running failed `infra:license`. Six later failures then hit the retry budget and were given
up as `retry_budget`, which is what the spec asks for. During a *known* outage, though,
holding those failures for retry would be kinder than exhausting them.

## 6. Tradeoffs

**Kueue vs. a custom Go scheduler vs. LSF/Slurm.**
- Kueue gives quota, cohorts with borrowing, fair sharing, priorities and preemption for
  free, and licenses are just another resource. The cost is one Kubernetes Job and one pod
  per test. Its preemption is also priority-based only: "only tape-out may preempt running
  jobs" is not expressible, so critical and development work can preempt nightly too.
- A custom scheduler could pack tests into long-lived workers and express any policy, at the
  cost of re-implementing fair share and preemption.
- LSF/Slurm already model licenses (`rusage`, `lmstat` integration), but that is not the
  stack being demonstrated.
- We chose Kueue because the interesting part is the license feedback, not the scheduler.

**One pod per job vs. long-lived workers pulling from a queue.**
- One pod per job gives isolation, per-job resource limits (so OOM is attributable) and
  trivial retries, at the cost of ~1–2 s pod startup on a ~3 s job.
- That cost shows up as license utilisation of only ~45–75% even with work queued. The
  license is quota-reserved from admission, but checked out only once the simulator starts.
- Workers would amortise startup, at the cost of re-implementing isolation and cleanup.
- We chose pods for clarity. The dashboard's "pod startup tax" panel keeps the cost visible.

**Strict priority vs. fair share; preempting vs. waiting.**
- Strict priority gets tape-out through fastest but starves nightly work. Fair share spreads
  licenses by team but ignores urgency.
- We use both: tiers order work *within* a team, and fair share balances *across* teams.
  Starvation aging bounds the cost to nightly work.
- Preemption (LowerPriority within a ClusterQueue, reclaim Any within the cohort) lets
  tape-out start sooner, at the cost of wasted partial runs. The runner returns the license
  on SIGTERM, so preemption doesn't leak licenses for a TTL.
- Measured (M3): a 30-job tape-out submitted mid-run finished in 24 s while 232 nightly jobs
  were still queued.

**Polling a stale license snapshot (hint) vs. trusting the checkout (truth).**
- The snapshot lets the farm shape demand before it hits the server, at the cost of being
  wrong for 5–15 s.
- The checkout is always right, but it only tells you after you've paid for a pod.
- We use the snapshot only to size quotas and keep the checkout as the test. A lost race
  becomes `infra:license` and a retry, never a design failure.

**Gating at all (measured, M1b, 200 tests).**

| | ungated | gated |
|---|---|---|
| turnaround | 60.2 s | 81.4 s |
| license exits | 18 | 0 |
| wasted pod-seconds | 30 | 0 |

Gating removed every wasted attempt, but it did **not** improve turnaround at this scale:
- Retries absorbed the failed checkouts cheaply.
- Kueue admission adds latency to every job.

The turnaround case for gating needs longer jobs, costlier pod starts, or a retry storm big
enough to trip the budget. Its unconditional benefits here are predictability and not
depending on retries for correctness.

## 7. What changes at real scale

At 1M jobs a night and 2,000 licenses:
- **No Kubernetes Job per test.** A Job per *batch* of tests, or a fixed pool of runner pods
  per team that pull test lists from farmd. The dispatch window already caps unfinished Jobs
  per team at 200, which keeps etcd small, but object churn would still dominate.
- **Batch dispatch and ingestion.** Claim and create in batches. Runners post events in
  batches, or through a log (Kafka/NATS) instead of one HTTP call per event.
- **Shard the event store.** Partition `job_events` by day and regression. The aggregator
  moves from "re-fold the touched regression" to incremental counters with a watermark,
  because re-folding a 50,000-job regression every second does not scale. The report queries
  move to rollups.
- **License telemetry from the server.** Read `lmstat`-style usage per feature and per user
  instead of inferring desk use. Model several license features (simulator, waveform viewer,
  formal), each with its own quota.
- **Filers are the next bottleneck.** Thousands of simulators writing waveforms and logs hit
  NFS metadata limits before CPU. That would become a second gated resource (spec M8a, not
  built).
- **Preemption cost model.** At hour-long jobs, preempting wastes real money. Checkpoint, or
  restrict preemption to tape-out with a custom admission check.
