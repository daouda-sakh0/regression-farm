// Package report computes a team's regression report from raw rows.
package report

import (
	"math"
	"sort"
)

type Turnaround struct {
	Tier    string
	Seconds float64
}

type JobCounts struct {
	Total          int `json:"total"`
	Passed         int `json:"passed"`
	FailedDesign   int `json:"failed_design"`
	Flaky          int `json:"flaky"`
	InfraExhausted int `json:"infra_exhausted"`
}

type Data struct {
	Turnarounds             []Turnaround // finished regressions
	Submitted               int
	Jobs                    JobCounts
	Attempts, InfraAttempts int
}

type Dist struct {
	P50   float64 `json:"p50"`
	P95   float64 `json:"p95"`
	Count int     `json:"count"`
}

type Report struct {
	Regressions struct {
		Submitted int `json:"submitted"`
		Finished  int `json:"finished"`
	} `json:"regressions"`
	Turnaround struct {
		Dist
		ByTier map[string]Dist `json:"by_tier"`
	} `json:"turnaround_seconds"`
	Jobs           JobCounts `json:"jobs"`
	PassRate       float64   `json:"pass_rate"`
	Attempts       int       `json:"attempts"`
	InfraAttempts  int       `json:"infra_attempts"`
	InfraRetryRate float64   `json:"infra_retry_rate"`
}

// Percentile is the nearest-rank percentile: the smallest value with at least p% of the
// values at or below it. It does not modify xs.
func Percentile(xs []float64, p float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	i := int(math.Ceil(p/100*float64(len(s)))) - 1
	if i < 0 {
		i = 0
	}
	if i >= len(s) {
		i = len(s) - 1
	}
	return s[i]
}

func dist(xs []float64) Dist {
	return Dist{P50: Percentile(xs, 50), P95: Percentile(xs, 95), Count: len(xs)}
}

// Summarize turns raw rows into the report. Pass rate leaves infra-exhausted jobs out (they
// say nothing about the design); the infra retry rate is the share of finished attempts
// that failed for an infra cause.
func Summarize(d Data) Report {
	var r Report
	r.Regressions.Submitted, r.Regressions.Finished = d.Submitted, len(d.Turnarounds)
	var all []float64
	byTier := map[string][]float64{}
	for _, t := range d.Turnarounds {
		all = append(all, t.Seconds)
		byTier[t.Tier] = append(byTier[t.Tier], t.Seconds)
	}
	r.Turnaround.Dist = dist(all)
	r.Turnaround.ByTier = map[string]Dist{}
	for tier, xs := range byTier {
		r.Turnaround.ByTier[tier] = dist(xs)
	}
	r.Jobs = d.Jobs
	if n := d.Jobs.Passed + d.Jobs.FailedDesign + d.Jobs.Flaky; n > 0 {
		r.PassRate = float64(d.Jobs.Passed) / float64(n)
	}
	r.Attempts, r.InfraAttempts = d.Attempts, d.InfraAttempts
	if d.Attempts > 0 {
		r.InfraRetryRate = float64(d.InfraAttempts) / float64(d.Attempts)
	}
	return r
}
