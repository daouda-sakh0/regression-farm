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
