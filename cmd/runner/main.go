package main

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

func envDur(k string, d time.Duration) time.Duration {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return time.Duration(v) * time.Second
	}
	return d
}

func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: runner -- <simulator> [args]")
		os.Exit(2)
	}
	attempt, _ := strconv.Atoi(os.Getenv("ATTEMPT"))
	os.Exit(Run(Config{
		FarmdURL: os.Getenv("FARMD_URL"), LicenseURL: os.Getenv("LICENSE_SERVER"),
		JobID: os.Getenv("JOB_ID"), Attempt: attempt, Pod: os.Getenv("POD_NAME"),
		Timeout: envDur("JOB_TIMEOUT", 120*time.Second), KillGrace: 5 * time.Second, RetryWindow: 30 * time.Second, CgroupEvents: "/sys/fs/cgroup/memory.events",
	}, args))
}
