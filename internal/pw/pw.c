// See pw.h. Threading:
//   - on_process runs on PipeWire's realtime data thread. It only touches
//     the ring buffer: no locks, no allocation, no logging, no Go.
//   - every other callback runs on the thread loop with its lock held; they
//     may call the exported Go functions, which only record the event.
//   - Go calls ptah_pw_link/ptah_pw_sync from its own goroutines; they take
//     the loop lock. ptah_pw_read is lock-free (single consumer).

#include "pw.h"

#include <errno.h>
#include <stdatomic.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include <pipewire/pipewire.h>
#include <pipewire/filter.h>
#include <pipewire/extensions/metadata.h>

#include "_cgo_export.h"

#define RATE_BITS 20 // rate_mark = start_frame << RATE_BITS | rate

static const char *port_names[PTAH_CHANNELS] = {"mic", "system_FL", "system_FR"};
static const char *port_channels[PTAH_CHANNELS] = {"MONO", "FL", "FR"};

struct link_slot {
	struct ptah_pw *p;
	int slot;
	struct pw_proxy *proxy;
	struct spa_hook listener;
	int dead; // removed or failed on the server; destroyed on next change
};

struct ptah_pw {
	uintptr_t handle;
	int closing;

	struct pw_thread_loop *loop;
	struct pw_context *context;
	struct pw_core *core;
	struct spa_hook core_listener;
	struct pw_registry *registry;
	struct spa_hook registry_listener;
	struct pw_proxy *metadata;
	struct spa_hook metadata_listener;
	uint32_t metadata_id;

	struct pw_filter *filter;
	struct spa_hook filter_listener;
	void *ports[PTAH_CHANNELS];

	struct link_slot links[PTAH_CHANNELS];

	int sync_seq;
	int synced;
	int disconnected;

	// Ring buffer: single producer (on_process), single consumer (read).
	float *data;
	uint32_t mask; // capacity in frames - 1
	_Atomic uint64_t w, r;
	_Atomic uint64_t dropped;
	_Atomic uint64_t rate_mark; // frame where the current rate starts, and the rate
	_Atomic uint32_t prev_rate; // rate of frames before rate_mark
	uint32_t last_rate;         // producer-only
};

/* ---- realtime path ---------------------------------------------------- */

static void on_process(void *data, struct spa_io_position *position)
{
	struct ptah_pw *p = data;
	uint32_t n = position->clock.duration;
	uint32_t rate = position->clock.rate.denom;
	float *in[PTAH_CHANNELS];

	for (int c = 0; c < PTAH_CHANNELS; c++)
		in[c] = pw_filter_get_dsp_buffer(p->ports[c], n); // NULL when unlinked

	uint64_t w = atomic_load_explicit(&p->w, memory_order_relaxed);
	uint64_t r = atomic_load_explicit(&p->r, memory_order_acquire);
	if ((uint64_t)p->mask + 1 - (w - r) < n) {
		atomic_fetch_add_explicit(&p->dropped, n, memory_order_relaxed);
		return;
	}

	if (rate != p->last_rate) {
		atomic_store_explicit(&p->prev_rate, p->last_rate ? p->last_rate : rate,
				      memory_order_relaxed);
		atomic_store_explicit(&p->rate_mark, (w << RATE_BITS) | rate,
				      memory_order_release);
		p->last_rate = rate;
	}

	for (uint32_t i = 0; i < n; i++) {
		float *f = &p->data[((w + i) & p->mask) * PTAH_CHANNELS];
		for (int c = 0; c < PTAH_CHANNELS; c++)
			f[c] = in[c] ? in[c][i] : 0.0f;
	}
	atomic_store_explicit(&p->w, w + n, memory_order_release);
}

uint32_t ptah_pw_read(ptah_pw *p, float *dst, uint32_t max_frames, uint32_t *rate)
{
	uint64_t w = atomic_load_explicit(&p->w, memory_order_acquire);
	uint64_t r = atomic_load_explicit(&p->r, memory_order_relaxed);
	uint64_t mark = atomic_load_explicit(&p->rate_mark, memory_order_acquire);
	uint64_t start = mark >> RATE_BITS;
	uint64_t avail = w - r;

	if (start > r) { // frames before the latest rate change
		*rate = atomic_load_explicit(&p->prev_rate, memory_order_relaxed);
		if (avail > start - r)
			avail = start - r;
	} else {
		*rate = (uint32_t)(mark & ((1u << RATE_BITS) - 1));
	}
	uint32_t n = avail < max_frames ? (uint32_t)avail : max_frames;

	uint32_t cap = p->mask + 1;
	uint32_t off = (uint32_t)(r & p->mask);
	uint32_t first = n < cap - off ? n : cap - off;
	memcpy(dst, &p->data[off * PTAH_CHANNELS], (size_t)first * PTAH_CHANNELS * sizeof(float));
	memcpy(dst + (size_t)first * PTAH_CHANNELS, p->data,
	       (size_t)(n - first) * PTAH_CHANNELS * sizeof(float));

	atomic_store_explicit(&p->r, r + n, memory_order_release);
	return n;
}

