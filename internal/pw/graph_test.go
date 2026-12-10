package pw

import "testing"

// builder makes small graphs with sequential ids.
type builder struct {
	g    *graph
	next uint32
}

func newBuilder() *builder { return &builder{g: newGraph(), next: 100} }

func (b *builder) node(name string) uint32 {
	b.next++
	b.g.nodes[b.next] = gnode{id: b.next, name: name}
	return b.next
}

func (b *builder) port(node uint32, name, dir, channel string, monitor bool) uint32 {
	b.next++
	b.g.ports[b.next] = gport{id: b.next, node: node, name: name, dir: dir, channel: channel, monitor: monitor}
	return b.next
}

// self adds ptah's filter node with its three input ports.
func (b *builder) self() (node uint32, mic, fl, fr uint32) {
	node = b.node("ptah-1")
	return node,
		b.port(node, "mic", "in", "MONO", false),
		b.port(node, "system_FL", "in", "FL", false),
		b.port(node, "system_FR", "in", "FR", false)
}

// stereoSink adds a sink with playback inputs and FL/FR monitor outputs.
func (b *builder) stereoSink(name string) (node, monFL, monFR uint32) {
	node = b.node(name)
	b.port(node, "playback_FL", "in", "FL", false)
	b.port(node, "playback_FR", "in", "FR", false)
	return node,
		b.port(node, "monitor_FL", "out", "FL", true),
		b.port(node, "monitor_FR", "out", "FR", true)
}

func TestSetDefault(t *testing.T) {
	g := newGraph()
	g.setDefault("default.audio.sink", `{"name":"alsa_output.usb-BTD_600"}`)
	g.setDefault("default.audio.source", `{ "name": "alsa_input.usb-BTD_600" }`)
	g.setDefault("default.video.source", `{"name":"cam"}`) // ignored
	if g.defaultSink != "alsa_output.usb-BTD_600" || g.defaultSource != "alsa_input.usb-BTD_600" {
		t.Fatalf("got sink %q source %q", g.defaultSink, g.defaultSource)
	}
	g.setDefault("default.audio.sink", "") // key deleted
	if g.defaultSink != "" {
		t.Errorf("sink not cleared: %q", g.defaultSink)
	}
	g.setDefault("default.audio.source", "not json")
	if g.defaultSource != "" {
		t.Errorf("garbage value must clear: %q", g.defaultSource)
	}
	g.setDefault("default.audio.sink", `{"name":"x"}`)
	g.setDefault("", "")
	if g.defaultSink != "" {
		t.Errorf("clear-all left sink %q", g.defaultSink)
	}
}

