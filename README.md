# Mini EDA regression farm

Local regression farm on kind (Apple Silicon): licenses, not cores, are the scarce resource.
Spec: `docs/spec.md`. Plan: `docs/superpowers/plans/`.

## Prerequisites
Docker Desktop (>= 8 CPUs, 16 GB RAM), kind, kubectl, helm, go.

## Make targets
`make test` (unit), `make up`, `make down`, `make images`.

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

## Notes
- Docker Desktop memory is currently 3.8 GiB; the spec wants 16 GB. Raise it before the monitoring stack (M7).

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
