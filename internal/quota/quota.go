// Package quota turns the desk-usage estimate into per-team Kueue license quotas.
package quota

import "sort"

// Quotas splits what the farm may use, pool − headroom − desk (never below 0), across teams
// in proportion to their shares, by largest remainder so the parts sum exactly. Ties in
// remainder go to the team whose name sorts first, so the result is deterministic.
func Quotas(pool, headroom, desk int, shares map[string]int) map[string]int {
	avail := pool - headroom - desk
	if avail < 0 {
		avail = 0
	}
	teams := make([]string, 0, len(shares))
	total := 0
	for t, s := range shares {
		teams = append(teams, t)
		total += s
	}
	sort.Strings(teams)
	out := map[string]int{}
	rem := map[string]int{} // remainder numerators, over total
	given := 0
	for _, t := range teams {
		if total == 0 {
			out[t] = 0
			continue
		}
		out[t] = avail * shares[t] / total
		rem[t] = avail * shares[t] % total
		given += out[t]
	}
	sort.SliceStable(teams, func(i, j int) bool { return rem[teams[i]] > rem[teams[j]] })
	for i := 0; given < avail && total > 0; i++ {
		out[teams[i%len(teams)]]++
		given++
	}
	return out
}

// DeskEstimate is the median of recent snapshots' desk estimates (negatives clamped to 0).
// in_use − ours is noisy: a lease is recorded just after its checkout and released just
// after its checkin, so single snapshots swing by a license or two either way.
func DeskEstimate(recent []int) int {
	if len(recent) == 0 {
		return 0
	}
	v := make([]int, len(recent))
	for i, x := range recent {
		if x < 0 {
			x = 0
		}
		v[i] = x
	}
	sort.Ints(v)
	n := len(v)
	if n%2 == 1 {
		return v[n/2]
	}
	return (v[n/2-1] + v[n/2] + 1) / 2
}
