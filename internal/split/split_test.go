package split

import (
	"errors"
	"testing"
)

type fakeEnc struct {
	samples  []float32
	syncs    int
	closed   int
	closeErr error
}

func (e *fakeEnc) Write(s []float32) error { e.samples = append(e.samples, s...); return nil }
func (e *fakeEnc) Sync() error             { e.syncs++; return nil }
func (e *fakeEnc) Close() error            { e.closed++; return e.closeErr }

// harness records every part opened and closed.
type harness struct {
	parts   []*fakeEnc // index 0 is part 1
	closed  [][2]int64 // (part, frames) per onClose call
	openErr error
}

func (h *harness) writer(frames int64) *Writer {
	first := &fakeEnc{}
	h.parts = []*fakeEnc{first}
	return New(first, frames, h.next, func(part int, n int64) {
		h.closed = append(h.closed, [2]int64{int64(part), n})
	})
}

func (h *harness) next(part int) (Encoder, error) {
	if h.openErr != nil {
		return nil, h.openErr
	}
	if part != len(h.parts)+1 {
		panic("parts opened out of order")
	}
	e := &fakeEnc{}
	h.parts = append(h.parts, e)
	return e, nil
}

// ramp returns n samples counting up from start, so position is checkable.
func ramp(start, n int) []float32 {
	s := make([]float32, n)
	for i := range s {
		s[i] = float32(start + i)
	}
	return s
}

func TestSplitsExactlyAcrossChunks(t *testing.T) {
	for _, chunk := range []int{1, 7, 100, 333, 1000, 2500} {
		h := &harness{}
		w := h.writer(100)
		total := 0
		for total < 250 {
			n := min(chunk, 250-total)
			if err := w.Write(ramp(total, n)); err != nil {
				t.Fatal(err)
			}
			total += n
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if len(h.parts) != 3 {
			t.Fatalf("chunk %d: %d parts, want 3", chunk, len(h.parts))
		}
		pos := 0
		for i, p := range h.parts {
			want := []int{100, 100, 50}[i]
			if len(p.samples) != want || p.closed != 1 {
				t.Errorf("chunk %d: part %d has %d frames, closed %d; want %d, 1", chunk, i+1, len(p.samples), p.closed, want)
			}
			for _, v := range p.samples {
				if int(v) != pos {
					t.Fatalf("chunk %d: part %d: sample %v, want %d (gap or overlap)", chunk, i+1, v, pos)
				}
				pos++
			}
		}
		want := [][2]int64{{1, 100}, {2, 100}, {3, 50}}
		if len(h.closed) != 3 || h.closed[0] != want[0] || h.closed[1] != want[1] || h.closed[2] != want[2] {
			t.Errorf("chunk %d: onClose calls %v, want %v", chunk, h.closed, want)
		}
	}
}

func TestNoEmptyTrailingPart(t *testing.T) {
	h := &harness{}
	w := h.writer(100)
	if err := w.Write(ramp(0, 200)); err != nil {
		t.Fatal(err)
	}
	if w.Part() != 2 {
		t.Errorf("Part() = %d, want 2", w.Part())
	}
	if err := w.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if len(h.parts) != 2 || len(h.closed) != 2 {
		t.Errorf("%d parts, %d closes; want 2 and 2", len(h.parts), len(h.closed))
	}
}

func TestPartAndSyncFollowCurrent(t *testing.T) {
	h := &harness{}
	w := h.writer(10)
	if w.Part() != 1 {
		t.Errorf("initial Part() = %d", w.Part())
	}
	if err := w.Write(ramp(0, 15)); err != nil {
		t.Fatal(err)
	}
	if w.Part() != 2 {
		t.Errorf("Part() = %d, want 2", w.Part())
	}
	if err := w.Sync(); err != nil {
		t.Fatal(err)
	}
	if h.parts[0].syncs != 0 || h.parts[1].syncs != 1 {
		t.Errorf("syncs %d/%d, want 0/1", h.parts[0].syncs, h.parts[1].syncs)
	}
}

func TestEmptyRecordingClosesFirstPart(t *testing.T) {
	h := &harness{}
	w := h.writer(10)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if h.parts[0].closed != 1 || len(h.closed) != 1 || h.closed[0] != [2]int64{1, 0} {
		t.Errorf("closed %d, onClose %v", h.parts[0].closed, h.closed)
	}
	if err := w.Close(); err != nil || h.parts[0].closed != 1 {
		t.Errorf("second Close: %v, closed %d times", err, h.parts[0].closed)
	}
}

func TestOpenErrorStops(t *testing.T) {
	boom := errors.New("exists")
	h := &harness{}
	w := h.writer(10)
	h.openErr = boom
	err := w.Write(ramp(0, 15))
	if !errors.Is(err, boom) {
		t.Fatalf("got %v, want open error", err)
	}
	if len(h.parts[0].samples) != 10 || h.parts[0].closed != 1 {
		t.Errorf("first part: %d frames, closed %d; want complete", len(h.parts[0].samples), h.parts[0].closed)
	}
	if err := w.Close(); err != nil {
		t.Errorf("Close after failure: %v", err)
	}
}

func TestCloseErrorStops(t *testing.T) {
	full := errors.New("disk full")
	h := &harness{}
	w := h.writer(10)
	h.parts[0].closeErr = full
	if err := w.Write(ramp(0, 15)); !errors.Is(err, full) {
		t.Fatalf("got %v, want close error", err)
	}
	if len(h.parts) != 1 || len(h.closed) != 0 {
		t.Errorf("opened %d parts, onClose %v after a failed close", len(h.parts), h.closed)
	}
}
