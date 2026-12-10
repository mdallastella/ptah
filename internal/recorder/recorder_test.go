package recorder

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"
)

// segment is a run of frames at one rate with constant channel values.
type segment struct {
	frames      int
	rate        int
	mic, sl, sr float32
}

// fakeSource replays segments in small chunks, like PipeWire cycles.
type fakeSource struct {
	mu    sync.Mutex
	segs  []segment
	cycle int
	err   error // returned by Err once all segments are consumed
}

func (f *fakeSource) Read(mic, l, r []float32) (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.segs) == 0 {
		return 0, 0
	}
	s := &f.segs[0]
	n := min(len(mic), s.frames, f.cycle)
	for i := range n {
		mic[i], l[i], r[i] = s.mic, s.sl, s.sr
	}
	rate := s.rate
	s.frames -= n
	if s.frames == 0 {
		f.segs = f.segs[1:]
	}
	return n, rate
}

func (f *fakeSource) Err() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.segs) == 0 {
		return f.err
	}
	return nil
}

func (f *fakeSource) empty() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.segs) == 0
}

type fakeEncoder struct {
	mu       sync.Mutex
	samples  []float32
	syncs    int
	closed   int
	writeErr error
}

func (e *fakeEncoder) Write(s []float32) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.writeErr != nil {
		return e.writeErr
	}
	e.samples = append(e.samples, s...)
	return nil
}

func (e *fakeEncoder) Sync() error  { e.mu.Lock(); e.syncs++; e.mu.Unlock(); return nil }
func (e *fakeEncoder) Close() error { e.mu.Lock(); e.closed++; e.mu.Unlock(); return nil }

// runUntilDrained runs the recorder and cancels once the source is empty.
func runUntilDrained(t *testing.T, rec *Recorder, src *fakeSource) error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for !src.empty() {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	done := make(chan error, 1)
	go func() { done <- rec.Run(ctx) }()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return")
		return nil
	}
}

