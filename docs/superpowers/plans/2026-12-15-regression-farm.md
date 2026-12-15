# Mini EDA Regression Farm Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build a working local regression farm (Go, kind, Kueue, Postgres) in which simulator licenses are the first-class scarce resource.

**Architecture:** `farmd` (API + background loops) stores state in Postgres and creates suspended Kubernetes Jobs that Kueue admits by tier, fair share and a license quota (extended resource `example.com/vcs-license`). Each pod runs `runner`, which wraps the black-box `fakesim`, which checks licenses out of the fake FlexLM server `licensed`. `deskusers` competes for licenses outside the farm.

**Tech Stack:** Go, client-go, controller-runtime, pgx/v5, prometheus/client_golang, cobra (CLI only), Postgres 16, Kueue, kube-prometheus-stack, kind.

**Spec:** `docs/spec.md` (copy of `regression-farm-agent-plan.md`). The spec's sections 5–9 are authoritative for behaviour, endpoints, schema, invariants and metrics. This plan does not repeat them; each task cites the section.

## Global Constraints

- Go module `regression-farm`; standard library plus only: client-go, controller-runtime, pgx/v5, prometheus/client_golang, cobra (spec §4, §0.5). No broker, mesh or web framework.
- Everything builds for `linux/arm64`; images are loaded with `kind load docker-image`, never pushed.
- `fakesim` must not import anything from `internal/` (spec §2).
- Never skip, disable or weaken a test or invariant to pass a milestone; if blocked, stop and explain (spec §0.4).
- One commit per milestone minimum, message names it (`M2: ...`). Attribution trailer per session instructions.
- Pin tool/chart versions to latest stable at build time and record them in `README.md`. Verify Kueue API version and config field names against current Kueue docs, not this plan.
- Defaults: pool 20, lease TTL 30 s, 3 teams, pod requests `cpu: 250m`, `memory: 128Mi` (limit 256Mi), `example.com/vcs-license: 1`.
- Tests: unit tests next to code (`*_test.go`); store tests against real Postgres (kind's, via port-forward, or a local container).

## Review Focus

- `licensed` checkin of an unknown or already-returned token returns 200 (idempotent), never 5xx. Test in Task 3.
- `licensed` heartbeat on a reclaimed token returns 404 and fakesim exits non-zero without a false "TEST PASSED". Test in Task 4.
- Lognormal runtime sampler never returns values outside 1–60 s, including with median ≤ 0 or huge sigma. Test in Task 4.
- Concurrent checkouts never exceed pool size (race detector on). Test in Task 3.
- `runner` with `farmd` unreachable still exits with the simulator's exit code after the 30 s retry window and still checks the license in (M2).
- Duplicate or out-of-order events never double-count in aggregation (M5).

---

## Prerequisite (blocks M0 execution only)

Docker Desktop is installed but **not running** (`Cannot connect to the Docker daemon`). Before Task 2 the owner must start it with at least 8 CPUs and 16 GB (machine has 10 CPUs, 64 GB). `kind` v0.33.0, `kubectl` v1.37.4, `helm` v4.3.3 and Go 1.23.0 are present. Go 1.23 is older than latest stable; `go.mod` uses whatever `go version` reports, and upgrading is optional.

---

## Milestone M0: Scaffold and cluster

### Task 1: Repo scaffold

**Files:**
- Create: `go.mod`, `Makefile`, `README.md`, `.gitignore`, `docs/design.md` (stub headings from spec §12)
- Create: empty-package placeholders are NOT allowed; create dirs only when a file lands in them.

**Interfaces:** Produces `make test` (`go test -race ./...`), `make images`, `make up`, `make down`.

- [ ] **Step 1:** `cd /Users/daoudasakho/src/eda/regression-farm && git init && go mod init regression-farm`
- [ ] **Step 2:** Write `Makefile` with targets `test`, `up`, `down`, `images` (bodies filled by later tasks; `test` works now) and `.gitignore` (`bin/`, `*.log`).
- [ ] **Step 3:** Write `README.md` with prerequisites and a "Pinned versions" table (filled in Task 2).
- [ ] **Step 4:** `git add -A && git commit -m "M0: repo scaffold"`

### Task 2: kind cluster, Kueue, Postgres, license extended resource

**Files:**
- Create: `deploy/kind/kind-config.yaml` (1 control-plane, 2 workers, `kubeadmConfigPatches` setting kubelet `maxPods: 250`)
- Create: `scripts/advertise-licenses.sh` (PATCH each worker's `status/capacity` with `example.com~1vcs-license: 1000` via `kubectl proxy` + curl `--type json-patch`; re-run safe)
- Create: `deploy/kueue/{resourceflavor,clusterqueues,localqueues,priorityclasses}.yaml`, `deploy/kueue/config-patch.yaml` (fair sharing on)
- Create: `deploy/farm/namespace.yaml` (`farm-jobs`, `farm-system`), `deploy/farm/postgres.yaml` (StatefulSet, Postgres 16, one PVC)
- Modify: `Makefile` (`up`, `down`), `README.md` (pinned versions)

**Interfaces:** Produces ClusterQueues `cq-team-a|b|c` (license nominal 7/7/6, cohort `farm`, borrowing allowed, preemption `withinClusterQueue: LowerPriority`, `reclaimWithinCohort: Any`), LocalQueues `team-a|b|c` in `farm-jobs`, WorkloadPriorityClasses `tapeout=1000 critical=500 development=100 nightly=10`, Service `postgres.farm-system:5432`.

- [ ] **Step 1:** Look up latest stable Kueue release and its docs for ClusterQueue/Cohort/fair-sharing config. Record versions in README.
- [ ] **Step 2:** Write the files above. ClusterQueue `resourceGroups` cover `cpu`, `memory`, `example.com/vcs-license`.
- [ ] **Step 3:** `make up` = `kind create cluster --config ...`, `scripts/advertise-licenses.sh`, `kubectl apply` Kueue release manifest, wait for controller, apply `deploy/kueue`, apply Postgres.
- [ ] **Step 4: Verify.** `kubectl get clusterqueues` lists three queues; `kubectl get nodes -o jsonpath` shows `example.com/vcs-license` capacity 1000 on both workers; `kubectl -n farm-system get pod postgres-0` Ready.
- [ ] **Step 5:** `make down && make up` once to prove it is repeatable. Commit `M0: kind cluster, Kueue, Postgres`.

---

## Milestone M1: licensed and fakesim

### Task 3: `licensed` license server (spec §5.1)

**Files:**
- Create: `internal/licensesrv/server.go`, `internal/licensesrv/server_test.go`, `cmd/licensed/main.go`

**Interfaces:**
- Produces `type Server struct`, `func New(poolSize int, ttl time.Duration, now func() time.Time) *Server`, `func (s *Server) Handler() http.Handler`, `func (s *Server) Reap()` (reclaims expired tokens; main calls it every 1 s).
- HTTP: `POST /checkout {holder}` → 200 `{token}` | 409 `{error:"no_license"}`; `POST /heartbeat {token}` → 200 | 404; `POST /checkin {token}` → 200 always; `GET /usage` → `{total,in_use}`; `POST /admin/faults {latency_ms,error_rate,down}`; `GET /metrics` (`licensed_in_use`, `licensed_checkouts_total{result}`, `licensed_reclaimed_total`).

- [ ] **Step 1: Failing tests** (table-driven, injected clock): pool exhaustion gives 409 on call 21; checkin frees a slot; double checkin and unknown-token checkin return 200 and don't free a second slot; heartbeat keeps a token alive past TTL; no heartbeat → `Reap()` reclaims after TTL and `licensed_reclaimed_total` increments; heartbeat on reclaimed token → 404; `down=true` → 503 on all but `/admin/faults`; 200 goroutines racing for 20 licenses yield exactly 20 successes (`-race`).
- [ ] **Step 2:** `go test -race ./internal/licensesrv/...` → FAIL (undefined).
- [ ] **Step 3:** Implement with a mutex-guarded `map[token]lastBeat`, tokens from `crypto/rand` hex.
- [ ] **Step 4:** Tests PASS. Commit `M1: licensed server`.

### Task 4: `fakesim` (spec §5.2)

**Files:**
- Create: `cmd/fakesim/main.go`, `cmd/fakesim/sim.go`, `cmd/fakesim/sim_test.go` (stdlib only; no `internal/` imports, own tiny HTTP client)

**Interfaces:**
- Produces `func sampleRuntime(r *rand.Rand, median, lo, hi time.Duration) time.Duration` (lognormal, sigma 0.8, clipped), `func outcome(test string, seed int64, designPct, flakyPct int, r *rand.Rand) (fail bool)` (FNV hash of `test:seed`; `hash%100 < designPct` ⇒ always fail; next `flakyPct` band ⇒ 50% fail).
- Flags `--test --seed --license-server`; env `RUNTIME_MEDIAN DESIGN_FAIL_PCT FLAKY_PCT CRASH_PCT OOM_PCT HANG_PCT TOOL_CRASH_PCT WORKDIR`. Stdout lines and exit codes exactly as spec §5.2 (3 = no license, 1 = failed, 139 = tool crash).

- [ ] **Step 1: Failing tests:** sampler stays within [1 s, 60 s] over 10,000 draws incl. median 0; design failure deterministic across 100 calls for same (test, seed); design-fail rate over 10,000 tests within 3% ± 1%; flaky band yields both outcomes across 200 draws.
- [ ] **Step 2:** Run → FAIL. **Step 3:** Implement, including heartbeat goroutine every 5 s, exit non-zero on heartbeat 404 (license reclaimed), and fault knobs (`CRASH_PCT` = `syscall.Kill(self, SIGKILL)` without checkin; `OOM_PCT` = allocate and touch memory until killed; `HANG_PCT` = `select{}`).
- [ ] **Step 4:** Tests PASS.
- [ ] **Step 5:** Dockerfile (multi-stage, `GOARCH=arm64`) at `deploy/docker/Dockerfile` taking `ARG CMD`; `make images` builds `farm/licensed`, `farm/fakesim`, and loads them into kind.
- [ ] **Step 6: Acceptance (spec M1).** Deploy `licensed` (`deploy/farm/licensed.yaml`). Run a one-off pod `kubectl run sim --image=farm/fakesim --restart=Never -- --test t1 --seed 1 --license-server http://licensed.farm-system:8080`; logs show CHECKOUT then PASSED/FAILED, `/usage` returns to 0. Re-run with `CRASH_PCT=100`; `/usage` shows 1 leaked, then 0 after TTL + 5 s.
- [ ] **Step 7:** Commit `M1: fakesim, images, leak/reclaim demo`.

---

## Milestones M2–M8 (outline; each gets a detailed plan when the previous passes)

Detailed tasks are written just before each milestone because Kueue/controller-runtime API details and earlier design discoveries will shape them. Each milestone's plan follows the same TDD task format and ends at the spec §10 "done when" line.

| M | Task groups (in order) | Key tests / acceptance |
|---|---|---|
| **M2** | migrations + `store` (conditional updates, partial unique indexes); API handlers + idempotency key; event ingestion; `runner`; dispatcher (suspended Jobs, window); job reconciler; `regress submit/status`; `regress check` invariants 1, 5, 6 | Store tests prove second active lease per job/token is rejected and double status transition loses; `regress submit --team team-a --tier development --tests 50` completes with correct counts |
| **M3** | Kueue wiring: pod resources, queue/priority labels, preemption config for tapeout only; sampling script that records running-with-license over time | 300 jobs never exceed 20 concurrent; tapeout submitted mid-run overtakes nightly; two busy teams converge to shares |
| **M1b** | `GATING=off` flag + unlimited ClusterQueue; `make demo-ungated` / `demo-gated` with side-by-side summary | Ungated shows `no_license` exits, retries, wasted pod-seconds |
| **M4** | classifier (table test per row), retryer (backoff, budget, FLAKE_RERUN), notifier; fault-injection e2e | Every injected fault classified `infra:*` and retried; design failures never retried; invariants 2, 4 |
| **M5** | aggregator (duplicate/out-of-order tests), `regress failures/report`, nightly CronJob | Live progress, failure log tails, p50/p95 report |
| **M6** | `deskusers`, snapshot poller, quota adjuster (maths unit-tested), license-health pause loop, starvation aging | Quotas track desk usage; `down` pauses/resumes dispatcher; nothing mis-charged as design failure |
| **M7** | metrics (spec §9), Grafana dashboard JSON, alert rules, `make demo-night` | Dashboard tells the story |
| **M8** | stretch: filer, MultiKueue, GPU flavor, cost | Only if requested |

`docs/design.md` is written incrementally: stub in Task 1, filled with the guard/loop table and tradeoffs as M3, M4 and M6 land, finalised after M7.

---

## Self-Review

- **Spec coverage:** M0/M1 tasks cover spec §5.1, §5.2, §6 (queues, priorities, extended resource), Postgres. M2–M8 are mapped in the outline to every remaining spec section (§5.3–5.5, §7, §8, §9). Invariants 1–6 each have an owning milestone.
- **Placeholders:** Detailed code for M2+ is deliberately deferred and labelled; M0/M1 steps contain exact files, signatures and test cases. Task 2 YAML contents are not inlined because field names must come from current Kueue docs (spec §0.7).
- **Type consistency:** `licensesrv.Server` API is consumed only by `cmd/licensed`; `fakesim` talks to it over HTTP only.
