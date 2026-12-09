// Package mix combines the microphone and system-output signals into one
// mono stream.
//
// All inputs and outputs are mono or per-channel float32 samples at the same
// rate (48 kHz everywhere downstream of internal/pw). The package is pure Go,
// allocation-free on the hot path, and keeps no state between calls.
package mix

import (
	"errors"
	"fmt"
	"math"
)

// ErrLength is returned by Mix when the slices it is given differ in length.
var ErrLength = errors.New("mix: input and output lengths differ")

// Mixer applies per-source gain, sums the sources to mono and soft-limits
// the result. The zero value is not usable; create one with New.
type Mixer struct {
	micGain    float32
	systemGain float32
}

// New returns a Mixer with the given gains in decibels; 0 dB leaves a source
// unchanged. Gains must be finite.
func New(micGainDB, systemGainDB float64) (*Mixer, error) {
	mic, err := dbToLinear("mic", micGainDB)
	if err != nil {
		return nil, err
	}
	sys, err := dbToLinear("system", systemGainDB)
	if err != nil {
		return nil, err
	}
	return &Mixer{micGain: mic, systemGain: sys}, nil
}

func dbToLinear(name string, db float64) (float32, error) {
	if math.IsNaN(db) || math.IsInf(db, 0) {
		return 0, fmt.Errorf("mix: %s gain must be finite, got %v", name, db)
	}
	return float32(math.Pow(10, db/20)), nil
}

// Mix writes into dst the limited sum of mic and the mono downmix of
// sysL/sysR. All four slices must have the same length. dst may alias any
// input slice.
func (m *Mixer) Mix(dst, mic, sysL, sysR []float32) error {
	n := len(dst)
	if len(mic) != n || len(sysL) != n || len(sysR) != n {
		return fmt.Errorf("%w: dst=%d mic=%d sysL=%d sysR=%d",
			ErrLength, n, len(mic), len(sysL), len(sysR))
	}
	sysScale := m.systemGain * 0.5 // (L+R)/2 downmix folded into the gain
	for i := range dst {
		dst[i] = Limit(mic[i]*m.micGain + (sysL[i]+sysR[i])*sysScale)
	}
	return nil
}

// Threshold is the level below which Limit passes samples through untouched
// (about -1.9 dBFS).
const Threshold = 0.8

// Limit is a stateless soft limiter. Samples with magnitude up to Threshold
// pass through unchanged; above it the curve bends smoothly (continuous value
// and slope at the knee) towards ±1, never exceeding full scale (very large
// inputs land exactly on ±1 due to float rounding). Being memoryless, it
// cannot pump on speech pauses the way an envelope limiter can.
func Limit(x float32) float32 {
	a := x
	if a < 0 {
		a = -a
	}
	if a <= Threshold {
		return x
	}
	const headroom = 1 - Threshold
	y := Threshold + headroom*float32(math.Tanh(float64((a-Threshold)/headroom)))
	if x < 0 {
		return -y
	}
	return y
}
