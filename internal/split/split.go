// Package split cuts one continuous mono stream into parts of a fixed number
// of frames, each written by its own Encoder. Cuts are sample-exact, so the
// parts play back to back without a gap.
package split

import (
	"fmt"
	"sync/atomic"
)

// Encoder stores part of the stream; *sndfile.Writer implements it, and
// *Writer implements it too, so it can stand in for a single file.
type Encoder interface {
	Write(samples []float32) error
	Sync() error
	Close() error
}

// Writer is an Encoder that starts a new part every frames samples. It is not
// safe for concurrent use, except for Part.
type Writer struct {
	cur     Encoder // nil between a full part and the next Write
	written int64   // frames in cur
	frames  int64
	next    func(part int) (Encoder, error)
	onClose func(part int, frames int64)
	part    atomic.Int32
}

// New returns a Writer whose part 1 is first. Further parts are opened with
// next only when there is audio for them, so a stream ending exactly on a
// boundary leaves no empty part. onClose, if not nil, is called after each
// part is closed successfully, with its number and length in frames.
func New(first Encoder, frames int64, next func(part int) (Encoder, error), onClose func(part int, frames int64)) *Writer {
	if frames <= 0 {
		panic("split: frames must be positive")
	}
	w := &Writer{cur: first, frames: frames, next: next, onClose: onClose}
	w.part.Store(1)
	return w
}

// Part returns the number of the part being written, or of the last one
// closed while waiting for more audio. It may be called from any goroutine.
func (w *Writer) Part() int { return int(w.part.Load()) }

// Write writes samples, closing full parts and opening new ones as needed.
func (w *Writer) Write(samples []float32) error {
	for len(samples) > 0 {
		if w.cur == nil {
			part := w.Part() + 1
			enc, err := w.next(part)
			if err != nil {
				return fmt.Errorf("split: opening part %d: %w", part, err)
			}
			w.cur, w.written = enc, 0
			w.part.Store(int32(part))
		}
		n := min(int64(len(samples)), w.frames-w.written)
		if err := w.cur.Write(samples[:n]); err != nil {
			return err
		}
		w.written += n
		samples = samples[n:]
		if w.written == w.frames {
			if err := w.closeCurrent(); err != nil {
				return err
			}
		}
	}
	return nil
}

// Sync flushes the current part, if one is open.
func (w *Writer) Sync() error {
	if w.cur == nil {
		return nil
	}
	return w.cur.Sync()
}

// Close closes the current part, if one is open.
func (w *Writer) Close() error {
	if w.cur == nil {
		return nil
	}
	return w.closeCurrent()
}

func (w *Writer) closeCurrent() error {
	enc, frames := w.cur, w.written
	w.cur = nil
	if err := enc.Close(); err != nil {
		return fmt.Errorf("split: closing part %d: %w", w.Part(), err)
	}
	if w.onClose != nil {
		w.onClose(w.Part(), frames)
	}
	return nil
}
