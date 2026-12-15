package main

import (
	"fmt"
	"io"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/mdallastella/ptah/internal/pw"
	"github.com/mdallastella/ptah/internal/recorder"
)

// meterSource is what the meter polls; *recorder.Recorder and *pw.Capture.
type (
	statsSource  interface{ Stats() recorder.Stats }
	statusSource interface{ Status() pw.Status }
)

// startMeter redraws one status line on w every 250 ms until the returned
// function is called, which also clears the line. name gives the file being
// written; mu serializes the meter with other writers of w.
func startMeter(w io.Writer, mu *sync.Mutex, rec statsSource, capture statusSource, name func() string) func() {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(250 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-done:
				mu.Lock()
				fmt.Fprint(w, "\r\033[K")
				mu.Unlock()
				return
			case <-t.C:
				line := meterLine(rec.Stats(), capture.Status(), name())
				mu.Lock()
				fmt.Fprint(w, "\r\033[K"+line)
				mu.Unlock()
			}
		}
	}()
	return func() {
		close(done)
		wg.Wait()
	}
}

// meterLine renders e.g.
//
//	● 00:12:34  mic ▕█████▌    ▏  sys ▕███       ▏  → call.opus
//
// with warnings appended when a device is missing or frames were dropped.
func meterLine(s recorder.Stats, st pw.Status, name string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "● %s  mic %s  sys %s  → %s",
		formatDuration(s.Duration()), bar(s.MicPeak, st.MicLinked), bar(s.SysPeak, st.SystemLinked), name)
	var warn []string
	if !st.MicLinked {
		warn = append(warn, "no microphone")
	}
	if !st.SystemLinked {
		warn = append(warn, "no output device")
	}
	if st.Dropped > 0 {
		warn = append(warn, fmt.Sprintf("dropped %s", formatDuration(time.Duration(st.Dropped)*time.Second/recorder.Rate)))
	}
	if len(warn) > 0 {
		b.WriteString("  ⚠ " + strings.Join(warn, ", "))
	}
	return b.String()
}

const barWidth = 10

var eighths = []rune(" ▏▎▍▌▋▊▉")

// bar draws a peak level on a -60..0 dBFS scale; an unlinked source shows
// as dashes so silence and "nothing connected" look different.
func bar(peak float32, linked bool) string {
	if !linked {
		return "▕" + strings.Repeat("-", barWidth) + "▏"
	}
	frac := 0.0
	if peak > 0 {
		frac = (20*math.Log10(float64(peak)) + 60) / 60
	}
	frac = math.Max(0, math.Min(1, frac))
	cells := int(math.Round(frac * barWidth * 8))
	full, part := cells/8, cells%8
	var b strings.Builder
	b.WriteString("▕")
	b.WriteString(strings.Repeat("█", full))
	if full < barWidth {
		b.WriteRune(eighths[part])
		b.WriteString(strings.Repeat(" ", barWidth-full-1))
	}
	b.WriteString("▏")
	return b.String()
}