uint64_t ptah_pw_dropped(ptah_pw *p)
{
	return atomic_load_explicit(&p->dropped, memory_order_relaxed);
}

/* ---- filter ----------------------------------------------------------- */

static void on_filter_state(void *data, enum pw_filter_state old,
			    enum pw_filter_state state, const char *error)
{
	struct ptah_pw *p = data;
	if (state == PW_FILTER_STATE_ERROR && !p->closing)
		ptahOnError(p->handle, -EIO, (char *)(error ? error : "filter error"));
}

static const struct pw_filter_events filter_events = {
	PW_VERSION_FILTER_EVENTS,
	.state_changed = on_filter_state,
	.process = on_process,
};

/* ---- links ------------------------------------------------------------ */

static void link_removed(void *data)
{
	struct link_slot *s = data;
	s->dead = 1;
	if (!s->p->closing)
		ptahOnLinkGone(s->p->handle, s->slot, 0, (char *)"removed");
}

static void link_error(void *data, int seq, int res, const char *message)
{
	struct link_slot *s = data;
	s->dead = 1;
	if (!s->p->closing)
		ptahOnLinkGone(s->p->handle, s->slot, res, (char *)(message ? message : ""));
}

static const struct pw_proxy_events link_events = {
	PW_VERSION_PROXY_EVENTS,
	.removed = link_removed,
	.error = link_error,
};

static void slot_clear(struct link_slot *s)
{
	if (s->proxy) {
		spa_hook_remove(&s->listener);
		pw_proxy_destroy(s->proxy);
		s->proxy = NULL;
	}
	s->dead = 0;
}

int ptah_pw_link(ptah_pw *p, int slot, uint32_t out_node, uint32_t out_port,
		 uint32_t in_node, uint32_t in_port)
{
	if (slot < 0 || slot >= PTAH_CHANNELS)
		return -EINVAL;
	int res = 0;
	pw_thread_loop_lock(p->loop);
	struct link_slot *s = &p->links[slot];
	slot_clear(s);
	if (out_port != 0 && !p->disconnected) {
		struct pw_properties *props = pw_properties_new(PW_KEY_OBJECT_LINGER, "false", NULL);
		pw_properties_setf(props, PW_KEY_LINK_OUTPUT_NODE, "%u", out_node);
		pw_properties_setf(props, PW_KEY_LINK_OUTPUT_PORT, "%u", out_port);
		pw_properties_setf(props, PW_KEY_LINK_INPUT_NODE, "%u", in_node);
		pw_properties_setf(props, PW_KEY_LINK_INPUT_PORT, "%u", in_port);
		s->proxy = pw_core_create_object(p->core, "link-factory", PW_TYPE_INTERFACE_Link,
						 PW_VERSION_LINK, &props->dict, 0);
		pw_properties_free(props);
		if (s->proxy)
			pw_proxy_add_listener(s->proxy, &s->listener, &link_events, s);
		else
			res = -errno;
	}
	pw_thread_loop_unlock(p->loop);
	return res;
}

/* ---- metadata --------------------------------------------------------- */

static int on_metadata_property(void *data, uint32_t subject, const char *key,
				const char *type, const char *value)
{
	struct ptah_pw *p = data;
	if (subject != PW_ID_CORE || p->closing)
		return 0;
	if (key == NULL || strcmp(key, "default.audio.sink") == 0 ||
	    strcmp(key, "default.audio.source") == 0)
		ptahOnDefault(p->handle, (char *)(key ? key : ""), (char *)(value ? value : ""));
	return 0;
}

static const struct pw_metadata_events metadata_events = {
	PW_VERSION_METADATA_EVENTS,
	.property = on_metadata_property,
};

/* ---- registry --------------------------------------------------------- */

static const char *prop(const struct spa_dict *props, const char *key)
{
	const char *v = props ? spa_dict_lookup(props, key) : NULL;
	return v ? v : "";
}

