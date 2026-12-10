// Package recorder runs ptah's pipeline: capture -> resample to 48 kHz (only
// when needed) -> mix -> encode. It depends on small interfaces, not on
// internal/pw or internal/sndfile, so it stays pure Go and testable with
// fakes.
package recorder

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/mdallastella/ptah/internal/mix"
	"github.com/mdallastella/ptah/internal/resample"
)

// Rate is the output sample rate. Everything after the source is at this
// rate.
const Rate = 48000

// Source delivers aligned mic and system frames; *pw.Capture implements it.
type Source interface {
	// Read copies pending frames, never blocking; n is 0 when none are
	// pending. All n frames were captured at rate.
	Read(mic, l, r []float32) (n, rate int)
	// Err reports a fatal capture error, such as losing PipeWire.
	Err() error
}

// Encoder stores the mixed mono stream; *sndfile.Writer implements it.
type Encoder interface {
	Write(samples []float32) error
	Sync() error
	Close() error
}

// Config configures a Recorder.
type Config struct {
	MicGainDB, SystemGainDB float64
	// MaxFrames stops the recording after this many output frames; 0 means
	// no limit.
	MaxFrames int64
	// SyncInterval is how often the file is flushed to disk; default 5 s.
	SyncInterval time.Duration
	// PollInterval is how long to sleep when no frames are pending; default
	// 10 ms.
	PollInterval time.Duration
}

// Stats is a snapshot for the level meter.
type Stats struct {
	Frames  int64   // output frames written so far
	MicPeak float32 // peak |sample| per source since the last Stats call, after gain
	SysPeak float32
}

// Duration converts written frames to time.
func (s Stats) Duration() time.Duration {
	return time.Duration(s.Frames) * time.Second / Rate
}

// Recorder moves audio from a Source to an Encoder. Create with New, then
// call Run once.
type Recorder struct {
	src Source
	enc Encoder
	cfg Config
	mix *mix.Mixer

	micGain, sysGain float32

	inRate int
	rs     [3]*resample.Resampler // mic, L, R; nil when inRate == Rate

	in, rsOut [3][]float32
	out       []float32

	mu    sync.Mutex
	stats Stats
}

const chunk = 8192 // frames per Read

// New returns a Recorder. It does not take ownership of src; Run closes enc.
func New(src Source, enc Encoder, cfg Config) (*Recorder, error) {
	if cfg.SyncInterval <= 0 {
		cfg.SyncInterval = 5 * time.Second
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 10 * time.Millisecond
	}
	m, err := mix.New(cfg.MicGainDB, cfg.SystemGainDB)
	if err != nil {
		return nil, err
	}
	r := &Recorder{
		src:     src,
		enc:     enc,
		cfg:     cfg,
		mix:     m,
		micGain: float32(math.Pow(10, cfg.MicGainDB/20)),
		sysGain: float32(math.Pow(10, cfg.SystemGainDB/20)),
		inRate:  Rate,
		out:     make([]float32, 0, 2*chunk),
	}
	for i := range r.in {
		r.in[i] = make([]float32, chunk)
		r.rsOut[i] = make([]float32, 0, 2*chunk)
	}
	return r, nil
}

// Stats returns progress and resets the peak levels.
func (r *Recorder) Stats() Stats {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.stats
	r.stats.MicPeak, r.stats.SysPeak = 0, 0
	return s
}

// errLimit ends Run when MaxFrames is reached.
var errLimit = errors.New("frame limit reached")

// Run records until ctx is cancelled, MaxFrames is reached, or an error
// occurs. On every exit it drains what is pending (unless the source
// failed), flushes the resamplers and closes the encoder, so the file is
// complete. Cancellation and reaching MaxFrames return nil.
func (r *Recorder) Run(ctx context.Context) (err error) {
	defer func() {
		if cerr := r.enc.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("recorder: closing output: %w", cerr)
		}
	}()

	lastSync := time.Now()
	for {
		n, rate := r.src.Read(r.in[0], r.in[1], r.in[2])
		if n > 0 {
			if err := r.process(n, rate); err != nil {
				return r.finish(err)
			}
			if time.Since(lastSync) >= r.cfg.SyncInterval {
				if err := r.enc.Sync(); err != nil {
					return fmt.Errorf("recorder: sync: %w", err)
				}
				lastSync = time.Now()
			}
			continue // drain everything pending before sleeping
		}
		if err := r.src.Err(); err != nil {
			// Keep what was recorded; the file is closed by the defer.
			return r.finish(fmt.Errorf("recorder: capture failed: %w", err))
		}
		select {
		case <-ctx.Done():
			return r.finish(r.drain())
		case <-time.After(r.cfg.PollInterval):
		}
	}
}