func newRec(t *testing.T, src Source, enc Encoder, cfg Config) *Recorder {
	t.Helper()
	cfg.PollInterval = time.Millisecond
	r, err := New(src, enc, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestPassthroughMixes(t *testing.T) {
	src := &fakeSource{cycle: 1024, segs: []segment{{frames: 48000, rate: 48000, mic: 0.2, sl: 0.1, sr: 0.3}}}
	enc := &fakeEncoder{}
	if err := runUntilDrained(t, newRec(t, src, enc, Config{}), src); err != nil {
		t.Fatal(err)
	}
	if len(enc.samples) != 48000 {
		t.Fatalf("wrote %d frames, want 48000", len(enc.samples))
	}
	for i, v := range enc.samples {
		if math.Abs(float64(v)-0.4) > 1e-6 { // 0.2 + (0.1+0.3)/2
			t.Fatalf("frame %d = %v, want 0.4", i, v)
		}
	}
	if enc.closed != 1 {
		t.Errorf("encoder closed %d times, want 1", enc.closed)
	}
}

func TestGainsApply(t *testing.T) {
	src := &fakeSource{cycle: 512, segs: []segment{{frames: 4800, rate: 48000, mic: 0.1, sl: 0.1, sr: 0.1}}}
	enc := &fakeEncoder{}
	if err := runUntilDrained(t, newRec(t, src, enc, Config{MicGainDB: 6, SystemGainDB: -6}), src); err != nil {
		t.Fatal(err)
	}
	want := 0.1*math.Pow(10, 6.0/20) + 0.1*math.Pow(10, -6.0/20)
	if got := float64(enc.samples[100]); math.Abs(got-want) > 1e-5 {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestResamplesToOutputRate(t *testing.T) {
	src := &fakeSource{cycle: 940, segs: []segment{{frames: 44100, rate: 44100, mic: 0.25, sl: 0.25, sr: 0.25}}}
	enc := &fakeEncoder{}
	if err := runUntilDrained(t, newRec(t, src, enc, Config{}), src); err != nil {
		t.Fatal(err)
	}
	if len(enc.samples) != 48000 { // one second either way
		t.Fatalf("wrote %d frames, want 48000", len(enc.samples))
	}
	if v := enc.samples[24000]; math.Abs(float64(v)-0.5) > 1e-3 {
		t.Errorf("mid-stream sample %v, want 0.5", v)
	}
}

// TestRateChange checks a mid-recording rate switch loses no time: half a
// second at each rate gives one second out.
func TestRateChange(t *testing.T) {
	src := &fakeSource{cycle: 1000, segs: []segment{
		{frames: 24000, rate: 48000, mic: 0.1},
		{frames: 22050, rate: 44100, mic: 0.3},
		{frames: 24000, rate: 48000, mic: 0.2},
	}}
	enc := &fakeEncoder{}
	if err := runUntilDrained(t, newRec(t, src, enc, Config{}), src); err != nil {
		t.Fatal(err)
	}
	if len(enc.samples) != 72000 {
		t.Fatalf("wrote %d frames, want 72000", len(enc.samples))
	}
	for _, c := range []struct {
		at   int
		want float64
	}{{12000, 0.1}, {36000, 0.3}, {60000, 0.2}} {
		if v := float64(enc.samples[c.at]); math.Abs(v-c.want) > 1e-3 {
			t.Errorf("frame %d = %v, want %v", c.at, v, c.want)
		}
	}
}

func TestMaxFramesStopsExactly(t *testing.T) {
	for _, rate := range []int{48000, 44100} {
		src := &fakeSource{cycle: 1024, segs: []segment{{frames: 5 * rate, rate: rate, mic: 0.1}}}
		enc := &fakeEncoder{}
		rec := newRec(t, src, enc, Config{MaxFrames: 48000 + 123})
		if err := rec.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(enc.samples) != 48123 {
			t.Errorf("rate %d: wrote %d frames, want 48123", rate, len(enc.samples))
		}
		if enc.closed != 1 {
			t.Errorf("rate %d: encoder not closed", rate)
		}
		if s := rec.Stats(); s.Frames != 48123 || s.Duration() < time.Second {
			t.Errorf("rate %d: stats %+v", rate, s)
		}
	}
}

func TestSourceErrorKeepsRecording(t *testing.T) {
	boom := errors.New("pipewire went away")
	src := &fakeSource{cycle: 1024, err: boom, segs: []segment{{frames: 9600, rate: 48000, mic: 0.1}}}
	enc := &fakeEncoder{}
	err := newRec(t, src, enc, Config{}).Run(context.Background())
	if !errors.Is(err, boom) {
		t.Fatalf("got %v, want wrapped source error", err)
	}
	if len(enc.samples) != 9600 || enc.closed != 1 {
		t.Errorf("wrote %d frames, closed %d; want everything before the error, closed once", len(enc.samples), enc.closed)
	}
}

func TestEncoderErrorStops(t *testing.T) {
	full := errors.New("disk full")
	src := &fakeSource{cycle: 1024, segs: []segment{{frames: 48000, rate: 48000}}}
	enc := &fakeEncoder{writeErr: full}
	err := newRec(t, src, enc, Config{}).Run(context.Background())
	if !errors.Is(err, full) {
		t.Fatalf("got %v, want disk full", err)
	}
	if enc.closed != 1 {
		t.Error("encoder not closed after write error")
	}
}

func TestPeriodicSync(t *testing.T) {
	src := &fakeSource{cycle: 480, segs: []segment{{frames: 48000, rate: 48000}}}
	enc := &fakeEncoder{}
	rec := newRec(t, src, enc, Config{SyncInterval: time.Nanosecond})
	if err := runUntilDrained(t, rec, src); err != nil {
		t.Fatal(err)
	}
	if enc.syncs == 0 {
		t.Error("never synced")
	}
}

func TestStatsPeaksReset(t *testing.T) {
	src := &fakeSource{cycle: 1024, segs: []segment{{frames: 4800, rate: 48000, mic: -0.5, sl: 0.25, sr: -0.75}}}
	enc := &fakeEncoder{}
	rec := newRec(t, src, enc, Config{})
	if err := runUntilDrained(t, rec, src); err != nil {
		t.Fatal(err)
	}
	s := rec.Stats()
	if s.Frames != 4800 || s.MicPeak != 0.5 || s.SysPeak != 0.75 {
		t.Errorf("stats %+v, want 4800 frames, peaks 0.5/0.75", s)
	}
	if s := rec.Stats(); s.MicPeak != 0 || s.SysPeak != 0 || s.Frames != 4800 {
		t.Errorf("after reset: %+v", s)
	}
}

func TestNewRejectsBadGain(t *testing.T) {
	if _, err := New(&fakeSource{}, &fakeEncoder{}, Config{MicGainDB: math.Inf(1)}); err == nil {
		t.Error("want error for infinite gain")
	}
}
