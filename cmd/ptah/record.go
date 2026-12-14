package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/mdallastella/ptah/internal/mix"
	"github.com/mdallastella/ptah/internal/paths"
	"github.com/mdallastella/ptah/internal/pw"
	"github.com/mdallastella/ptah/internal/recorder"
	"github.com/mdallastella/ptah/internal/sndfile"
)

type recordOpts struct {
	description string
	bitrate     string
	micGain     float64
	systemGain  float64
	duration    time.Duration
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
directory. ptah follows default-device changes while recording.`,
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

	resolver, err := paths.FromOS()
	if err != nil {
		return err
	}
	path, err := resolver.Output(arg, slug, o.force)
	if err != nil {
		return err
	}
	format, err := sndfile.FormatFromPath(path)
	if err != nil {
		return err
	}
	if format != sndfile.Opus && cmd.Flags().Changed("bitrate") {
		return fmt.Errorf("--bitrate only applies to .opus output")
	}

	capture, err := pw.Start(pw.Config{})
	if err != nil {
		return err
	}
	defer capture.Close()

	enc, err := sndfile.Create(path, sndfile.Options{Format: format, Bitrate: bitrate, Force: o.force})
	if err != nil {
		return err
	}
	rec, err := recorder.New(capture, enc, recorder.Config{
		MicGainDB:    o.micGain,
		SystemGainDB: o.systemGain,
		MaxFrames:    int64(o.duration.Seconds() * recorder.Rate),
	})
	if err != nil {
		_ = enc.Close()
		return err
	}

	stderr := cmd.ErrOrStderr()
	if !o.quiet {
		fmt.Fprintf(stderr, "recording to %s (Ctrl-C to stop)\n", path)
	}
	ctx, stop := interruptContext(func() {
		if !o.quiet {
			fmt.Fprint(stderr, "\r\033[Kstopping... (Ctrl-C again to quit immediately)\n")
		}
	})
	defer stop()

	stopMeter := func() {}
	if !o.quiet && isTerminal(os.Stderr) {
		stopMeter = startMeter(stderr, rec, capture, filepath.Base(path))
	}
	runErr := rec.Run(ctx)
	stopMeter()

	if !o.quiet {
		fmt.Fprintf(stderr, "saved %s (%s)\n", path, formatDuration(rec.Stats().Duration()))
	}
	return runErr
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