static void on_global(void *data, uint32_t id, uint32_t permissions, const char *type,
		      uint32_t version, const struct spa_dict *props)
{
	struct ptah_pw *p = data;
	if (p->closing)
		return;

	if (strcmp(type, PW_TYPE_INTERFACE_Node) == 0) {
		ptahOnNode(p->handle, id, (char *)prop(props, PW_KEY_NODE_NAME),
			   (char *)prop(props, PW_KEY_MEDIA_CLASS));
	} else if (strcmp(type, PW_TYPE_INTERFACE_Port) == 0) {
		ptahOnPort(p->handle, id, (uint32_t)strtoul(prop(props, PW_KEY_NODE_ID), NULL, 10),
			   (char *)prop(props, PW_KEY_PORT_NAME),
			   (char *)prop(props, PW_KEY_PORT_DIRECTION),
			   (char *)prop(props, PW_KEY_AUDIO_CHANNEL),
			   strcmp(prop(props, PW_KEY_PORT_MONITOR), "true") == 0);
	} else if (strcmp(type, PW_TYPE_INTERFACE_Metadata) == 0 && p->metadata == NULL &&
		   strcmp(prop(props, "metadata.name"), "default") == 0) {
		p->metadata = pw_registry_bind(p->registry, id, type, PW_VERSION_METADATA, 0);
		if (p->metadata) {
			p->metadata_id = id;
			pw_metadata_add_listener((struct pw_metadata *)p->metadata,
						 &p->metadata_listener, &metadata_events, p);
		}
	}
}

static void on_global_remove(void *data, uint32_t id)
{
	struct ptah_pw *p = data;
	if (p->closing)
		return;
	if (p->metadata && id == p->metadata_id) {
		spa_hook_remove(&p->metadata_listener);
		pw_proxy_destroy(p->metadata);
		p->metadata = NULL;
		ptahOnDefault(p->handle, (char *)"", (char *)"");
	}
	ptahOnRemove(p->handle, id);
}

static const struct pw_registry_events registry_events = {
	PW_VERSION_REGISTRY_EVENTS,
	.global = on_global,
	.global_remove = on_global_remove,
};

/* ---- core ------------------------------------------------------------- */

static void on_core_done(void *data, uint32_t id, int seq)
{
	struct ptah_pw *p = data;
	if (id == PW_ID_CORE && seq == p->sync_seq) {
		p->synced = 1;
		pw_thread_loop_signal(p->loop, false);
	}
}

static void on_core_error(void *data, uint32_t id, int seq, int res, const char *message)
{
	struct ptah_pw *p = data;
	if (id != PW_ID_CORE)
		return; // object errors reach their proxy (links: link_error)
	if (res == -EPIPE)
		p->disconnected = 1;
	if (!p->closing)
		ptahOnError(p->handle, res, (char *)(message ? message : ""));
	pw_thread_loop_signal(p->loop, false);
}

static const struct pw_core_events core_events = {
	PW_VERSION_CORE_EVENTS,
	.done = on_core_done,
	.error = on_core_error,
};

/* ---- lifecycle -------------------------------------------------------- */

