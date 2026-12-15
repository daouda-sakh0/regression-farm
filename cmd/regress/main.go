package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/spf13/cobra"
)

var server string

func call(method, path string, body any) (map[string]any, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, server+path, rd)
	req.Header.Set("Content-Type", "application/json")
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
	root.AddCommand(submit, status, check)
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