// drain processes whatever the source still holds after a stop request.
func (r *Recorder) drain() error {
	for {
		n, rate := r.src.Read(r.in[0], r.in[1], r.in[2])
		if n == 0 {
			return nil
		}
		if err := r.process(n, rate); err != nil {
			return err
		}
	}
}

// finish flushes the resamplers and maps the frame limit to success.
func (r *Recorder) finish(err error) error {
	if errors.Is(err, errLimit) {
		return nil
	}
	if ferr := r.flushResamplers(); ferr != nil && !errors.Is(ferr, errLimit) && err == nil {
		err = ferr
	}
	return err
}

// process resamples (if needed), mixes and writes n input frames.
func (r *Recorder) process(n, rate int) error {
	if rate != r.inRate && rate > 0 {
		if err := r.setRate(rate); err != nil {
			return err
		}
	}
	in := [3][]float32{r.in[0][:n], r.in[1][:n], r.in[2][:n]}
	if r.rs[0] == nil {
		return r.emit(in)
	}
	var res [3][]float32
	for i, rs := range r.rs {
		r.rsOut[i] = rs.Process(r.rsOut[i][:0], in[i])
		res[i] = r.rsOut[i]
	}
	return r.emit(res)
}

// setRate switches input rate, flushing the old resamplers first so no
// audio is lost at the boundary.
func (r *Recorder) setRate(rate int) error {
	if err := r.flushResamplers(); err != nil {
		return err
	}
	r.inRate = rate
	r.rs = [3]*resample.Resampler{}
	if rate == Rate {
		return nil
	}
	for i := range r.rs {
		rs, err := resample.New(rate, Rate)
		if err != nil {
			return fmt.Errorf("recorder: %w", err)
		}
		r.rs[i] = rs
	}
	return nil
}

func (r *Recorder) flushResamplers() error {
	if r.rs[0] == nil {
		return nil
	}
	var res [3][]float32
	for i, rs := range r.rs {
		r.rsOut[i] = rs.Flush(r.rsOut[i][:0])
		res[i] = r.rsOut[i]
	}
	return r.emit(res)
}

// emit mixes equal-length channels at 48 kHz and writes them, honouring
// MaxFrames.
func (r *Recorder) emit(ch [3][]float32) error {
	n := len(ch[0])
	if n == 0 {
		return nil
	}
	r.mu.Lock()
	written := r.stats.Frames
	r.mu.Unlock()

	limited := false
	if r.cfg.MaxFrames > 0 && written+int64(n) >= r.cfg.MaxFrames {
		n = int(r.cfg.MaxFrames - written)
		limited = true
	}
	if n > 0 {
		if cap(r.out) < n {
			r.out = make([]float32, n)
		}
		out := r.out[:n]
		if err := r.mix.Mix(out, ch[0][:n], ch[1][:n], ch[2][:n]); err != nil {
			return fmt.Errorf("recorder: %w", err)
		}
		if err := r.enc.Write(out); err != nil {
			return fmt.Errorf("recorder: write: %w", err)
		}
		r.account(ch, n)
	}
	if limited {
		return errLimit
	}
	return nil
}

// account updates frame count and peak levels for the meter.
func (r *Recorder) account(ch [3][]float32, n int) {
	var mic, sys float32
	for i := range n {
		mic = max(mic, abs(ch[0][i]))
		sys = max(sys, abs(ch[1][i]), abs(ch[2][i]))
	}
	r.mu.Lock()
	r.stats.Frames += int64(n)
	r.stats.MicPeak = max(r.stats.MicPeak, mic*r.micGain)
	r.stats.SysPeak = max(r.stats.SysPeak, sys*r.sysGain)
	r.mu.Unlock()
}

func abs(x float32) float32 {
	if x < 0 {
		return -x
	}
	return x
}
