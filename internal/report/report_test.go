package report

import "testing"

func TestPercentileNearestRank(t *testing.T) {
	xs := []float64{5, 1, 4, 2, 3, 6, 7, 8, 9, 10} // unsorted on purpose
	cases := []struct{ p, want float64 }{{50, 5}, {95, 10}, {90, 9}, {10, 1}, {100, 10}, {0, 1}}
	for _, c := range cases {
		if got := Percentile(xs, c.p); got != c.want {
			t.Errorf("p%v = %v want %v", c.p, got, c.want)
		}
	}
	if xs[0] != 5 {
		t.Fatal("Percentile must not reorder its input")
	}
	if Percentile(nil, 50) != 0 {
		t.Fatal("empty input")
	}
	if Percentile([]float64{42}, 95) != 42 {
		t.Fatal("single value")
	}
}

func TestSummarize(t *testing.T) {
	d := Data{
		Turnarounds: []Turnaround{{"nightly", 100}, {"nightly", 300}, {"tapeout", 20}, {"nightly", 200}},
		Submitted:   5,
		Jobs:        JobCounts{Total: 100, Passed: 80, FailedDesign: 10, Flaky: 5, InfraExhausted: 5},
		Attempts:    130, InfraAttempts: 26,
	}
	r := Summarize(d)
	if r.Regressions.Submitted != 5 || r.Regressions.Finished != 4 {
		t.Fatalf("regressions %+v", r.Regressions)
	}
	if r.Turnaround.P50 != 100 || r.Turnaround.P95 != 300 || r.Turnaround.Count != 4 {
		t.Fatalf("turnaround %+v", r.Turnaround)
	}
	if n := r.Turnaround.ByTier["nightly"]; n.P50 != 200 || n.P95 != 300 || n.Count != 3 {
		t.Fatalf("nightly %+v", n)
	}
	if pr := r.PassRate; pr < 0.8421 || pr > 0.8422 { // 80 / 95
		t.Fatalf("pass rate %v", pr)
	}
	if r.InfraRetryRate != 0.2 {
		t.Fatalf("infra retry rate %v", r.InfraRetryRate)
	}
	if z := Summarize(Data{}); z.PassRate != 0 || z.InfraRetryRate != 0 || z.Turnaround.Count != 0 {
		t.Fatalf("empty %+v", z)
	}
}
