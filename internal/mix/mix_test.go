package mix

import (
	"errors"
	"math"
	"testing"
)

func approx(a, b float32) bool { return math.Abs(float64(a-b)) < 1e-6 }

func mustNew(t *testing.T, micDB, sysDB float64) *Mixer {
	t.Helper()
	m, err := New(micDB, sysDB)
	if err != nil {
		t.Fatalf("New(%v, %v): %v", micDB, sysDB, err)
	}
	return m
}

func TestMix(t *testing.T) {
	tests := []struct {
		name         string
		micDB, sysDB float64
		mic, l, r    float32
		want         float32
	}{
		{"silence", 0, 0, 0, 0, 0, 0},
		{"mic only", 0, 0, 0.3, 0, 0, 0.3},
		{"system downmixed", 0, 0, 0, 0.4, 0.2, 0.3},
		{"system out of phase cancels", 0, 0, 0, 0.5, -0.5, 0},
		{"sum below threshold", 0, 0, 0.2, 0.3, 0.3, 0.5},
		{"mic +6 dB", 6, 0, 0.2, 0, 0, 0.2 * float32(math.Pow(10, 6.0/20))},
		{"system -6 dB", 0, -6, 0, 0.4, 0.4, 0.4 * float32(math.Pow(10, -6.0/20))},
		{"sum over threshold is limited", 0, 0, 0.6, 0.6, 0.6, Limit(1.2)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := mustNew(t, tt.micDB, tt.sysDB)
			dst := make([]float32, 1)
			if err := m.Mix(dst, []float32{tt.mic}, []float32{tt.l}, []float32{tt.r}); err != nil {
				t.Fatal(err)
			}
			if !approx(dst[0], tt.want) {
				t.Errorf("got %v, want %v", dst[0], tt.want)
			}
		})
	}
}

func TestMixLengthMismatch(t *testing.T) {
	m := mustNew(t, 0, 0)
	err := m.Mix(make([]float32, 4), make([]float32, 4), make([]float32, 3), make([]float32, 4))
	if !errors.Is(err, ErrLength) {
		t.Fatalf("got %v, want ErrLength", err)
	}
}

func TestMixAliasing(t *testing.T) {
	m := mustNew(t, 0, 0)
	mic := []float32{0.1, 0.2, -0.3}
	l := []float32{0.2, 0.2, 0.2}
	r := []float32{0, 0.2, 0.4}
	if err := m.Mix(mic, mic, l, r); err != nil {
		t.Fatal(err)
	}
	want := []float32{0.2, 0.4, 0}
	for i := range want {
		if !approx(mic[i], want[i]) {
			t.Errorf("sample %d: got %v, want %v", i, mic[i], want[i])
		}
	}
}

func TestMixNoAllocs(t *testing.T) {
	m := mustNew(t, 3, -3)
	buf := make([]float32, 1024)
	allocs := testing.AllocsPerRun(100, func() {
		_ = m.Mix(buf, buf, buf, buf)
	})
	if allocs != 0 {
		t.Errorf("Mix allocated %v times per run", allocs)
	}
}

func TestNewRejectsNonFiniteGain(t *testing.T) {
	for _, db := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if _, err := New(db, 0); err == nil {
			t.Errorf("New(%v, 0): want error", db)
		}
		if _, err := New(0, db); err == nil {
			t.Errorf("New(0, %v): want error", db)
		}
	}
}

func TestLimit(t *testing.T) {
	t.Run("passthrough below threshold", func(t *testing.T) {
		for _, x := range []float32{0, 0.1, -0.5, Threshold, -Threshold} {
			if got := Limit(x); got != x {
				t.Errorf("Limit(%v) = %v, want unchanged", x, got)
			}
		}
	})
	t.Run("bounded", func(t *testing.T) {
		for _, x := range []float32{0.9, 1, 2, 10, 1e6, -1e6} {
			if got := Limit(x); got > 1 || got < -1 {
				t.Errorf("Limit(%v) = %v, want |y| <= 1", x, got)
			}
		}
	})
	t.Run("odd symmetric", func(t *testing.T) {
		for _, x := range []float32{0.3, 0.85, 1.5, 4} {
			if Limit(-x) != -Limit(x) {
				t.Errorf("Limit(-%v) != -Limit(%v)", x, x)
			}
		}
	})
	t.Run("monotonic", func(t *testing.T) {
		prev := Limit(-3)
		for x := float32(-3); x <= 3; x += 0.001 {
			y := Limit(x)
			if y < prev {
				t.Fatalf("not monotonic at %v: %v < %v", x, y, prev)
			}
			prev = y
		}
	})
	t.Run("smooth at knee", func(t *testing.T) {
		const h = 1e-3
		below := (Limit(Threshold) - Limit(Threshold-h)) / h
		above := (Limit(Threshold+h) - Limit(Threshold)) / h
		if math.Abs(float64(below-above)) > 0.01 {
			t.Errorf("slope jumps at knee: %v below, %v above", below, above)
		}
	})
}

func BenchmarkMix(b *testing.B) {
	m, _ := New(0, 0)
	buf := make([]float32, 1024) // ~21 ms at 48 kHz
	for i := range buf {
		buf[i] = float32(i%200)/100 - 1
	}
	dst := make([]float32, len(buf))
	b.ResetTimer()
	for b.Loop() {
		_ = m.Mix(dst, buf, buf, buf)
	}
}
