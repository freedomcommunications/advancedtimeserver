package timesource

import (
	"math"
	"testing"
)

func cands(offsMs ...float64) []candidate {
	var c []candidate
	for i, o := range offsMs {
		c = append(c, candidate{idx: i, off: o / 1000, lambda: 0.010}) // ±10 ms
	}
	return c
}

func TestSelectRejectsFalseticker(t *testing.T) {
	c := cands(1.0, 2.0, 0.5, 250.0) // one server 250 ms off
	keep := selectTrue(c)
	if len(keep) != 3 {
		t.Fatalf("want 3 truechimers, got %v", keep)
	}
	for _, i := range keep {
		if i == 3 {
			t.Fatal("the falseticker was kept")
		}
	}
	off, _ := combine(c, keep)
	if math.Abs(off*1000-1.1667) > 0.01 {
		t.Fatalf("combined offset %.4f ms", off*1000)
	}
}

func TestSelectNeedsMajority(t *testing.T) {
	if keep := selectTrue(cands(0, 300)); keep != nil {
		t.Fatalf("two servers that disagree: want no choice, got %v", keep)
	}
	if keep := selectTrue(cands(0, 300, 600)); keep != nil {
		t.Fatalf("three that all disagree: want no choice, got %v", keep)
	}
	if keep := selectTrue(cands(5)); len(keep) != 1 {
		t.Fatal("a single server should be used")
	}
	if keep := selectTrue(cands(0, 3, 400, 401, 2)); len(keep) != 3 {
		t.Fatalf("3 of 5 agree: want 3, got %v", keep)
	}
}

func TestCombineWeights(t *testing.T) {
	c := []candidate{{off: 0.000, lambda: 0.001}, {off: 0.004, lambda: 0.010}}
	off, best := combine(c, []int{0, 1})
	if best != 0 || off > 0.0001 {
		t.Fatalf("precise server should dominate: off %.5f best %d", off, best)
	}
}
