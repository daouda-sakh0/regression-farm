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