func TestDesiredStereoSinkMonoMic(t *testing.T) {
	b := newBuilder()
	me, mic, fl, fr := b.self()
	sink, monFL, monFR := b.stereoSink("spk")
	src := b.node("mic")
	cap0 := b.port(src, "capture_MONO", "out", "MONO", false)
	b.g.setDefault("default.audio.sink", `{"name":"spk"}`)
	b.g.setDefault("default.audio.source", `{"name":"mic"}`)

	got := b.g.desired("ptah-1", "", "")
	want := [numSlots]link{
		slotMic: {src, cap0, me, mic},
		slotFL:  {sink, monFL, me, fl},
		slotFR:  {sink, monFR, me, fr},
	}
	if got != want {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestDesiredMonoSinkFeedsBoth(t *testing.T) {
	b := newBuilder()
	b.self()
	sink := b.node("spk")
	mono := b.port(sink, "monitor_MONO", "out", "MONO", true)
	b.g.setDefault("default.audio.sink", `{"name":"spk"}`)

	got := b.g.desired("ptah-1", "", "")
	if got[slotFL].outPort != mono || got[slotFR].outPort != mono {
		t.Errorf("mono sink: FL<-%d FR<-%d, want both %d", got[slotFL].outPort, got[slotFR].outPort, mono)
	}
	if got[slotMic] != (link{}) {
		t.Errorf("no source: mic slot should be empty, got %+v", got[slotMic])
	}
}

func TestDesiredUnlabelledSinkUsesFirstTwo(t *testing.T) {
	b := newBuilder()
	b.self()
	sink := b.node("spk")
	a0 := b.port(sink, "monitor_AUX0", "out", "AUX0", true)
	a1 := b.port(sink, "monitor_AUX1", "out", "AUX1", true)
	b.port(sink, "monitor_AUX2", "out", "AUX2", true)
	b.g.setDefault("default.audio.sink", `{"name":"spk"}`)

	got := b.g.desired("ptah-1", "", "")
	if got[slotFL].outPort != a0 || got[slotFR].outPort != a1 {
		t.Errorf("got FL<-%d FR<-%d, want %d, %d", got[slotFL].outPort, got[slotFR].outPort, a0, a1)
	}
}

func TestDesiredSurroundSinkUsesFrontPair(t *testing.T) {
	b := newBuilder()
	b.self()
	sink := b.node("spk")
	for _, ch := range []string{"FC", "LFE"} {
		b.port(sink, "monitor_"+ch, "out", ch, true)
	}
	fl := b.port(sink, "monitor_FL", "out", "FL", true)
	fr := b.port(sink, "monitor_FR", "out", "FR", true)
	b.g.setDefault("default.audio.sink", `{"name":"spk"}`)

	got := b.g.desired("ptah-1", "", "")
	if got[slotFL].outPort != fl || got[slotFR].outPort != fr {
		t.Errorf("got FL<-%d FR<-%d, want %d, %d", got[slotFL].outPort, got[slotFR].outPort, fl, fr)
	}
}

func TestDesiredMicChannelPreference(t *testing.T) {
	tests := []struct {
		name     string
		channels []string
		want     int // index into channels
	}{
		{"mono", []string{"MONO"}, 0},
		{"stereo takes FL", []string{"FR", "FL"}, 1},
		{"unlabelled takes first", []string{"AUX1", "AUX0"}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := newBuilder()
			b.self()
			src := b.node("mic")
			var ids []uint32
			for _, ch := range tt.channels {
				ids = append(ids, b.port(src, "capture_"+ch, "out", ch, false))
			}
			b.g.setDefault("default.audio.source", `{"name":"mic"}`)
			got := b.g.desired("ptah-1", "", "")
			if got[slotMic].outPort != ids[tt.want] {
				t.Errorf("mic <- %d, want %d (%s)", got[slotMic].outPort, ids[tt.want], tt.channels[tt.want])
			}
		})
	}
}

func TestDesiredIgnoresMonitorAndInputPortsForMic(t *testing.T) {
	b := newBuilder()
	b.self()
	src := b.node("mic")
	b.port(src, "monitor_MONO", "out", "MONO", true) // monitor: not a capture port
	b.port(src, "input_MONO", "in", "MONO", false)   // wrong direction
	want := b.port(src, "capture_FL", "out", "FL", false)
	b.g.setDefault("default.audio.source", `{"name":"mic"}`)

	if got := b.g.desired("ptah-1", "", "")[slotMic].outPort; got != want {
		t.Errorf("mic <- %d, want %d", got, want)
	}
}

// Virtual sources (Audio/Source/Virtual) flag their capture outputs as
// monitor ports; with nothing else to pick, the mic must use them.
func TestDesiredVirtualSourceMonitorOutputs(t *testing.T) {
	b := newBuilder()
	b.self()
	src := b.node("virt")
	b.port(src, "input_MONO", "in", "MONO", false)
	want := b.port(src, "capture_MONO", "out", "MONO", true)
	b.g.setDefault("default.audio.source", `{"name":"virt"}`)

	if got := b.g.desired("ptah-1", "", "")[slotMic].outPort; got != want {
		t.Errorf("mic <- %d, want %d", got, want)
	}
}

func TestDesiredFollowsDefaultChange(t *testing.T) {
	b := newBuilder()
	b.self()
	b.stereoSink("speakers")
	_, hFL, hFR := b.stereoSink("headset")
	b.g.setDefault("default.audio.sink", `{"name":"speakers"}`)
	before := b.g.desired("ptah-1", "", "")

	b.g.setDefault("default.audio.sink", `{"name":"headset"}`)
	after := b.g.desired("ptah-1", "", "")
	if after[slotFL].outPort != hFL || after[slotFR].outPort != hFR {
		t.Errorf("after switch: FL<-%d FR<-%d, want %d, %d", after[slotFL].outPort, after[slotFR].outPort, hFL, hFR)
	}
	if before == after {
		t.Error("links did not change with the default")
	}
}

func TestDesiredPinWinsOverDefault(t *testing.T) {
	b := newBuilder()
	b.self()
	b.stereoSink("speakers")
	_, pFL, _ := b.stereoSink("pinned")
	b.g.setDefault("default.audio.sink", `{"name":"speakers"}`)

	if got := b.g.desired("ptah-1", "pinned", "")[slotFL].outPort; got != pFL {
		t.Errorf("FL <- %d, want pinned %d", got, pFL)
	}
}

func TestDesiredEmptyCases(t *testing.T) {
	t.Run("self not registered yet", func(t *testing.T) {
		b := newBuilder()
		b.stereoSink("spk")
		b.g.setDefault("default.audio.sink", `{"name":"spk"}`)
		if got := b.g.desired("ptah-1", "", ""); got != ([numSlots]link{}) {
			t.Errorf("got %+v, want no links", got)
		}
	})
	t.Run("self ports not registered yet", func(t *testing.T) {
		b := newBuilder()
		b.node("ptah-1")
		b.stereoSink("spk")
		b.g.setDefault("default.audio.sink", `{"name":"spk"}`)
		if got := b.g.desired("ptah-1", "", ""); got != ([numSlots]link{}) {
			t.Errorf("got %+v, want no links", got)
		}
	})
	t.Run("default names a missing node", func(t *testing.T) {
		b := newBuilder()
		b.self()
		b.g.setDefault("default.audio.sink", `{"name":"gone"}`)
		if got := b.g.desired("ptah-1", "", ""); got != ([numSlots]link{}) {
			t.Errorf("got %+v, want no links", got)
		}
	})
	t.Run("never links to itself", func(t *testing.T) {
		b := newBuilder()
		b.self()
		b.g.setDefault("default.audio.sink", `{"name":"ptah-1"}`)
		b.g.setDefault("default.audio.source", `{"name":"ptah-1"}`)
		if got := b.g.desired("ptah-1", "", ""); got != ([numSlots]link{}) {
			t.Errorf("got %+v, want no links", got)
		}
	})
	t.Run("removed device drops its links", func(t *testing.T) {
		b := newBuilder()
		b.self()
		sink, fl, fr := b.stereoSink("spk")
		b.g.setDefault("default.audio.sink", `{"name":"spk"}`)
		for _, id := range []uint32{fl, fr, sink} {
			b.g.remove(id)
		}
		if got := b.g.desired("ptah-1", "", ""); got != ([numSlots]link{}) {
			t.Errorf("got %+v, want no links", got)
		}
	})
}
