package main

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

// Clock discipline: instead of stepping the clock every time it drifts past a
// threshold, the client gently speeds the system clock up or slows it down
// (slewing) and learns how fast this machine's clock drifts. That keeps it
// within about a millisecond of the server on a normal network.
//
// The loop is a PI controller (an NTP-style PLL), tuned for critical damping:
//
//	rate = freq + offset/(kp·τ)     applied until the next sample
//	freq += offset/(ki·τ)           the learned drift correction
//
// with kp=2, ki=16 (ki = kp²·4). On the second sample, when no drift is known
// yet, the drift is measured directly (FLL) so the loop starts close.
// Offsets above stepLimit are corrected by stepping instead.

const (
	stepLimit    = 128 * time.Millisecond // bigger offsets are stepped (like ntpd)
	firstStep    = 25 * time.Millisecond  // first sample after start: step if over this
	loopKp       = 2.0
	loopKi       = 16.0
	maxLoopTau   = 1024.0 // seconds; longer gaps restart the frequency measurement
	spikeFactor  = 3.0    // samples with delay > 3× the recent minimum (+2 ms) are skipped
	spikeSlackMs = 2.0
)

// clockRate is the per-OS way to make the system clock run faster or slower.
//
//	setRate(r, tau): run the clock r seconds/second fast (r<0: slow) until the next update in ~tau.
//	currentRate():   the drift correction already in the OS (e.g. from timesyncd), if known.
//	resetRate():     back to the normal rate (used when giving time back to the OS).

type discipline struct {
	driftFile string

	freq     float64 // learned drift correction, s/s
	haveFreq bool
	prevOff  float64
	prevRate float64
	prevAt   time.Time
	havePrev bool
	started  bool
	delays   []float64 // recent round-trip delays (ms), for spike filtering
	lastRate float64
	Status   string // human-readable state, e.g. "slewing, drift −12.3 ppm"

	step    func(time.Duration) error // setClock; replaceable in tests
	slew    func(rate, tau float64) error
	nowFunc func() time.Time
}

func newDiscipline(driftFile string) *discipline {
	d := &discipline{driftFile: driftFile, step: setClock, slew: setRate, nowFunc: time.Now}
	if b, err := os.ReadFile(driftFile); err == nil {
		if v, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64); err == nil && math.Abs(v) <= maxRate*1e6 {
			d.freq, d.haveFreq = v*1e-6, true
		}
	}
	if !d.haveFreq {
		if r, ok := currentRate(); ok && math.Abs(r) <= maxRate {
			d.freq, d.haveFreq = r, true // start from what the OS time service learned
		}
	}
	return d
}

// atLimit: the learned drift is pinned at the most the client may correct,
// so this computer's clock drifts faster than can be held (it will saw-tooth).
func (d *discipline) atLimit() bool { return d.haveFreq && math.Abs(d.freq) >= maxRate*0.999 }

func clamp(v, lim float64) float64 { return math.Max(-lim, math.Min(lim, v)) }

// update feeds one measurement (offset = server − local, delay = round trip).
// It returns what it did: "stepped", "slewing", "skipped" (a delay spike) or "".
func (d *discipline) update(offset, delay time.Duration) (string, error) {
	off := offset.Seconds()
	now := d.nowFunc()

	// big offsets (or the first sample after start, if it's clearly off): step
	if math.Abs(off) > stepLimit.Seconds() || (!d.started && math.Abs(off) > firstStep.Seconds()) {
		if err := d.step(offset); err != nil {
			return "", err
		}
		d.started, d.havePrev = true, false
		d.Status = fmt.Sprintf("stepped %+.1f ms", ms(offset))
		return "stepped", nil
	}
	d.started = true

	// skip samples delayed by a busy network: their offset is unreliable
	dl := float64(delay) / 1e6
	minD := dl
	for _, v := range d.delays {
		minD = math.Min(minD, v)
	}
	d.delays = append(d.delays, dl)
	if len(d.delays) > 8 {
		d.delays = d.delays[1:]
	}
	if len(d.delays) >= 4 && dl > spikeFactor*minD+spikeSlackMs {
		return "skipped", nil
	}

	tau := 64.0
	if d.havePrev {
		tau = now.Sub(d.prevAt).Seconds()
	}
	if tau < 1 {
		tau = 1
	}
	if tau > maxLoopTau { // a long gap (sleep, server down): measure the drift again
		d.havePrev = false
		tau = maxLoopTau
	}

	switch {
	case !d.haveFreq && d.havePrev:
		// FLL start: the drift is how far the offset moved, minus what we applied
		d.freq = clamp((off-d.prevOff)/tau+d.prevRate, maxRate)
		d.haveFreq = true
	case d.haveFreq && d.havePrev:
		d.freq = clamp(d.freq+off/(loopKi*tau), maxRate)
	}
	rate := clamp(d.freq+off/(loopKp*tau), maxRate)
	if err := d.slew(rate, tau); err != nil {
		return "", err
	}
	d.prevOff, d.prevRate, d.prevAt, d.havePrev, d.lastRate = off, rate, now, true, rate
	if d.haveFreq && d.driftFile != "" {
		_ = os.WriteFile(d.driftFile, []byte(fmt.Sprintf("%.3f\n", d.freq*1e6)), 0o644)
	}
	if d.haveFreq {
		d.Status = fmt.Sprintf("slewing, clock drift %+.1f ppm", -d.freq*1e6)
		if d.atLimit() {
			d.Status += " — at the correction limit"
		}
	} else {
		d.Status = "slewing, measuring clock drift"
	}
	return "slewing", nil
}

// rateDirection: offsets o0, o1, o2 (server − clock) measured with the clock
// told to run +probe for d1, then −probe for d2. Running fast makes the
// offset fall, so this is ≈ +1 where the rate setting works as it should and
// ≈ −1 where it works backwards (the clock's own drift cancels out).
func rateDirection(o0, o1, o2, d1, d2 time.Duration, probe float64) float64 {
	g1 := (o1 - o0).Seconds() / d1.Seconds() // how fast the offset moved while told "fast"
	g2 := (o2 - o1).Seconds() / d2.Seconds() // ... while told "slow"
	return -(g1 - g2) / (2 * probe)
}
