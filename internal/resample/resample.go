// Package resample converts a mono float32 stream from one sample rate to
// another. ptah uses it only when the PipeWire graph is not running at
// 48 kHz, so that everything downstream of internal/pw sees 48 kHz.
//
// The algorithm is band-limited interpolation: a Kaiser-windowed sinc kernel
// sampled into a table of phases, with linear interpolation between adjacent
// phases. The stream position is tracked with exact integer arithmetic, so
// any rate pair works and the output never drifts against the input, no
// matter how long a recording runs.
//
// A Resampler is not safe for concurrent use. When the input rate changes,
// Flush the old Resampler and create a new one.
package resample

import (
	"fmt"
	"math"
)

const (
	// zeroCrossings is the kernel half-width in zero crossings. Higher means
	// a steeper transition band and more work per sample.
	zeroCrossings = 16
	// phases is the number of kernel phases tabulated per input sample.
	phases = 256
	// beta is the Kaiser window shape parameter (about 85 dB stopband).
	beta = 8.6
	// cutoff is the passband edge as a fraction of the lower Nyquist rate,
	// leaving room for the transition band below it.
	cutoff = 0.95
	// maxRate bounds accepted rates; it keeps the kernel table small.
	maxRate = 768000
)

// Resampler converts a stream from one rate to another. Create one with New.
type Resampler struct {
	in, out int64 // sample rates

	half  int       // kernel half-width in input samples
	table []float32 // (phases+1) rows of 2*half coefficients

	buf   []float32 // pending input; buf[0] is input sample number start
	start int64
	pos   int64 // integer part of the next output's input position
	frac  int64 // fractional part, in units of 1/out
	total int64 // input samples received so far
}

// New returns a Resampler from inRate to outRate (in Hz).
func New(inRate, outRate int) (*Resampler, error) {
	for _, r := range []int{inRate, outRate} {
		if r <= 0 || r > maxRate {
			return nil, fmt.Errorf("resample: rate %d Hz out of range (1..%d)", r, maxRate)
		}
	}
	r := &Resampler{in: int64(inRate), out: int64(outRate)}
	if r.in != r.out {
		r.buildTable()
	}
	r.Reset()
	return r, nil
}

// buildTable tabulates the kernel. Row p holds the coefficients for an
// output that falls p/phases of the way between two input samples.
func (r *Resampler) buildTable() {
	fc := cutoff * math.Min(1, float64(r.out)/float64(r.in))
	r.half = int(math.Ceil(zeroCrossings / fc))
	width := 2 * r.half
	r.table = make([]float32, (phases+1)*width)
	i0beta := besselI0(beta)

	for p := 0; p <= phases; p++ {
		row := r.table[p*width : (p+1)*width]
		frac := float64(p) / phases
		sum := 0.0
		coef := make([]float64, width)
		for j := range coef {
			// Distance from the output position to input sample j.
			d := frac + float64(r.half-1-j)
			x := d / float64(r.half)
			if x <= -1 || x >= 1 {
				continue
			}
			w := besselI0(beta*math.Sqrt(1-x*x)) / i0beta
			coef[j] = fc * sinc(fc*d) * w
			sum += coef[j]
		}
		// Normalise each phase to unity gain at DC.
		for j, c := range coef {
			row[j] = float32(c / sum)
		}
	}
}

// Reset discards buffered input and restarts the stream at time zero.
func (r *Resampler) Reset() {
	// Start with half samples of silence as history before sample 0.
	if cap(r.buf) < r.half {
		r.buf = make([]float32, r.half, 4*r.half+4096)
	}
	r.buf = r.buf[:r.half]
	clear(r.buf)
	r.start = -int64(r.half)
	r.pos, r.frac, r.total = 0, 0, 0
}

// Process consumes src and appends the output it can produce so far to dst,
// returning the extended slice. Output lags input by about half input
// samples; Flush releases the rest at the end of the stream. Process does
// not allocate once its buffer and dst have grown to the chunk size in use.
func (r *Resampler) Process(dst, src []float32) []float32 {
	if r.in == r.out {
		return append(dst, src...)
	}
	r.buf = append(r.buf, src...)
	r.total += int64(len(src))
	dst = r.produce(dst, r.start+int64(len(r.buf)))
	r.compact()
	return dst
}

// Flush appends the remaining output to dst, treating the input as silent
// after its last sample, and resets the Resampler. In total a stream of n
// input samples yields ceil(n*outRate/inRate) output samples.
func (r *Resampler) Flush(dst []float32) []float32 {
	if r.in != r.out {
		for range r.half {
			r.buf = append(r.buf, 0)
		}
		dst = r.produce(dst, r.start+int64(len(r.buf)))
	}
	r.Reset()
	return dst
}

// produce appends every output whose kernel lies entirely before input
// sample number avail and whose position lies within the real input.
func (r *Resampler) produce(dst []float32, avail int64) []float32 {
	width := 2 * r.half
	h := int64(r.half)
	for r.pos+h < avail && r.pos < r.total {
		// Window of input samples pos-half+1 .. pos+half, oldest first.
		base := r.pos - h + 1 - r.start
		x := r.buf[base : base+int64(width)]

		// Kernel phase, interpolated between two table rows.
		ph := r.frac * phases
		p := ph / r.out
		w := float32(ph%r.out) / float32(r.out)
		c0 := r.table[p*int64(width) : (p+1)*int64(width)]
		c1 := r.table[(p+1)*int64(width) : (p+2)*int64(width)]

		var acc float32
		for j := range x {
			acc += x[j] * (c0[j] + w*(c1[j]-c0[j]))
		}
		dst = append(dst, acc)

		// Advance by in/out input samples, exactly.
		r.frac += r.in
		r.pos += r.frac / r.out
		r.frac %= r.out
	}
	return dst
}

// compact drops input that no future output can reach.
func (r *Resampler) compact() {
	keep := r.pos - int64(r.half) + 1 // oldest sample the next output needs
	if d := keep - r.start; d > 0 {
		if d > int64(len(r.buf)) {
			d = int64(len(r.buf))
		}
		n := copy(r.buf, r.buf[d:])
		r.buf = r.buf[:n]
		r.start += d
	}
}

func sinc(x float64) float64 {
	if x == 0 {
		return 1
	}
	return math.Sin(math.Pi*x) / (math.Pi * x)
}

// besselI0 is the zeroth-order modified Bessel function of the first kind.
func besselI0(x float64) float64 {
	sum, term := 1.0, 1.0
	for k := 1; term > 1e-12*sum; k++ {
		term *= (x / (2 * float64(k))) * (x / (2 * float64(k)))
		sum += term
	}
	return sum
}