ptah_pw *ptah_pw_new(uintptr_t handle, const char *node_name, uint32_t rate,
		     uint32_t ring_frames, char *err, size_t errlen)
{
	if (ring_frames == 0 || (ring_frames & (ring_frames - 1)) != 0) {
		snprintf(err, errlen, "ring size %u is not a power of two", ring_frames);
		return NULL;
	}
	pw_init(NULL, NULL);

	struct ptah_pw *p = calloc(1, sizeof *p);
	if (!p) {
		snprintf(err, errlen, "out of memory");
		return NULL;
	}
	p->handle = handle;
	p->mask = ring_frames - 1;
	p->metadata_id = SPA_ID_INVALID;
	for (int c = 0; c < PTAH_CHANNELS; c++) {
		p->links[c].p = p;
		p->links[c].slot = c;
	}
	p->data = calloc((size_t)ring_frames * PTAH_CHANNELS, sizeof(float));
	if (!p->data) {
		snprintf(err, errlen, "out of memory");
		goto fail;
	}

	p->loop = pw_thread_loop_new("ptah", NULL);
	if (!p->loop) {
		snprintf(err, errlen, "creating thread loop: %s", strerror(errno));
		goto fail;
	}
	p->context = pw_context_new(pw_thread_loop_get_loop(p->loop), NULL, 0);
	if (!p->context) {
		snprintf(err, errlen, "creating context: %s", strerror(errno));
		goto fail;
	}
	if (pw_thread_loop_start(p->loop) < 0) {
		snprintf(err, errlen, "starting thread loop");
		goto fail;
	}

	pw_thread_loop_lock(p->loop);

	p->core = pw_context_connect(p->context, NULL, 0);
	if (!p->core) {
		snprintf(err, errlen, "connecting to PipeWire: %s (is it running?)", strerror(errno));
		goto fail_locked;
	}
	pw_core_add_listener(p->core, &p->core_listener, &core_events, p);

	p->registry = pw_core_get_registry(p->core, PW_VERSION_REGISTRY, 0);
	pw_registry_add_listener(p->registry, &p->registry_listener, &registry_events, p);

	struct pw_properties *props = pw_properties_new(
		PW_KEY_NODE_NAME, node_name,
		PW_KEY_NODE_DESCRIPTION, "ptah recorder",
		PW_KEY_MEDIA_TYPE, "Audio",
		PW_KEY_MEDIA_CATEGORY, "Capture",
		PW_KEY_NODE_AUTOCONNECT, "false", // ptah makes its own links
		PW_KEY_NODE_ALWAYS_PROCESS, "true", // keep time running with no device
		PW_KEY_NODE_WANT_DRIVER, "true",
		NULL);
	pw_properties_setf(props, PW_KEY_NODE_RATE, "1/%u", rate);
	p->filter = pw_filter_new(p->core, node_name, props);
	if (!p->filter) {
		snprintf(err, errlen, "creating filter: %s", strerror(errno));
		goto fail_locked;
	}
	pw_filter_add_listener(p->filter, &p->filter_listener, &filter_events, p);

	for (int c = 0; c < PTAH_CHANNELS; c++) {
		p->ports[c] = pw_filter_add_port(p->filter, PW_DIRECTION_INPUT,
						 PW_FILTER_PORT_FLAG_MAP_BUFFERS, sizeof(uint64_t),
						 pw_properties_new(PW_KEY_FORMAT_DSP, "32 bit float mono audio",
								   PW_KEY_PORT_NAME, port_names[c],
								   PW_KEY_AUDIO_CHANNEL, port_channels[c],
								   NULL),
						 NULL, 0);
		if (!p->ports[c]) {
			snprintf(err, errlen, "adding port %s: %s", port_names[c], strerror(errno));
			goto fail_locked;
		}
	}
	if (pw_filter_connect(p->filter, PW_FILTER_FLAG_RT_PROCESS, NULL, 0) < 0) {
		snprintf(err, errlen, "connecting filter: %s", strerror(errno));
		goto fail_locked;
	}

	pw_thread_loop_unlock(p->loop);
	return p;

fail_locked:
	pw_thread_loop_unlock(p->loop);
fail:
	ptah_pw_free(p);
	return NULL;
}

int ptah_pw_sync(ptah_pw *p, int timeout_sec)
{
	int res = 0;
	pw_thread_loop_lock(p->loop);
	if (p->disconnected) {
		res = -EPIPE;
		goto out;
	}
	p->synced = 0;
	p->sync_seq = pw_core_sync(p->core, PW_ID_CORE, p->sync_seq);
	while (!p->synced && !p->disconnected) {
		if (pw_thread_loop_timed_wait(p->loop, timeout_sec) != 0) {
			res = -ETIMEDOUT;
			goto out;
		}
	}
	if (p->disconnected)
		res = -EPIPE;
out:
	pw_thread_loop_unlock(p->loop);
	return res;
}

void ptah_pw_free(ptah_pw *p)
{
	if (!p)
		return;
	if (p->loop) {
		pw_thread_loop_lock(p->loop);
		p->closing = 1;
		pw_thread_loop_unlock(p->loop);
		pw_thread_loop_stop(p->loop);
	}
	// The loop is stopped: nothing else runs, no lock needed.
	for (int c = 0; c < PTAH_CHANNELS; c++)
		slot_clear(&p->links[c]);
	if (p->filter)
		pw_filter_destroy(p->filter);
	if (p->metadata) {
		spa_hook_remove(&p->metadata_listener);
		pw_proxy_destroy(p->metadata);
	}
	if (p->registry) {
		spa_hook_remove(&p->registry_listener);
		pw_proxy_destroy((struct pw_proxy *)p->registry);
	}
	if (p->core) {
		spa_hook_remove(&p->core_listener);
		pw_core_disconnect(p->core);
	}
	if (p->context)
		pw_context_destroy(p->context);
	if (p->loop)
		pw_thread_loop_destroy(p->loop);
	free(p->data);
	free(p);
}
