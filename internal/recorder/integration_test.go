//go:build integration

// End-to-end through real PipeWire on throwaway null sinks (pinned by name,
// so the user's default devices are never touched or recorded) into a real
// Opus file. Run with: make test-integration

package recorder_test

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/mdallastella/ptah/internal/pw"
	"github.com/mdallastella/ptah/internal/recorder"
	"github.com/mdallastella/ptah/internal/sndfile"
)

func nullSink(t *testing.T, name, positions string) {
	t.Helper()
	spec := fmt.Sprintf("{ factory.name=support.null-audio-sink node.name=%s media.class=Audio/Sink audio.position=[%s] object.linger=true }", name, positions)
	if out, err := exec.Command("pw-cli", "create-node", "adapter", spec).CombinedOutput(); err != nil {
		t.Fatalf("pw-cli: %v\n%s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("pw-cli", "destroy", name).Run() })
}

func playTone(t *testing.T, target string, freq float64) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tone.wav")
	w, err := sndfile.Create(path, sndfile.Options{})
	if err != nil {
		t.Fatal(err)
	}
	s := make([]float32, 10*48000)
	for i := range s {
		s[i] = float32(0.3 * math.Sin(2*math.Pi*freq*float64(i)/48000))
	}
	if err := w.Write(s); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, "pw-cat", "--playback", "--target", target, path)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })
}

func goertzel(s []float32, freq float64) float64 {
	k := 2 * math.Cos(2*math.Pi*freq/48000)
	var s1, s2 float64
	for _, x := range s {
		s0 := float64(x) + k*s1 - s2
		s2, s1 = s1, s0
	}
	return (s1*s1 + s2*s2 - k*s1*s2) / float64(len(s)*len(s))
}

func TestRecordToOpus(t *testing.T) {
	id := fmt.Sprintf("%d", os.Getpid())
	sink, mic := "ptah-rec-it-sink-"+id, "ptah-rec-it-mic-"+id
	nullSink(t, sink, "FL FR")
	nullSink(t, mic, "MONO") // stand-in microphone, see internal/pw tests

	c, err := pw.Start(pw.Config{Sink: sink, Source: mic})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	deadline := time.Now().Add(5 * time.Second)
	for st := c.Status(); !st.MicLinked || !st.SystemLinked; st = c.Status() {
		if time.Now().After(deadline) {
			t.Fatal("devices never linked")
		}
		time.Sleep(20 * time.Millisecond)
	}
	playTone(t, sink, 440)
	playTone(t, mic, 1000)
	time.Sleep(300 * time.Millisecond)

	path := filepath.Join(t.TempDir(), "call.opus")
	enc, err := sndfile.Create(path, sndfile.Options{})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := recorder.New(c, enc, recorder.Config{MaxFrames: 2 * recorder.Rate})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := rec.Run(ctx); err != nil {
		t.Fatal(err)
	}

	got, info, err := sndfile.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Channels != 1 || info.Rate != 48000 {
		t.Fatalf("file is %+v, want mono 48 kHz", info)
	}
	if d := info.Frames - 2*48000; d < -960 || d > 960 {
		t.Errorf("file has %d frames, want about %d", info.Frames, 2*48000)
	}
	mid := got[len(got)/4 : 3*len(got)/4]
	noise := goertzel(mid, 700) + 1e-20
	for _, f := range []float64{440, 1000} {
		if db := 10 * math.Log10(goertzel(mid, f)/noise); db < 30 {
			t.Errorf("%.0f Hz only %.1f dB above the 700 Hz floor: missing from the mix", f, db)
		}
	}
}
