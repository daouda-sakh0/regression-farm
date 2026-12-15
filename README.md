# Mini EDA regression farm

Local regression farm on kind (Apple Silicon): licenses, not cores, are the scarce resource.
Spec: `docs/spec.md`. Plan: `docs/superpowers/plans/`.

## Prerequisites
Docker Desktop (>= 8 CPUs, 16 GB RAM), kind, kubectl, helm, go.

## Quick start
```sh
make up            # kind cluster, Kueue, Postgres, licenses advertised on workers
make images deploy # build linux/arm64 images, kind-load them, deploy licensed + farmd + nightly CronJobs
make test          # unit + store tests (race detector) against the kind Postgres
make e2e           # milestone acceptance scripts (M3, M4, M5, M6)
make check         # invariants via `regress check`
```

## Using the farm
Port-forward farmd (`kubectl -n farm-system port-forward svc/farmd 8080:8080`), then:
```sh
go run ./cmd/regress submit --team team-a --tier development --tests 300   # prints the regression id
go run ./cmd/regress status <id> -w        # live progress (aggregated every second)
go run ./cmd/regress failures <id>         # design failures with log tails; flaky and infra-exhausted listed separately
go run ./cmd/regress report --team team-a --since 24h   # turnaround p50/p95 (overall and per tier), pass rate, infra retry rate
go run ./cmd/regress check                 # invariants
```
Nightly regressions come from the `nightly-team-{a,b,c}` CronJobs (02:00 UTC, 200 tests each),
which submit through the same API with an `Idempotency-Key` of `nightly-<team>-<date>`, so a
double fire submits once. Trigger one by hand with
`kubectl -n farm-system create job --from=cronjob/nightly-team-a nightly-now`.

Desk users (engineers running the simulator outside the farm) are the `deskusers`
Deployment, scaled to 0 by default: `kubectl -n farm-system scale deploy/deskusers --replicas=1`
makes them hold 0..8 licenses on a slow wave. farmd snapshots license usage every 5 s
(`desk_estimate = in_use − our active leases`), takes the median of the last three, and sets
each team ClusterQueue's license quota to its share of `pool − 1 − desk`. If the license server
errors on more than 5% of the last 20 one-second probes, farmd stops dispatching and sets
license quotas to 0 (so Kueue admits nothing already queued) until the window is clean again.
Nightly regressions pending longer than `STARVATION_AGE` (default 600 s) are raised one tier.
`make demo-desk` runs both scenarios with checks.

Fault injection and policy knobs are farmd environment variables, e.g.
`kubectl -n farm-system set env deploy/farmd SIM_OOM_PCT=2 MAX_ATTEMPTS=3 FLAKE_RERUN=true`
(`SIM_*` is passed into every simulator pod without the prefix).

## Pinned versions
| Tool | Version |
|---|---|
| go | 1.23.0 |
| kind | v0.33.0 |
| kubectl | v1.37.4 |
| helm | v4.3.3 |
| Kueue | v0.21.1 (API `kueue.x-k8s.io/v1beta2`; fair sharing = `fairSharing.preemptionStrategies` stanza in the manager config, installed by `scripts/install-kueue.sh`) |
| Postgres | 16 |
| go.mod | go 1.26.0 (required by prometheus client_golang; toolchain auto-downloaded) |
| prometheus client_golang | v1.25.0 |

## Gated vs. ungated demo (measured, 200 tests, 20 licenses, local kind)
`make demo-ungated && make demo-gated` prints a side-by-side summary. Latest result:

| metric | ungated | gated |
|---|---|---|
| turnaround | 60.2 s | 81.4 s |
| attempts run | 219 | 200 |
| license exits (exit 3) | 18 | 0 |
| wasted pod-seconds | 30 | 0 |
| infra_exhausted | 0 | 0 |

**Honest reading:** at this scale gating did *not* improve turnaround. Retries absorbed the 18 failed checkouts cheaply (2 s backoff, jobs are short), while gating adds Kueue admission and pod-startup latency per job. What gating buys here is zero wasted attempts and no dependence on retries for correctness; the turnaround win in the interview story would need longer jobs, costlier pod starts or a retry budget that trips. Ungated pods use light requests (50m CPU) to model plentiful cores.
