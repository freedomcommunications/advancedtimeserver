package timesource

import (
	"math"
	"sort"
)

// Choosing the time from several internet servers, the way ntpd and chrony
// do it: every server's answer is an interval offset ± (its distance to the
// true time: half the round trip plus its own root delay and dispersion).
// The truechimers are the servers whose intervals overlap the region that a
// majority of them agree on; the others (falsetickers) are thrown out, so
// one server that is broken or lying can't pull the time off. The time is
// the average of the truechimers, weighted towards the most precise ones.

type candidate struct {
	idx    int     // index in the caller's list
	off    float64 // seconds
	lambda float64 // seconds: how far off this answer could be
}

// selectTrue returns the indexes (into c) of the truechimers, or nil when
// no majority agrees.
func selectTrue(c []candidate) []int {
	n := len(c)
	if n == 0 {
		return nil
	}
	pts := make([]float64, 0, 2*n)
	for _, x := range c {
		pts = append(pts, x.off-x.lambda, x.off+x.lambda)
	}
	sort.Float64s(pts)
	covered := func(p float64) int {
		k := 0
		for _, x := range c {
			if p >= x.off-x.lambda-1e-12 && p <= x.off+x.lambda+1e-12 {
				k++
			}
		}
		return k
	}
	for f := 0; 2*f < n; f++ { // allow f falsetickers while n−f is still a majority
		need := n - f
		lo, hi := math.Inf(1), math.Inf(-1)
		for _, p := range pts {
			if covered(p) >= need {
				lo = math.Min(lo, p)
				hi = math.Max(hi, p)
			}
		}
		if lo > hi {
			continue
		}
		var keep []int
		for i, x := range c {
			if x.off+x.lambda >= lo-1e-12 && x.off-x.lambda <= hi+1e-12 {
				keep = append(keep, i)
			}
		}
		if len(keep)*2 > n {
			return keep
		}
	}
	return nil
}

// combine is the weighted average offset of the chosen candidates
// (weight 1/λ²) and the index (into c) of the most precise one.
func combine(c []candidate, keep []int) (off float64, best int) {
	var sw, so float64
	best = keep[0]
	for _, i := range keep {
		w := 1 / (c[i].lambda * c[i].lambda)
		sw += w
		so += w * c[i].off
		if c[i].lambda < c[best].lambda {
			best = i
		}
	}
	return so / sw, best
}
