package main

import (
	"math"
	"math/rand"
	"path/filepath"
	"testing"
	"time"
)

// simulated clock: drifts by `drift`, corrected by the discipline's slew rate.
func simulate(t *testing.T, drift float64, tauSec int, noise float64, polls int) (worst, steady float64, learned float64) {
	d := newDiscipline(filepath.Join(t.TempDir(), "drift.txt"))
	d.haveFreq, d.freq = false, 0 // ignore whatever the test machine's kernel says
	now := time.Unix(1_700_000_000, 0)
	d.nowFunc = func() time.Time { return now }
	theta := 0.004 // starts 4 ms off (below firstStep, so it slews)
	rate := 0.0
	d.step = func(off time.Duration) error { theta -= off.Seconds(); return nil }
	d.slew = func(r, _ float64) error { rate = r; return nil }
	tau := float64(tauSec)
	for k := 0; k < polls; k++ {
		meas := theta + rand.NormFloat64()*noise
		if _, err := d.update(time.Duration(meas*1e9), 3*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		theta -= (drift + rate) * tau
		now = now.Add(time.Duration(tauSec) * time.Second)
		if k > 0 {
			worst = math.Max(worst, math.Abs(theta))
		}
		if k >= polls-40 {
			steady = math.Max(steady, math.Abs(theta))
		}
	}
	return worst, steady, d.freq
}

func TestDisciplineConverges(t *testing.T) {
	for _, drift := range []float64{-150e-6, -20e-6, 0, 35e-6, 250e-6} {
		for _, tau := range []int{16, 64, 300} {
			worst, steady, f := simulate(t, drift, tau, 0.3e-3, 300)
			t.Logf("drift %+.0f ppm, poll %ds: worst %.2f ms, steady %.3f ms, learned %+.1f ppm", drift*1e6, tau, worst*1e3, steady*1e3, -f*1e6)
			if steady > 2e-3 {
				t.Errorf("drift %v poll %d: steady-state error %.2f ms > 2 ms", drift, tau, steady*1e3)
			}
			if math.Abs(f+drift) > 5e-6 {
				t.Errorf("drift %v poll %d: learned %v ppm", drift, tau, -f*1e6)
			}
		}
	}
}

func TestDisciplineSteps(t *testing.T) {
	d := newDiscipline(filepath.Join(t.TempDir(), "drift.txt"))
	stepped := time.Duration(0)
	d.step = func(off time.Duration) error { stepped = off; return nil }
	d.slew = func(float64, float64) error { return nil }
	if w, _ := d.update(300*time.Millisecond, time.Millisecond); w != "stepped" || stepped != 300*time.Millisecond {
		t.Fatalf("big offset: got %q %v", w, stepped)
	}
	if w, _ := d.update(9*time.Millisecond, time.Millisecond); w != "slewing" {
		t.Fatalf("9 ms after start should slew, got %q", w)
	}
	for i := 0; i < 6; i++ {
		d.update(time.Millisecond, time.Millisecond)
	}
	if w, _ := d.update(time.Millisecond, 50*time.Millisecond); w != "skipped" {
		t.Fatalf("delay spike should be skipped, got %q", w)
	}
}
