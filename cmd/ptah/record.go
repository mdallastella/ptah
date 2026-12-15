package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/mdallastella/ptah/internal/mix"
	"github.com/mdallastella/ptah/internal/paths"
	"github.com/mdallastella/ptah/internal/pw"
	"github.com/mdallastella/ptah/internal/recorder"
	"github.com/mdallastella/ptah/internal/sndfile"
	"github.com/mdallastella/ptah/internal/split"
)

type recordOpts struct {
	description string
	bitrate     string
	micGain     float64
	systemGain  float64
	duration    time.Duration
	split       time.Duration
	quiet       bool
	force       bool
}

func newRecordCmd() *cobra.Command {
	var o recordOpts
	cmd := &cobra.Command{
		Use:   "record [OUTPUT]",
		Short: "Record system output and microphone, mixed to mono",
		Long: `Record the default output device (what you hear) and the default
microphone, mixed to mono, until Ctrl-C or --duration.

OUTPUT's extension picks the format: .opus (default), .flac or .wav.
Without OUTPUT, the file goes to $XDG_MUSIC_DIR/ptah/ (usually ~/Music/ptah/)
as ptah-YYYYMMDD-HHMMSS.opus, or YYYYMMDD-HHMMSS-<description>.opus with
--description. A relative OUTPUT is relative to the current
directory. ptah follows default-device changes while recording.

With --split, ptah starts a new file every DURATION of audio, adding -001,
-002, … to the name. Existing parts of that name are refused, or deleted
before recording starts with --force.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runRecord(cmd, args, o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.description, "description", "", "describe the recording in its automatic file name (not with OUTPUT)")
	f.StringVar(&o.bitrate, "bitrate", "32k", "Opus bitrate, e.g. 24k or 64000 (6k-256k)")
	f.Float64Var(&o.micGain, "mic-gain", 0, "microphone gain in dB")
	f.Float64Var(&o.systemGain, "system-gain", 0, "system output gain in dB")
	f.DurationVar(&o.duration, "duration", 0, "stop automatically after this long, e.g. 1h30m")
	f.DurationVarP(&o.split, "split", "t", 0, "start a new file every DURATION, e.g. 30m (files get -001, -002, … suffixes)")
	f.BoolVarP(&o.quiet, "quiet", "q", false, "no status output (errors only)")
	f.BoolVar(&o.force, "force", false, "overwrite OUTPUT if it exists")
	return cmd
}

func runRecord(cmd *cobra.Command, args []string, o recordOpts) error {
	// Validate everything before touching PipeWire or the filesystem.
	arg := ""
	if len(args) == 1 {
		arg = args[0]
	}
	if arg != "" {
		if _, err := sndfile.FormatFromPath(arg); err != nil {
			return err
		}
	}
	slug := ""
	if cmd.Flags().Changed("description") {
		if arg != "" {
			return fmt.Errorf("--description can't be combined with OUTPUT; it only names automatic files")
		}
		if slug = paths.Slugify(o.description); slug == "" {
			return fmt.Errorf("--description must contain at least one letter or digit")
		}
	}
	bitrate, err := parseBitrate(o.bitrate)
	if err != nil {
		return err
	}
	if _, err := mix.New(o.micGain, o.systemGain); err != nil {
		return err
	}
	if o.duration < 0 {
		return fmt.Errorf("--duration must not be negative")
	}
	splitting := o.split != 0
	if o.split < 0 {
		return fmt.Errorf("--split must not be negative")
	}
	if splitting && o.split < time.Second {
		return fmt.Errorf("--split must be at least 1s")
	}

	resolver, err := paths.FromOS()
	if err != nil {
		return err
	}
	// With --split, base only names the parts; it is never written itself.
	base, err := resolver.Output(arg, slug, o.force || splitting)
	if err != nil {
		return err
	}
	format, err := sndfile.FormatFromPath(base)
	if err != nil {
		return err
	}
	if format != sndfile.Opus && cmd.Flags().Changed("bitrate") {
		return fmt.Errorf("--bitrate only applies to .opus output")
	}
	stderr := cmd.ErrOrStderr()
	path := base
	if splitting {
		path = paths.PartPath(base, 1)
		// Must stay the last validation step: it deletes files.
		if err := clearParts(base, o.force, o.quiet, stderr); err != nil {
			return err
		}
	}

	capture, err := pw.Start(pw.Config{})
	if err != nil {
		return err
	}
	defer capture.Close()

	opts := sndfile.Options{Format: format, Bitrate: bitrate, Force: o.force}
	first, err := sndfile.Create(path, opts)
	if err != nil {
		return err
	}

	// out serializes stderr between the meter and the per-part messages.
	var out sync.Mutex
	clearLine := ""
	showMeter := !o.quiet && isTerminal(os.Stderr)
	if showMeter {
		clearLine = "\r\033[K"
	}
	var enc recorder.Encoder = first
	name := func() string { return filepath.Base(path) }
	parts := 0
	if splitting {
		frames := int64(o.split.Seconds() * recorder.Rate)
		next := func(n int) (split.Encoder, error) {
			return sndfile.Create(paths.PartPath(base, n), opts)
		}
		onClose := func(n int, frames int64) {
			parts = n
			if o.quiet {
				return
			}
			out.Lock()
			defer out.Unlock()
			fmt.Fprintf(stderr, "%ssaved %s (%s)\n", clearLine, paths.PartPath(base, n),
				formatDuration(time.Duration(frames)*time.Second/recorder.Rate))
		}
		sw := split.New(first, frames, next, onClose)
		enc = sw
		name = func() string { return filepath.Base(paths.PartPath(base, sw.Part())) }
	}

	rec, err := recorder.New(capture, enc, recorder.Config{
		MicGainDB:    o.micGain,
		SystemGainDB: o.systemGain,
		MaxFrames:    int64(o.duration.Seconds() * recorder.Rate),
	})
	if err != nil {
		_ = first.Close()
		return err
	}

	if !o.quiet {
		every := ""
		if splitting {
			every = fmt.Sprintf("new file every %s, ", o.split)
		}
		fmt.Fprintf(stderr, "recording to %s (%sCtrl-C to stop)\n", path, every)
	}
	ctx, stop := interruptContext(func() {
		if !o.quiet {
			fmt.Fprint(stderr, "\r\033[Kstopping... (Ctrl-C again to quit immediately)\n")
		}
	})
	defer stop()

	stopMeter := func() {}
	if showMeter {
		stopMeter = startMeter(stderr, &out, rec, capture, name)
	}
	runErr := rec.Run(ctx)
	stopMeter()

	if !o.quiet {
		total := formatDuration(rec.Stats().Duration())
		if splitting {
			fmt.Fprintf(stderr, "total %s in %d %s\n", total, parts, plural(parts, "file", "files"))
		} else {
			fmt.Fprintf(stderr, "saved %s (%s)\n", path, total)
		}
	}
	return runErr
}

// clearParts handles parts left by an earlier recording to base: without
// force it refuses to go on; with force it deletes them.
func clearParts(base string, force, quiet bool, stderr io.Writer) error {
	old, err := paths.Parts(base)
	if err != nil || len(old) == 0 {
		return err
	}
	if !force {
		more := ""
		if len(old) > 1 {
			more = fmt.Sprintf(" (and %d more %s)", len(old)-1, plural(len(old)-1, "part", "parts"))
		}
		return fmt.Errorf("%s%s: %w", old[0], more, paths.ErrExists)
	}
	for _, p := range old {
		if err := os.Remove(p); err != nil {
			return fmt.Errorf("removing old part: %w", err)
		}
	}
	if !quiet {
		fmt.Fprintf(stderr, "removed %d %s of an earlier recording\n", len(old), plural(len(old), "part", "parts"))
	}
	return nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// interruptContext is cancelled by the first SIGINT/SIGTERM, which calls
// onStop; a second one exits at once. The WAV header and fsyncs mean even
// a forced exit leaves a playable file.
func interruptContext(onStop func()) (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case <-sig:
			onStop()
			cancel()
		case <-ctx.Done():
			return
		}
		<-sig
		os.Exit(130)
	}()
	return ctx, func() {
		signal.Stop(sig)
		cancel()
	}
}

// parseBitrate accepts "32k", "32K", "32000" or "0.5M"-style values.
func parseBitrate(s string) (int, error) {
	t := strings.TrimSpace(strings.ToLower(s))
	mult := 1.0
	switch {
	case strings.HasSuffix(t, "k"):
		mult, t = 1000, strings.TrimSuffix(t, "k")
	case strings.HasSuffix(t, "m"):
		mult, t = 1e6, strings.TrimSuffix(t, "m")
	}
	v, err := strconv.ParseFloat(t, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid --bitrate %q", s)
	}
	b := int(v*mult + 0.5)
	if b < sndfile.MinBitrate || b > sndfile.MaxBitrate {
		return 0, fmt.Errorf("--bitrate %s out of range (6k-256k)", s)
	}
	return b, nil
}

func formatDuration(d time.Duration) string {
	s := int64(d / time.Second)
	return fmt.Sprintf("%02d:%02d:%02d", s/3600, s/60%60, s%60)
}

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
