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
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"regression-farm/internal/api"
	"regression-farm/internal/dispatch"
	"regression-farm/internal/reconcile"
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

func kube() kubernetes.Interface {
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
	return k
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
	k := kube()
	ns := env("JOBS_NAMESPACE", "farm-jobs")
	srv := api.NewServer(st)
	d := &dispatch.Dispatcher{St: st, K: k, Cfg: dispatch.Config{
		Namespace: ns, Window: envInt("DISPATCH_WINDOW", 200), Teams: strings.Split(env("TEAMS", "team-a,team-b,team-c"), ","),
		RunnerImage: env("RUNNER_IMAGE", "farm/runner:dev"), FarmdURL: env("FARMD_URL", "http://farmd.farm-system:8080"),
		LicenseURL: env("LICENSE_URL", "http://licensed.farm-system:8080")}}
	rec := &reconcile.Reconciler{St: st, K: k, Ing: srv, Namespace: ns, Grace: 10 * time.Second, OrphanAfter: 30 * time.Second}
	go d.Run(ctx, time.Second)
	go rec.Run(ctx, 2*time.Second)

	hs := &http.Server{Addr: ":8080", Handler: srv.Handler()}
	go func() { <-ctx.Done(); hs.Shutdown(context.Background()) }()
	log.Printf("farmd listening on %s", hs.Addr)
	if err := hs.ListenAndServe(); err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
