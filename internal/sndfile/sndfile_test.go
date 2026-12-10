package sndfile

import (
	"errors"
	"io/fs"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
)

const rate = 48000

func sine(n int, freq, amp float64) []float32 {
	s := make([]float32, n)
	for i := range s {
		s[i] = float32(amp * math.Sin(2*math.Pi*freq*float64(i)/rate))
	}
	return s
}

func rms(s []float32) float64 {
	sum := 0.0
	for _, v := range s {
		sum += float64(v) * float64(v)
	}
	return math.Sqrt(sum / float64(len(s)))
}

// writeFile writes samples to dir/name in chunks of one PipeWire-sized cycle.
func writeFile(t *testing.T, path string, opt Options, samples []float32) {
	t.Helper()
	w, err := Create(path, opt)
	if err != nil {
		t.Fatal(err)
	}
	for len(samples) > 0 {
		n := min(1024, len(samples))
		if err := w.Write(samples[:n]); err != nil {
			t.Fatal(err)
		}
		samples = samples[n:]
	}
	if err := w.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestFormatFromPath(t *testing.T) {
	for path, want := range map[string]Format{
		"a.opus": Opus, "b.FLAC": FLAC, "/x/c.wav": WAV,
	} {
		if got, err := FormatFromPath(path); err != nil || got != want {
			t.Errorf("FormatFromPath(%q) = %v, %v; want %v", path, got, err, want)
		}
	}
	for _, path := range []string{"a.mp3", "a.ogg", "noext"} {
		if _, err := FormatFromPath(path); err == nil {
			t.Errorf("FormatFromPath(%q): want error", path)
		}
	}
}

func TestOpusLevelRoundTrip(t *testing.T) {
	// Mirror libsndfile's (int) truncation for every accepted bitrate.
	for b := MinBitrate; b <= MaxBitrate; b++ {
		got := int((1-opusLevel(b))*250000 + 6000)
		if got != b {
			t.Fatalf("bitrate %d maps back to %d", b, got)
		}
	}
}

// TestLosslessRoundTrip checks that FLAC and WAV store 16-bit PCM exactly.
func TestLosslessRoundTrip(t *testing.T) {
	src := sine(rate, 440, 0.5)
	for _, ext := range []string{".flac", ".wav"} {
		t.Run(ext, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rec"+ext)
			writeFile(t, path, Options{}, src)
			got, info, err := Read(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Rate != rate || info.Channels != 1 || info.Frames != len(src) {
				t.Fatalf("info = %+v, want %d Hz mono, %d frames", info, rate, len(src))
			}
			for i := range src {
				if math.Abs(float64(got[i]-src[i])) > 1.0/32768 {
					t.Fatalf("sample %d: %v, want %v", i, got[i], src[i])
				}
			}
		})
	}
}

// TestFullScaleClips checks that ±1.0 and beyond clip instead of wrapping.
func TestFullScaleClips(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clip.wav")
	writeFile(t, path, Options{}, []float32{1, -1, 1.5, -1.5})
	got, _, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []float32{1, -1, 1, -1} {
		if math.Abs(float64(got[i]-want)) > 1.0/16384 {
			t.Errorf("sample %d: %v, want about %v", i, got[i], want)
		}
	}
}

func TestOpusRoundTrip(t *testing.T) {
	src := sine(2*rate, 1000, 0.5)
	path := filepath.Join(t.TempDir(), "rec.opus")
	writeFile(t, path, Options{}, src)
	got, info, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Rate != rate || info.Channels != 1 {
		t.Fatalf("info = %+v, want %d Hz mono", info, rate)
	}
	if d := info.Frames - len(src); d < -960 || d > 960 { // within one 20 ms frame
		t.Errorf("decoded %d frames, wrote %d", info.Frames, len(src))
	}
	// Compare the middle second: level within 1 dB and the waveform aligned.
	a, b := src[rate/2:3*rate/2], got[rate/2:3*rate/2]
	if db := 20 * math.Log10(rms(b)/rms(a)); math.Abs(db) > 1 {
		t.Errorf("level changed by %.2f dB", db)
	}
	dot, na, nb := 0.0, 0.0, 0.0
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if c := dot / math.Sqrt(na*nb); c < 0.99 {
		t.Errorf("correlation with source %.3f, want >= 0.99", c)
	}
}

// TestOpusBitrate checks the file size tracks the requested bitrate. Noise
// keeps a VBR encoder near its target.
func TestOpusBitrate(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	src := make([]float32, 10*rate)
	for i := range src {
		src[i] = (rng.Float32()*2 - 1) * 0.3
	}
	for _, bitrate := range []int{16000, 32000, 64000} {
		path := filepath.Join(t.TempDir(), "noise.opus")
		writeFile(t, path, Options{Bitrate: bitrate}, src)
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		got := float64(fi.Size()*8) / 10
		t.Logf("bitrate %d: %.0f bps", bitrate, got)
		if r := got / float64(bitrate); r < 0.75 || r > 1.25 {
			t.Errorf("bitrate %d: file averages %.0f bps", bitrate, got)
		}
	}
}

func TestCreateRefusesExisting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rec.wav")
	if err := os.WriteFile(path, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(path, Options{}); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("got %v, want fs.ErrExist", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "keep me" {
		t.Fatal("existing file was modified")
	}
	writeFile(t, path, Options{Force: true}, sine(100, 440, 0.5))
	if _, info, err := Read(path); err != nil || info.Frames != 100 {
		t.Fatalf("forced overwrite: %+v, %v", info, err)
	}
}

func TestCreateValidation(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]Options{
		"bad.mp3":  {},
		"low.opus": {Bitrate: MinBitrate - 1},
		"hi.opus":  {Bitrate: MaxBitrate + 1},
		"odd.opus": {Rate: 44100}, // Opus does not support 44.1 kHz
	}
	for name, opt := range cases {
		path := filepath.Join(dir, name)
		if w, err := Create(path, opt); err == nil {
			_ = w.Close()
			t.Errorf("Create(%s, %+v): want error", name, opt)
		}
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Create(%s) left a file behind", name)
		}
	}
}

func TestUseAfterClose(t *testing.T) {
	w, err := Create(filepath.Join(t.TempDir(), "rec.flac"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if err := w.Write([]float32{0}); err == nil {
		t.Error("Write after Close: want error")
	}
	if err := w.Sync(); err == nil {
		t.Error("Sync after Close: want error")
	}
}

// TestWAVSurvivesKill checks that, without Close, the WAV header already
// describes everything written, as after a SIGKILL.
func TestWAVSurvivesKill(t *testing.T) {
	path := filepath.Join(t.TempDir(), "killed.wav")
	w, err := Create(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	if err := w.Write(sine(4800, 440, 0.5)); err != nil {
		t.Fatal(err)
	}
	if err := w.Sync(); err != nil {
		t.Fatal(err)
	}
	_, info, err := Read(path) // reads the file as it is on disk
	if err != nil {
		t.Fatal(err)
	}
	if info.Frames != 4800 {
		t.Errorf("header reports %d frames before close, want 4800", info.Frames)
	}
}
