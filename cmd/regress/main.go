package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

var server string

// expandKey replaces {date} with today's UTC date, so a CronJob that fires twice on the
// same night submits once.
func expandKey(k string, now time.Time) string {
	return strings.ReplaceAll(k, "{date}", now.UTC().Format("2006-01-02"))
}

var idemKey string

func call(method, path string, body any) (map[string]any, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, server+path, rd)
	req.Header.Set("Content-Type", "application/json")
	if method == "POST" && idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode >= 300 {
		return out, fmt.Errorf("%s: %v", resp.Status, out["error"])
	}
	return out, nil
}

func show(o map[string]any) {
	fmt.Printf("total=%v queued=%v running=%v passed=%v failed_design=%v flaky=%v infra_exhausted=%v pass_rate=%.1f%% done=%v turnaround=%.1fs\n",
		o["total"], o["queued"], o["running"], o["passed"], o["failed_design"], o["flaky"], o["infra_exhausted"],
		100*o["pass_rate"].(float64), o["done"], o["turnaround_seconds"])
}

func main() {
	root := &cobra.Command{Use: "regress"}
	root.PersistentFlags().StringVar(&server, "server", envOr("FARMD_URL", "http://localhost:8080"), "farmd URL")

	var team, tier, typ, owner string
	var tests int
	submit := &cobra.Command{Use: "submit", Short: "submit a regression", RunE: func(c *cobra.Command, _ []string) error {
		idemKey = expandKey(idemKey, time.Now())
		o, err := call("POST", "/v1/regressions", map[string]any{"owner": owner, "team": team, "tier": tier, "type": typ, "tests": tests})
		if err != nil {
			return err
		}
		fmt.Println(o["id"])
		return nil
	}}
	submit.Flags().StringVar(&team, "team", "", "team")
	submit.Flags().StringVar(&tier, "tier", "development", "tapeout|critical|development|nightly")
	submit.Flags().StringVar(&typ, "type", "adhoc", "nightly|adhoc")
	submit.Flags().StringVar(&owner, "owner", os.Getenv("USER"), "owner")
	submit.Flags().IntVar(&tests, "tests", 50, "number of tests")
	submit.Flags().StringVar(&idemKey, "idempotency-key", "", "Idempotency-Key header; {date} expands to today's UTC date")

	var watch bool
	status := &cobra.Command{Use: "status <id>", Args: cobra.ExactArgs(1), RunE: func(c *cobra.Command, a []string) error {
		for {
			o, err := call("GET", "/v1/regressions/"+a[0], nil)
			if err != nil {
				return err
			}
			show(o)
			if !watch || o["done"] == true {
				return nil
			}
			time.Sleep(2 * time.Second)
		}
	}}
	status.Flags().BoolVarP(&watch, "watch", "w", false, "poll until done")

	check := &cobra.Command{Use: "check", Short: "verify invariants", RunE: func(c *cobra.Command, _ []string) error {
		o, err := call("GET", "/v1/check", nil)
		if err != nil {
			return err
		}
		if o["ok"] == true {
			fmt.Println("OK: all invariants hold")
			return nil
		}
		for _, v := range o["violations"].([]any) {
			fmt.Println("VIOLATION:", v)
		}
		os.Exit(1)
		return nil
	}}
	failures := &cobra.Command{Use: "failures <id>", Short: "list failing tests with log tails", Args: cobra.ExactArgs(1), RunE: func(c *cobra.Command, a []string) error {
		o, err := call("GET", "/v1/regressions/"+a[0]+"/failures", nil)
		if err != nil {
			return err
		}
		for _, sec := range []struct{ key, title string }{
			{"design", "DESIGN FAILURES (yours to look at)"},
			{"flaky", "FLAKY (failed, then passed on rerun)"},
			{"infra_exhausted", "INFRA EXHAUSTED (not your design: the farm gave up)"},
		} {
			list, _ := o[sec.key].([]any)
			fmt.Printf("== %s: %d\n", sec.title, len(list))
			for _, x := range list {
				f := x.(map[string]any)
				fmt.Printf("-- %v seed=%v attempts=%v cause=%v exit=%v\n", f["test"], f["seed"], f["attempts"], f["cause"], f["exit_code"])
				for _, l := range strings.Split(strings.TrimRight(fmt.Sprint(f["log_tail"]), "\n"), "\n") {
					fmt.Println("   |", l)
				}
			}
		}
		return nil
	}}

	var since string
	reportCmd := &cobra.Command{Use: "report", Short: "team report: turnaround p50/p95, pass and infra retry rates", RunE: func(c *cobra.Command, _ []string) error {
		o, err := call("GET", "/v1/teams/"+team+"/report?since="+since, nil)
		if err != nil {
			return err
		}
		r := o["report"].(map[string]any)
		reg, ta, jobs := r["regressions"].(map[string]any), r["turnaround_seconds"].(map[string]any), r["jobs"].(map[string]any)
		fmt.Printf("team %v since %v\n", o["team"], o["since"])
		fmt.Printf("regressions: submitted=%v finished=%v\n", reg["submitted"], reg["finished"])
		fmt.Printf("turnaround:  p50=%.1fs p95=%.1fs (n=%v)\n", ta["p50"], ta["p95"], ta["count"])
		byTier, _ := ta["by_tier"].(map[string]any)
		var tiers []string
		for k := range byTier {
			tiers = append(tiers, k)
		}
		sort.Strings(tiers)
		for _, k := range tiers {
			d := byTier[k].(map[string]any)
			fmt.Printf("  %-12s p50=%.1fs p95=%.1fs (n=%v)\n", k, d["p50"], d["p95"], d["count"])
		}
		fmt.Printf("jobs: total=%v passed=%v failed_design=%v flaky=%v infra_exhausted=%v\n", jobs["total"], jobs["passed"], jobs["failed_design"], jobs["flaky"], jobs["infra_exhausted"])
		fmt.Printf("pass rate: %.1f%%   infra retry rate: %.1f%% (%v of %v attempts)\n", 100*r["pass_rate"].(float64), 100*r["infra_retry_rate"].(float64), r["infra_attempts"], r["attempts"])
		return nil
	}}
	reportCmd.Flags().StringVar(&team, "team", "", "team")
	reportCmd.Flags().StringVar(&since, "since", "24h", "window: duration (24h) or RFC 3339 time")
	reportCmd.MarkFlagRequired("team")

	root.AddCommand(submit, status, check, failures, reportCmd)
	if err := root.Execute(); err != nil {
		os.Exit(1)
	}
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}
