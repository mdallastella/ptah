// C side of internal/pw: the PipeWire thread loop, the capture filter and a
// lock-free ring buffer. Linking policy lives in Go (graph.go); this file
// only reports registry/metadata events and creates the links Go asks for.
//
// Must build against libpipewire 0.3.48 (the CI/release runner).
#ifndef PTAH_PW_H
#define PTAH_PW_H

#include <stddef.h>
#include <stdint.h>

#define PTAH_CHANNELS 3 // mic, system_FL, system_FR: interleaved in the ring

typedef struct ptah_pw ptah_pw;

// Connects to PipeWire and starts a filter named node_name that asks the
// graph for `rate` Hz. ring_frames must be a power of two. handle is passed
// back to the Go callbacks. On failure returns NULL and fills err.
ptah_pw *ptah_pw_new(uintptr_t handle, const char *node_name, uint32_t rate,
                     uint32_t ring_frames, char *err, size_t errlen);

// Round-trips with the server so every event so far has been delivered.
// Returns 0, or a negative errno (-ETIMEDOUT, -EPIPE).
int ptah_pw_sync(ptah_pw *p, int timeout_sec);

// Copies up to max_frames interleaved frames into dst and sets *rate to the
// graph rate they were captured at. Never returns frames of two different
// rates in one call. Safe to call without the loop lock (single consumer).
uint32_t ptah_pw_read(ptah_pw *p, float *dst, uint32_t max_frames, uint32_t *rate);

// Frames dropped because the ring was full (the reader fell behind).
uint64_t ptah_pw_dropped(ptah_pw *p);

// Points slot (0..2) at an output port, replacing any existing link; out_port
// 0 removes it. Returns 0 or a negative errno.
int ptah_pw_link(ptah_pw *p, int slot, uint32_t out_node, uint32_t out_port,
                 uint32_t in_node, uint32_t in_port);

// Tears everything down. No Go callback runs after it returns.
void ptah_pw_free(ptah_pw *p);

#endif
