//go:build integration

// Integration tests need a running PipeWire (with pw-cli and pw-cat). They
// create their own virtual devices and pin to them by name, so they never
// change or record the user's default devices. Run with: make test-integration

package pw

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mdallastella/ptah/internal/sndfile"
)

// virtualNode creates a null-audio node and removes it when the test ends.
func virtualNode(t *testing.T, name, class, positions string) {
	t.Helper()
	spec := fmt.Sprintf("{ factory.name=support.null-audio-sink node.name=%s node.description=%s media.class=%s audio.position=[%s] object.linger=true }",
		name, name, class, positions)
	if out, err := exec.Command("pw-cli", "create-node", "adapter", spec).CombinedOutput(); err != nil {
		t.Fatalf("pw-cli create-node %s: %v\n%s", name, err, out)
	}
	t.Cleanup(func() { destroyNode(name) })
}

func destroyNode(name string) {
	_ = exec.Command("pw-cli", "destroy", name).Run()
}

// play loops a mono tone into the node called target until the test ends.
func play(t *testing.T, target string, freq float64) {
	t.Helper()
	path := filepath.Join(t.TempDir(), fmt.Sprintf("tone-%.0f.wav", freq))
	w, err := sndfile.Create(path, sndfile.Options{})
	if err != nil {
		t.Fatal(err)
	}
	tone := make([]float32, 10*48000)
	for i := range tone {
		tone[i] = float32(0.5 * math.Sin(2*math.Pi*freq*float64(i)/48000))
	}
	if err := w.Write(tone); err != nil {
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

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// capture reads for d and returns the three channels and the last rate.
func capture(t *testing.T, c *Capture, d time.Duration) (mic, l, r []float32, rate int) {
	t.Helper()
	bm, bl, br := make([]float32, 4096), make([]float32, 4096), make([]float32, 4096)
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		n, rt := c.Read(bm, bl, br)
		if n == 0 {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		rate = rt
		mic, l, r = append(mic, bm[:n]...), append(l, bl[:n]...), append(r, br[:n]...)
	}
	if err := c.Err(); err != nil {
		t.Fatal(err)
	}
	return mic, l, r, rate
}

// power returns the Goertzel power of freq in s, normalised by length.
func power(s []float32, freq float64, rate int) float64 {
	k := 2 * math.Cos(2*math.Pi*freq/float64(rate))
	var s1, s2 float64
	for _, x := range s {
		s0 := float64(x) + k*s1 - s2
		s2, s1 = s1, s0
	}
	return (s1*s1 + s2*s2 - k*s1*s2) / float64(len(s)*len(s))
}

// micStandIn: the "microphone" in these tests is a mono null sink.
// WirePlumber will not route pw-cat's playback stream into a source node,
// but it will into a sink, and a sink's only outputs are monitor-flagged,
// which exercises the same fallback real virtual sources (noise-suppression
// filters) need.

func names() (sink, mic string) {
	id := fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano()%1e6)
	return "ptah-it-sink-" + id, "ptah-it-mic-" + id
}

func TestCaptureRoutesBothSources(t *testing.T) {
	sink, mic := names()
	virtualNode(t, sink, "Audio/Sink", "FL FR")
	virtualNode(t, mic, "Audio/Sink", "MONO") // see micStandIn

	c, err := Start(Config{Sink: sink, Source: mic})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	waitFor(t, "links", func() bool { s := c.Status(); return s.SystemLinked && s.MicLinked })

	play(t, sink, 440)
	play(t, mic, 1000)
	time.Sleep(500 * time.Millisecond)  // let both players start
	capture(t, c, 100*time.Millisecond) // discard the ramp-up
	m, l, r, rate := capture(t, c, 1500*time.Millisecond)

	if rate != 48000 {
		t.Errorf("rate %d, want 48000", rate)
	}
	if len(m) < 48000 {
		t.Fatalf("only %d frames in 1.5 s", len(m))
	}
	ratio := func(s []float32, want, other float64) float64 {
		return 10 * math.Log10(power(s, want, rate)/(power(s, other, rate)+1e-20))
	}
	for name, ch := range map[string][]float32{"system_FL": l, "system_FR": r} {
		if db := ratio(ch, 440, 1000); db < 30 {
			t.Errorf("%s: 440 Hz only %.1f dB above 1 kHz (mic leaking into system?)", name, db)
		}
	}
	if db := ratio(m, 1000, 440); db < 30 {
		t.Errorf("mic: 1 kHz only %.1f dB above 440 Hz (system leaking into mic?)", db)
	}
	if st := c.Status(); st.Dropped != 0 {
		t.Errorf("dropped %d frames", st.Dropped)
	}
}

func TestCaptureRelinksWhenDeviceReturns(t *testing.T) {
	sink, mic := names()
	virtualNode(t, sink, "Audio/Sink", "FL FR")
	virtualNode(t, mic, "Audio/Sink", "MONO") // see micStandIn

	c, err := Start(Config{Sink: sink, Source: mic})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	waitFor(t, "initial links", func() bool { s := c.Status(); return s.SystemLinked && s.MicLinked })

	destroyNode(sink)
	waitFor(t, "system links to drop", func() bool { return !c.Status().SystemLinked })
	if !c.Status().MicLinked {
		t.Error("mic link dropped with the sink")
	}
	// Time keeps running while the sink is gone (silence, not a pause).
	_, l, _, _ := capture(t, c, 300*time.Millisecond)
	if len(l) < 48000/10 {
		t.Errorf("only %d frames in 300 ms without a sink", len(l))
	}

	virtualNode(t, sink, "Audio/Sink", "FL FR")
	waitFor(t, "system links to return", func() bool { return c.Status().SystemLinked })
}

func TestCloseRemovesNode(t *testing.T) {
	c, err := Start(Config{Name: "ptah-it-close"})
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	c.Close() // idempotent
	time.Sleep(200 * time.Millisecond)
	out, _ := exec.Command("pw-cli", "ls", "Node").Output()
	if strings.Contains(string(out), "ptah-it-close") {
		t.Error("filter node still registered after Close")
	}
}
