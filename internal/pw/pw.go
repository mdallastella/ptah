// Package pw captures the default sink's output (monitor) and the default
// microphone from PipeWire through one filter node with three input ports:
// mic, system_FL and system_FR.
//
// The filter keeps all three in the same graph cycle, so PipeWire handles
// clock drift between devices and every frame Read returns is sample-aligned.
// ptah creates its own links (graph.go decides which) and moves them when
// the default devices change.
//
// The C side (pw.c) must build against libpipewire 0.3.48.
package pw

/*
#cgo pkg-config: libpipewire-0.3
#include <stdlib.h>
#include "pw.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"os"
	"runtime/cgo"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

// Config configures Start. Zero values select the defaults.
type Config struct {
	// Name is the filter's node.name; default "ptah-<pid>-<n>".
	Name string
	// Rate is the graph rate to request, in Hz; default 48000. The graph may
	// refuse; Read reports the rate actually delivered.
	Rate int
	// Sink and Source pin devices by node.name instead of following the
	// defaults. Not exposed by the CLI in v1; integration tests use them so
	// they never touch the user's default devices.
	Sink, Source string
	// RingFrames is the ring buffer size in frames, a power of two; default
	// 1<<17 (about 2.7 s at 48 kHz).
	RingFrames int
}

// Status is a snapshot of what the capture is connected to.
type Status struct {
	Sink, Source string // node.name being followed (default or pinned)
	SystemLinked bool   // system_FL and system_FR both linked
	MicLinked    bool
	Dropped      uint64 // frames lost because Read fell behind
	Err          error  // set once the connection to PipeWire is lost
}

// Capture is a running capture. Read and Status may be called from any
// goroutine, but Read must not be called concurrently with itself.
type Capture struct {
	cfg Config
	h   cgo.Handle
	c   *C.ptah_pw

	mu        sync.Mutex
	g         *graph
	gen       uint64 // bumped on every graph change
	current   [numSlots]link
	failed    [numSlots]link
	failedGen [numSlots]uint64
	err       error

	kick      chan struct{}
	done      chan struct{}
	wg        sync.WaitGroup
	closeOnce sync.Once

	buf []float32 // interleaved scratch for Read
}

var instances atomic.Uint64

// Start connects to PipeWire, creates the filter and starts following the
// default devices. Call Close when done.
func Start(cfg Config) (*Capture, error) {
	if cfg.Name == "" {
		cfg.Name = fmt.Sprintf("ptah-%d-%d", os.Getpid(), instances.Add(1))
	}
	if cfg.Rate == 0 {
		cfg.Rate = 48000
	}
	if cfg.RingFrames == 0 {
		cfg.RingFrames = 1 << 17
	}

	c := &Capture{
		cfg:  cfg,
		g:    newGraph(),
		kick: make(chan struct{}, 1),
		done: make(chan struct{}),
	}
	c.h = cgo.NewHandle(c)

	name := C.CString(cfg.Name)
	defer C.free(unsafe.Pointer(name))
	var errbuf [256]C.char
	c.c = C.ptah_pw_new(C.uintptr_t(c.h), name, C.uint32_t(cfg.Rate), C.uint32_t(cfg.RingFrames),
		&errbuf[0], C.size_t(len(errbuf)))
	if c.c == nil {
		c.h.Delete()
		return nil, fmt.Errorf("pw: %s", C.GoString(&errbuf[0]))
	}

	c.wg.Add(1)
	go c.reconcileLoop()

	// Wait until the registry and the default metadata have been delivered.
	if rc := C.ptah_pw_sync(c.c, 3); rc != 0 {
		c.Close()
		return nil, fmt.Errorf("pw: initial sync: %w", syscall.Errno(-rc))
	}
	c.poke()
	return c, nil
}

// Read copies pending frames into mic, l and r, which must have equal
// lengths, and returns how many it copied and the rate they were captured
// at. It never blocks: n is 0 when nothing is pending. One call never mixes
// two rates.
func (c *Capture) Read(mic, l, r []float32) (n, rate int) {
	limit := min(len(mic), len(l), len(r))
	if limit == 0 {
		return 0, 0
	}
	if cap(c.buf) < limit*C.PTAH_CHANNELS {
		c.buf = make([]float32, limit*C.PTAH_CHANNELS)
	}
	buf := c.buf[:limit*C.PTAH_CHANNELS]
	var cr C.uint32_t
	n = int(C.ptah_pw_read(c.c, (*C.float)(unsafe.Pointer(&buf[0])), C.uint32_t(limit), &cr))
	for i := range n {
		f := buf[i*C.PTAH_CHANNELS:]
		mic[i], l[i], r[i] = f[slotMic], f[slotFL], f[slotFR]
	}
	return n, int(cr)
}

// Status reports what is being followed and linked.
func (c *Capture) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	sink, source := c.g.targets(c.cfg.Sink, c.cfg.Source)
	return Status{
		Sink:         sink,
		Source:       source,
		SystemLinked: c.current[slotFL] != (link{}) && c.current[slotFR] != (link{}),
		MicLinked:    c.current[slotMic] != (link{}),
		Dropped:      uint64(C.ptah_pw_dropped(c.c)),
		Err:          c.err,
	}
}

// Err returns the error that ended the capture, if any (for example the
// PipeWire daemon going away).
func (c *Capture) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Close removes ptah's links and filter and disconnects. Safe to call more
// than once.
func (c *Capture) Close() {
	c.closeOnce.Do(func() {
		close(c.done)
		c.wg.Wait() // no ptah_pw_link in flight
		C.ptah_pw_free(c.c)
		c.h.Delete()
	})
}

func (c *Capture) poke() {
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

// changed records a graph change; called with c.mu held.
func (c *Capture) changed() {
	c.gen++
	c.poke()
}

func (c *Capture) reconcileLoop() {
	defer c.wg.Done()
	for {
		select {
		case <-c.done:
			return
		case <-c.kick:
			c.reconcile()
		}
	}
}

// reconcile moves the links to match graph.desired. The C call takes the
// loop lock, so c.mu is never held across it.
func (c *Capture) reconcile() {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return
	}
	want := c.g.desired(c.cfg.Name, c.cfg.Sink, c.cfg.Source)
	cur, failed, failedGen, gen := c.current, c.failed, c.failedGen, c.gen
	c.mu.Unlock()

	for s := range numSlots {
		w := want[s]
		if w == cur[s] {
			continue
		}
		if w != (link{}) && w == failed[s] && failedGen[s] == gen {
			continue // failed in this graph state; retry after it changes
		}
		rc := C.ptah_pw_link(c.c, C.int(s), C.uint32_t(w.outNode), C.uint32_t(w.outPort),
			C.uint32_t(w.inNode), C.uint32_t(w.inPort))
		c.mu.Lock()
		if rc != 0 {
			c.current[s] = link{}
			c.failed[s], c.failedGen[s] = w, c.gen
		} else {
			c.current[s] = w
		}
		c.mu.Unlock()
	}
}

func lookup(h C.uintptr_t) *Capture {
	return cgo.Handle(h).Value().(*Capture)
}

// The functions below are called from the PipeWire thread loop with its lock
// held. They must only record the event and return: calling back into the C
// side or blocking could deadlock.

//export ptahOnNode
func ptahOnNode(h C.uintptr_t, id C.uint32_t, name, class *C.char) {
	c := lookup(h)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.g.nodes[uint32(id)] = gnode{id: uint32(id), name: C.GoString(name), class: C.GoString(class)}
	c.changed()
}

//export ptahOnPort
func ptahOnPort(h C.uintptr_t, id, node C.uint32_t, name, dir, channel *C.char, monitor C.int) {
	c := lookup(h)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.g.ports[uint32(id)] = gport{
		id:      uint32(id),
		node:    uint32(node),
		name:    C.GoString(name),
		dir:     C.GoString(dir),
		channel: C.GoString(channel),
		monitor: monitor != 0,
	}
	c.changed()
}

//export ptahOnRemove
func ptahOnRemove(h C.uintptr_t, id C.uint32_t) {
	c := lookup(h)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.g.remove(uint32(id))
	c.changed()
}

//export ptahOnDefault
func ptahOnDefault(h C.uintptr_t, key, value *C.char) {
	c := lookup(h)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.g.setDefault(C.GoString(key), C.GoString(value))
	c.changed()
}

//export ptahOnLinkGone
func ptahOnLinkGone(h C.uintptr_t, slot C.int, res C.int, _ *C.char) {
	c := lookup(h)
	c.mu.Lock()
	defer c.mu.Unlock()
	s := int(slot)
	if res != 0 {
		c.failed[s], c.failedGen[s] = c.current[s], c.gen
	}
	c.current[s] = link{}
	c.poke()
}

//export ptahOnError
func ptahOnError(h C.uintptr_t, res C.int, msg *C.char) {
	c := lookup(h)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err == nil {
		c.err = fmt.Errorf("pw: %s: %w", C.GoString(msg), syscall.Errno(-res))
		if res == -C.int(syscall.EPIPE) {
			c.err = errors.Join(errors.New("pw: lost connection to PipeWire"), c.err)
		}
	}
}
