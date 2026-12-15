package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mdallastella/ptah/internal/pw"
	"github.com/mdallastella/ptah/internal/recorder"
)

func TestParseBitrate(t *testing.T) {
	good := []struct {
		in   string
		want int
	}{
		{"32k", 32000}, {"24K", 24000}, {"64000", 64000},
		{" 6k ", 6000}, // surrounding spaces are trimmed
		{"0.256m", 256000}, {"12.5k", 12500},
	}
	for _, c := range good {
		if got, err := parseBitrate(c.in); err != nil || got != c.want {
			t.Errorf("parseBitrate(%q) = %d, %v; want %d", c.in, got, err, c.want)
		}
	}
	for _, in := range []string{"", "abc", "5k", "257k", "-32k", "32kb"} {
		if _, err := parseBitrate(in); err == nil {
			t.Errorf("parseBitrate(%q): want error", in)
		}
	}
}

func TestFormatDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0:                                     "00:00:00",
		59*time.Second + 999*time.Millisecond: "00:00:59",
		time.Hour + 2*time.Minute + 3*time.Second: "01:02:03",
		25 * time.Hour: "25:00:00",
	} {
		if got := formatDuration(d); got != want {
			t.Errorf("formatDuration(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestBar(t *testing.T) {
	width := func(s string) int { return len([]rune(s)) }
	cases := map[string]struct {
		peak   float32
		linked bool
		want   string
	}{
		"silence":        {0, true, "▕" + strings.Repeat(" ", barWidth) + "▏"},
		"below -60 dBFS": {0.0005, true, "▕" + strings.Repeat(" ", barWidth) + "▏"},
		"full scale":     {1, true, "▕" + strings.Repeat("█", barWidth) + "▏"},
		"over full":      {3, true, "▕" + strings.Repeat("█", barWidth) + "▏"},
		"-30 dBFS half":  {0.0316228, true, "▕█████" + strings.Repeat(" ", barWidth-5) + "▏"},
		"unlinked":       {1, false, "▕" + strings.Repeat("-", barWidth) + "▏"},
	}
	for name, c := range cases {
		got := bar(c.peak, c.linked)
		if got != c.want {
			t.Errorf("%s: bar(%v) = %q, want %q", name, c.peak, got, c.want)
		}
		if width(got) != barWidth+2 {
			t.Errorf("%s: width %d, want %d", name, width(got), barWidth+2)
		}
	}
}

func TestMeterLineWarnings(t *testing.T) {
	ok := meterLine(recorder.Stats{Frames: 48000 * 75}, pw.Status{MicLinked: true, SystemLinked: true}, "call.opus")
	if !strings.HasPrefix(ok, "● 00:01:15") || !strings.HasSuffix(ok, "→ call.opus") || strings.Contains(ok, "⚠") {
		t.Errorf("healthy line: %q", ok)
	}
	bad := meterLine(recorder.Stats{}, pw.Status{Dropped: 24000}, "x.wav")
	for _, want := range []string{"no microphone", "no output device", "dropped 00:00:00"} {
		if !strings.Contains(bad, want) {
			t.Errorf("line %q lacks %q", bad, want)
		}
	}
}

// TestRecordRejectsBadInput checks validation that must happen before
// PipeWire is contacted or any file is created.
func TestRecordRejectsBadInput(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	existing := filepath.Join(dir, "taken.opus")
	if err := os.WriteFile(existing, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldPart := filepath.Join(dir, "set-002.opus")
	if err := os.WriteFile(oldPart, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := map[string][]string{
		"unsupported extension":    {"record", "out.mp3"},
		"bad bitrate":              {"record", "out.opus", "--bitrate", "1k"},
		"bitrate on lossless":      {"record", "out.flac", "--bitrate", "64k"},
		"negative duration":        {"record", "out.opus", "--duration", "-1s"},
		"existing file":            {"record", "taken.opus"},
		"description and output":   {"record", "out.opus", "--description", "standup"},
		"symbols-only description": {"record", "--description", "?!"},
		"empty description":        {"record", "--description", ""},
		"two outputs":              {"record", "a.opus", "b.opus"},
		"negative split":           {"record", "out.opus", "-t", "-1m"},
		"sub-second split":         {"record", "out.opus", "--split", "10ms"},
		"existing later part":      {"record", "set.opus", "-t", "1m"},
		// --force must not delete old parts when another flag is invalid.
		"force with bad flag": {"record", "set.opus", "-t", "1m", "--force", "--bitrate", "1k"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			cmd := newRootCmd()
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs(args)
			if err := cmd.Execute(); err == nil {
				t.Fatalf("ptah %v: want error", args)
			}
			if strings.Contains(out.String(), "recording to") {
				t.Errorf("started recording despite invalid input: %s", out.String())
			}
		})
	}
	for _, f := range []string{existing, oldPart} {
		if b, _ := os.ReadFile(f); string(b) != "keep" {
			t.Errorf("%s was modified", f)
		}
	}
	for _, name := range []string{"out.mp3", "out.opus", "out.flac", "a.opus", "out-001.opus", "set-001.opus"} {
		if _, err := os.Stat(name); err == nil {
			t.Errorf("%s was created", name)
		}
	}
}
