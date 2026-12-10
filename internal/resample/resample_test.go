package resample

import (
	"math"
	"math/rand/v2"
	"testing"
)

func mustNew(t testing.TB, in, out int) *Resampler {
	t.Helper()
	r, err := New(in, out)
	if err != nil {
		t.Fatalf("New(%d, %d): %v", in, out, err)
	}
	return r
}

func sine(rate, n int, freq, amp float64) []float32 {
	s := make([]float32, n)
	for i := range s {
		s[i] = float32(amp * math.Sin(2*math.Pi*freq*float64(i)/float64(rate)))
	}
	return s
}

// run feeds src in chunks of the given size and flushes.
func run(r *Resampler, src []float32, chunk int) []float32 {
	var out []float32
	for len(src) > 0 {
		n := min(chunk, len(src))
		out = r.Process(out, src[:n])
		src = src[n:]
	}
	return r.Flush(out)
}

func rms(s []float32) float64 {
	sum := 0.0
	for _, v := range s {
		sum += float64(v) * float64(v)
	}
	return math.Sqrt(sum / float64(len(s)))
}

var ratePairs = [][2]int{
	{44100, 48000},
	{96000, 48000},
	{16000, 48000},
	{22050, 48000},
	{48000, 44100},
	{47999, 48000}, // awkward ratio
	{192000, 48000},
}

func TestNewRejectsBadRates(t *testing.T) {
	for _, p := range [][2]int{{0, 48000}, {48000, 0}, {-1, 48000}, {maxRate + 1, 48000}} {
		if _, err := New(p[0], p[1]); err == nil {
			t.Errorf("New(%d, %d): want error", p[0], p[1])
		}
	}
}

func TestPassthrough(t *testing.T) {
	r := mustNew(t, 48000, 48000)
	src := sine(48000, 1000, 440, 0.5)
	out := r.Process(nil, src[:300])
	if len(out) != 300 {
		t.Fatalf("passthrough must not delay: got %d samples, want 300", len(out))
	}
	out = r.Process(out, src[300:])
	out = r.Flush(out)
	if len(out) != len(src) {
		t.Fatalf("got %d samples, want %d", len(out), len(src))
	}
	for i := range src {
		if out[i] != src[i] {
			t.Fatalf("sample %d changed: %v != %v", i, out[i], src[i])
		}
	}
}

func TestOutputLength(t *testing.T) {
	for _, p := range ratePairs {
		for _, n := range []int{0, 1, 7, 1000, 44100} {
			r := mustNew(t, p[0], p[1])
			got := len(run(r, make([]float32, n), 333))
			want := int((int64(n)*int64(p[1]) + int64(p[0]) - 1) / int64(p[0]))
			if got != want {
				t.Errorf("%d->%d, %d samples: got %d outputs, want %d", p[0], p[1], n, got, want)
			}
		}
	}
}

func TestChunkingInvariance(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	src := make([]float32, 20000)
	for i := range src {
		src[i] = rng.Float32()*2 - 1
	}
	for _, p := range ratePairs {
		want := run(mustNew(t, p[0], p[1]), src, len(src))
		for _, chunk := range []int{1, 13, 256, 1024} {
			got := run(mustNew(t, p[0], p[1]), src, chunk)
			if len(got) != len(want) {
				t.Fatalf("%d->%d chunk %d: length %d, want %d", p[0], p[1], chunk, len(got), len(want))
			}
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("%d->%d chunk %d: sample %d differs", p[0], p[1], chunk, i)
				}
			}
		}
	}
}

func TestDCGain(t *testing.T) {
	for _, p := range ratePairs {
		src := make([]float32, 10000)
		for i := range src {
			src[i] = 0.5
		}
		out := run(mustNew(t, p[0], p[1]), src, 512)
		// Skip the edges, where the kernel overlaps the implicit silence.
		edge := len(out) / 10
		for i, v := range out[edge : len(out)-edge] {
			if math.Abs(float64(v)-0.5) > 1e-4 {
				t.Fatalf("%d->%d: sample %d = %v, want 0.5", p[0], p[1], i+edge, v)
			}
		}
	}
}

// TestSineAccuracy checks an in-band tone against the ideal continuous
// signal at each output time. The kernel is symmetric, so there is no delay.
func TestSineAccuracy(t *testing.T) {
	const freq, amp = 1000.0, 0.5
	for _, p := range ratePairs {
		in, out := p[0], p[1]
		n := in / 2
		got := run(mustNew(t, in, out), sine(in, n, freq, amp), 480)
		want := sine(out, len(got), freq, amp)
		edge := len(got) / 10
		maxErr := 0.0
		for i := edge; i < len(got)-edge; i++ {
			maxErr = math.Max(maxErr, math.Abs(float64(got[i]-want[i])))
		}
		if maxErr > 1e-3 { // better than -54 dBFS against a -6 dBFS tone
			t.Errorf("%d->%d: max error %.2g", in, out, maxErr)
		}
	}
}

// TestAntiAliasing checks that downsampling removes content above the new
// Nyquist frequency instead of folding it into the audible band. The tone is
// 1.2x the output Nyquist, so an alias would land at 0.8x it (19.2 kHz for
// 48 kHz output). Pairs like 48000->44100 are not listed: every alias they
// can produce lands above 20 kHz.
func TestAntiAliasing(t *testing.T) {
	for _, tc := range []struct{ in, out int }{{96000, 48000}, {192000, 48000}} {
		freq := 1.2 * float64(tc.out) / 2
		got := run(mustNew(t, tc.in, tc.out), sine(tc.in, tc.in/2, freq, 1), 512)
		edge := len(got) / 10
		level := 20 * math.Log10(rms(got[edge:len(got)-edge])/(1/math.Sqrt2))
		if level > -60 {
			t.Errorf("%d->%d, %.0f Hz: leaked at %.1f dB, want <= -60 dB", tc.in, tc.out, freq, level)
		}
	}
}

func TestResetRestartsStream(t *testing.T) {
	src := sine(44100, 5000, 440, 0.5)
	r := mustNew(t, 44100, 48000)
	first := run(r, src, 1000) // Flush resets
	second := run(r, src, 1000)
	if len(first) != len(second) {
		t.Fatalf("lengths differ after reset: %d vs %d", len(first), len(second))
	}
	for i := range first {
		if first[i] != second[i] {
			t.Fatalf("sample %d differs after reset", i)
		}
	}
}

func TestProcessNoAllocs(t *testing.T) {
	r := mustNew(t, 44100, 48000)
	src := sine(44100, 1024, 440, 0.5)
	dst := make([]float32, 0, 2048)
	for range 4 { // warm up the internal buffer
		dst = r.Process(dst[:0], src)
	}
	allocs := testing.AllocsPerRun(100, func() {
		dst = r.Process(dst[:0], src)
	})
	if allocs != 0 {
		t.Errorf("Process allocated %v times per run", allocs)
	}
}

func BenchmarkProcess44100To48000(b *testing.B) {
	r := mustNew(b, 44100, 48000)
	src := sine(44100, 1024, 440, 0.5) // ~23 ms of audio
	dst := make([]float32, 0, 2048)
	for b.Loop() {
		dst = r.Process(dst[:0], src)
	}
}
