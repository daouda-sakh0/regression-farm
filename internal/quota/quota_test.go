package quota

import (
	"reflect"
	"testing"
)

var shares = map[string]int{"team-a": 7, "team-b": 7, "team-c": 6}

func sum(m map[string]int) (s int) {
	for _, v := range m {
		s += v
	}
	return
}

func TestQuotasKeepShareRatiosAndLeaveRoomForDesks(t *testing.T) {
	cases := []struct {
		desk int
		want map[string]int
	}{
		{0, map[string]int{"team-a": 7, "team-b": 6, "team-c": 6}},  // 19 = 20 - headroom 1: 6.65, 6.65, 5.7 -> 6,6,5 + c(.7) + a(tie .65, by name)
		{8, map[string]int{"team-a": 4, "team-b": 4, "team-c": 3}},  // 11
		{3, map[string]int{"team-a": 6, "team-b": 5, "team-c": 5}},  // 16: 5.6, 5.6, 4.8 -> 5,5,4 + c(.8) + a(tie .6, by name)
		{19, map[string]int{"team-a": 0, "team-b": 0, "team-c": 0}}, // nothing left
		{40, map[string]int{"team-a": 0, "team-b": 0, "team-c": 0}}, // estimate above pool: clamp
	}
	for _, c := range cases {
		got := Quotas(20, 1, c.desk, shares)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("desk %d: got %v want %v", c.desk, got, c.want)
		}
	}
	for desk := 0; desk <= 25; desk++ {
		want := 19 - desk
		if want < 0 {
			want = 0
		}
		if s := sum(Quotas(20, 1, desk, shares)); s != want {
			t.Fatalf("desk %d: quotas sum to %d want %d", desk, s, want)
		}
	}
}

func TestQuotasDeterministicOnTies(t *testing.T) {
	a := Quotas(20, 1, 6, shares) // 13: 4.55, 4.55, 3.9 -> 4,4,3 + 2 more; remainders .9 (c) then a tie .55 a/b
	for i := 0; i < 50; i++ {
		if b := Quotas(20, 1, 6, shares); !reflect.DeepEqual(a, b) {
			t.Fatalf("not deterministic: %v vs %v", a, b)
		}
	}
	if !reflect.DeepEqual(a, map[string]int{"team-a": 5, "team-b": 4, "team-c": 4}) {
		t.Fatalf("got %v", a)
	}
}

func TestDeskEstimateIsMedianOfRecentSnapshots(t *testing.T) {
	cases := []struct {
		in   []int
		want int
	}{{nil, 0}, {[]int{5}, 5}, {[]int{1, 9}, 5}, {[]int{0, 8, 7}, 7}, {[]int{3, -2, 3}, 3}}
	for _, c := range cases {
		if got := DeskEstimate(c.in); got != c.want {
			t.Errorf("DeskEstimate(%v) = %d want %d", c.in, got, c.want)
		}
	}
}
