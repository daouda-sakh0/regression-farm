package main

import (
	"testing"
	"time"
)

func TestExpandKeyDate(t *testing.T) {
	now := time.Date(2026, 12, 15, 2, 0, 0, 0, time.UTC)
	if got := expandKey("nightly-team-a-{date}", now); got != "nightly-team-a-2026-12-15" {
		t.Fatal(got)
	}
	if got := expandKey("", now); got != "" {
		t.Fatal(got)
	}
}
