package pw

import (
	"encoding/json"
	"sort"
)

// Our filter's input ports. The C side creates them in this order and the
// ring buffer interleaves them the same way.
const (
	slotMic = iota
	slotFL
	slotFR
	numSlots
)

var slotPortNames = [numSlots]string{"mic", "system_FL", "system_FR"}

type gnode struct {
	id    uint32
	name  string
	class string
}

type gport struct {
	id      uint32
	node    uint32
	name    string
	dir     string // "in" or "out"
	channel string // audio.channel, e.g. "FL", "MONO"
	monitor bool
}

// link is one desired connection into our filter. The zero value means "no
// link".
type link struct {
	outNode, outPort uint32
	inNode, inPort   uint32
}

// graph mirrors the part of the PipeWire registry ptah cares about. It is
// pure Go so the linking policy can be tested without a daemon.
type graph struct {
	nodes         map[uint32]gnode
	ports         map[uint32]gport
	defaultSink   string // node.name from default.audio.sink
	defaultSource string // node.name from default.audio.source
}

func newGraph() *graph {
	return &graph{nodes: map[uint32]gnode{}, ports: map[uint32]gport{}}
}

func (g *graph) remove(id uint32) {
	delete(g.nodes, id)
	delete(g.ports, id)
}

// setDefault applies a "default" metadata property. value is JSON such as
// {"name":"alsa_output..."}; an empty or unparsable value clears the key.
func (g *graph) setDefault(key, value string) {
	var v struct {
		Name string `json:"name"`
	}
	if value != "" {
		_ = json.Unmarshal([]byte(value), &v)
	}
	switch key {
	case "default.audio.sink":
		g.defaultSink = v.Name
	case "default.audio.source":
		g.defaultSource = v.Name
	case "": // all keys cleared
		g.defaultSink, g.defaultSource = "", ""
	}
}

func (g *graph) nodeByName(name string) (gnode, bool) {
	if name == "" {
		return gnode{}, false
	}
	for _, n := range g.nodes {
		if n.name == name {
			return n, true
		}
	}
	return gnode{}, false
}

// portsOf returns the ports of node in direction dir, ordered by id.
func (g *graph) portsOf(node uint32, dir string, monitor bool) []gport {
	var ps []gport
	for _, p := range g.ports {
		if p.node == node && p.dir == dir && p.monitor == monitor {
			ps = append(ps, p)
		}
	}
	sort.Slice(ps, func(i, j int) bool { return ps[i].id < ps[j].id })
	return ps
}

// targets resolves which sink and source to record. A pinned name wins over
// the default.
func (g *graph) targets(sinkPin, sourcePin string) (sink, source string) {
	sink, source = g.defaultSink, g.defaultSource
	if sinkPin != "" {
		sink = sinkPin
	}
	if sourcePin != "" {
		source = sourcePin
	}
	return sink, source
}

// desired computes the link into each of our ports.
//
//   - system_FL/system_FR take the sink's FL/FR monitor ports. A mono sink
//     feeds both; a sink without FL/FR labels gives its first two monitor
//     ports. Extra channels (surround) are ignored.
//   - mic takes one output port of the source: MONO, else FL, else the
//     first. Non-monitor outputs are preferred; a source with only
//     monitor-flagged outputs (virtual sources) uses those. One port only:
//     a port fed by two links would be summed, which doubles the level of
//     the usual mono-duplicated-to-stereo microphone.
//
// A slot with nothing to link stays zero.
func (g *graph) desired(self, sinkPin, sourcePin string) [numSlots]link {
	var out [numSlots]link
	me, ok := g.nodeByName(self)
	if !ok {
		return out
	}
	var in [numSlots]gport
	have := false
	for _, p := range g.portsOf(me.id, "in", false) {
		for s, name := range slotPortNames {
			if p.name == name {
				in[s] = p
				have = true
			}
		}
	}
	if !have {
		return out
	}

	connect := func(s int, src gport) {
		if in[s].id != 0 && src.id != 0 {
			out[s] = link{outNode: src.node, outPort: src.id, inNode: me.id, inPort: in[s].id}
		}
	}

	sinkName, sourceName := g.targets(sinkPin, sourcePin)

	if sink, ok := g.nodeByName(sinkName); ok && sink.id != me.id {
		mon := g.portsOf(sink.id, "out", true)
		var fl, fr gport
		for _, p := range mon {
			switch p.channel {
			case "FL":
				fl = p
			case "FR":
				fr = p
			case "MONO":
				if fl.id == 0 {
					fl = p
				}
				if fr.id == 0 {
					fr = p
				}
			}
		}
		if fl.id == 0 && fr.id == 0 && len(mon) > 0 {
			fl, fr = mon[0], mon[0]
			if len(mon) > 1 {
				fr = mon[1]
			}
		}
		connect(slotFL, fl)
		connect(slotFR, fr)
	}

	if src, ok := g.nodeByName(sourceName); ok && src.id != me.id {
		caps := g.portsOf(src.id, "out", false)
		if len(caps) == 0 {
			// Virtual sources (Audio/Source/Virtual, e.g. noise-suppression
			// filters) flag their only outputs as monitor ports.
			caps = g.portsOf(src.id, "out", true)
		}
		var pick gport
		for _, want := range []string{"MONO", "FL"} {
			for _, p := range caps {
				if pick.id == 0 && p.channel == want {
					pick = p
				}
			}
		}
		if pick.id == 0 && len(caps) > 0 {
			pick = caps[0]
		}
		connect(slotMic, pick)
	}
	return out
}
