package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"regression-farm/internal/aggregate"
	"regression-farm/internal/api"
	"regression-farm/internal/dispatch"
	"regression-farm/internal/license"
	"regression-farm/internal/metrics"
	"regression-farm/internal/notify"
	"regression-farm/internal/quota"
	"regression-farm/internal/reconcile"
	"regression-farm/internal/retry"
	"regression-farm/internal/store"
)

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func envInt(k string, d int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return v
	}
	return d
}

// simEnv turns SIM_FOO=bar in farmd's environment into FOO=bar in every simulator pod.
func simEnv() []corev1.EnvVar {
	var out []corev1.EnvVar
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "SIM_") {
			k, v, _ := strings.Cut(kv[4:], "=")
			out = append(out, corev1.EnvVar{Name: k, Value: v})
		}
	}
	return out
}

func kube() (kubernetes.Interface, dynamic.Interface) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		cfg, err = clientcmd.BuildConfigFromFlags("", os.Getenv("KUBECONFIG"))
	}
	if err != nil {
		log.Fatalf("kube config: %v", err)
	}
	cfg.QPS, cfg.Burst = 100, 200
	k, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		log.Fatal(err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		log.Fatal(err)
	}
	return k, dyn
}

var m = metrics.New()

// every runs f every interval until ctx is done, logging errors and recording each
// completed tick in farm_loop_last_run_timestamp{loop=name}.
func every(ctx context.Context, name string, d time.Duration, f func(context.Context) error) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		if err := f(ctx); err != nil {
			if ctx.Err() == nil {
				log.Printf("%s: %v", name, err)
			}
		} else {
			m.Ran(name)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	pool, err := pgxpool.New(ctx, env("DB_URL", "postgres://farm:farm@postgres.farm-system:5432/farm?sslmode=disable"))
	if err != nil {
		log.Fatal(err)
	}
	st := store.New(pool)
	for i := 0; ; i++ { // Postgres may still be starting
		if err = st.Migrate(ctx); err == nil {
			break
		}
		if i > 30 {
			log.Fatalf("migrate: %v", err)
		}
		time.Sleep(2 * time.Second)
	}
	if n, err := st.BackfillOutcomes(ctx); err != nil {
		log.Fatalf("backfill outcomes: %v", err)
	} else if n > 0 {
		log.Printf("backfilled %d outcome events for jobs finished before outcome events existed", n)
	}
	k, dyn := kube()
	ns := env("JOBS_NAMESPACE", "farm-jobs")
	policy := retry.Policy{MaxAttempts: envInt("MAX_ATTEMPTS", 3), Base: 2 * time.Second, FlakeRerun: env("FLAKE_RERUN", "false") == "true",
		Budget: float64(envInt("RETRY_BUDGET_PCT", 20)) / 100, BudgetMinAttempts: 20}
	srv := api.NewServer(st, policy)
	d := &dispatch.Dispatcher{St: st, K: k, Cfg: dispatch.Config{
		Namespace: ns, Window: envInt("DISPATCH_WINDOW", 200), Teams: strings.Split(env("TEAMS", "team-a,team-b,team-c"), ","),
		RunnerImage: env("RUNNER_IMAGE", "farm/runner:dev"), FarmdURL: env("FARMD_URL", "http://farmd.farm-system:8080"),
		LicenseURL: env("LICENSE_URL", "http://licensed.farm-system:8080"), JobTimeoutSeconds: envInt("JOB_TIMEOUT", 120), ExtraEnv: simEnv(), Ungated: env("GATING", "on") == "off"}}
	srv.M = m
	licURL := env("LICENSE_URL", "http://licensed.farm-system:8080")
	health := license.NewHealth(envInt("LICENSE_HEALTH_WINDOW", 20), float64(envInt("LICENSE_MAX_ERR_PCT", 5))/100)
	d.Gate = health.Healthy
	prober := &license.Prober{URL: licURL, Client: &http.Client{Timeout: 2 * time.Second}, Slow: time.Second}
	go prober.Watch(ctx, health, time.Second)
	poller := &license.Poller{St: st, URL: licURL, Client: &http.Client{Timeout: 3 * time.Second}}
	adj := &quota.Adjuster{Src: st, Dyn: dyn, Headroom: envInt("QUOTA_HEADROOM", 1), Samples: 3,
		Hold: func() bool { return !health.Healthy() }}
	starve := time.Duration(envInt("STARVATION_AGE", 600)) * time.Second
	rec := &reconcile.Reconciler{St: st, K: k, Ing: srv, Namespace: ns, Grace: 10 * time.Second, OrphanAfter: 30 * time.Second, M: m}
	agg := &aggregate.Aggregator{St: st, Lag: 5 * time.Second}

	go every(ctx, "dispatcher", time.Second, d.Tick)
	go every(ctx, "reconciler", 2*time.Second, rec.Tick)
	go every(ctx, "aggregator", time.Second, agg.Tick)
	go every(ctx, "notifier", 2*time.Second, (&notify.Notifier{St: st, WebhookURL: os.Getenv("WEBHOOK_URL")}).Tick)
	go every(ctx, "snapshot_poller", 5*time.Second, poller.Tick)
	if env("QUOTA_ADJUST", "on") == "on" {
		go every(ctx, "quota_adjuster", 5*time.Second, adj.Tick)
	}
	go every(ctx, "aging", 30*time.Second, func(ctx context.Context) error {
		ids, err := st.AgeStarved(ctx, starve)
		for _, id := range ids {
			log.Printf("aging: nightly regression %s pending longer than %v, raised one tier", id, starve)
		}
		return err
	})
	go every(ctx, "metrics_sampler", 5*time.Second, func(ctx context.Context) error {
		g, err := st.Gauges(ctx)
		if err != nil {
			return err
		}
		m.LeasesActive.Set(float64(g.LeasesActive))
		m.Running.Set(float64(g.Running))
		m.RegressionsOpen.Set(float64(g.OpenRegressions))
		m.LicenseTotal.Set(float64(g.PoolTotal))
		m.LicenseInUse.Set(float64(g.InUse))
		for _, tier := range []string{"tapeout", "critical", "development", "nightly"} {
			m.Pending.WithLabelValues(tier).Set(float64(g.Pending[tier]))
			m.OldestPending.WithLabelValues(tier).Set(g.OldestPending[tier])
		}
		m.DeskEstimate.Set(float64(adj.Desk()))
		for team, q := range adj.Applied() {
			m.Quota.WithLabelValues(team).Set(float64(q))
		}
		healthy := 0.0
		if health.Healthy() {
			healthy = 1
		}
		m.LicenseHealthy.Set(healthy)
		m.LicenseErrorRate.Set(health.ErrorRate())
		backlog := 0.0
		if at, ok, err := st.OldestEventSince(ctx, agg.Watermark()); err == nil && ok {
			backlog = time.Since(at).Seconds()
		}
		m.BacklogAge.Set(backlog)
		return nil
	})

	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(m.Reg, promhttp.HandlerOpts{}))
	mux.Handle("/", srv.Handler())
	hs := &http.Server{Addr: ":8080", Handler: mux}
	go func() { <-ctx.Done(); hs.Shutdown(context.Background()) }()
	log.Printf("farmd listening on %s", hs.Addr)
	if err := hs.ListenAndServe(); err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
