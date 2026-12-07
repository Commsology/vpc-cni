package flow

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"sort"
	"sync"
	"time"
)

// Gap reasons.
const (
	ReasonNotReady = "agent not ready"
	ReasonNoAgent  = "no agent"
	ReasonSilent   = "agent sends nothing"
	// ReasonCollectorDown is a restart: from the collector's last heartbeat
	// to the moment it took records again.
	ReasonCollectorDown = "collector not running"
)

// SilenceAfter is how long a Ready agent on a node with a managed VM may send
// no record before the node counts as a gap.
const SilenceAfter = 3 * time.Minute

// Gap is a period in which a worker's traffic was not (or may not have been)
// counted.
type Gap struct {
	Node   string    `json:"node"`
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Reason string    `json:"reason"`
}

// event kinds in the coverage file.
const (
	evSeen   = "seen"
	evReady  = "ready"
	evVM     = "vm"
	evSilent = "silent"
	evRec    = "rec"
	evGone   = "gone"
	evBeat   = "beat" // the collector was running; no node
	evDown   = "down" // the collector was not running from T to To
)

type covEvent struct {
	T    time.Time `json:"t"`
	Node string    `json:"node"`
	Kind string    `json:"kind"`
	On   bool      `json:"on,omitempty"`
	// To ends a "silent" event that began at T.
	To time.Time `json:"to,omitempty"`
}

type nodeCov struct {
	events      []covEvent // seen, ready and silent events, in order
	seen        bool
	ready       bool
	readyKnown  bool // AgentReady has been called at least once
	readyAt     time.Time
	vm          bool
	vmAt        time.Time
	lastRec     time.Time
	lastPersist time.Time  // when a record time was last written
	silentEnd   []covEvent // silences a record ended
	down        []covEvent // collector restarts
	gone        bool       // the node was removed; nothing is tracked until it is seen again
}

// Coverage tracks which workers had no working agent, so missing data is never
// shown as quiet traffic. State changes are appended to a JSON-lines file and
// replayed on open. Record arrivals are kept in memory only, except that a
// silence ended by a record is stored as a gap. It is safe for concurrent use.
type Coverage struct {
	mu    sync.Mutex
	f     *os.File
	nodes map[string]*nodeCov
	err   error // first write error
	// lastBeat is the newest collector heartbeat in the file.
	lastBeat time.Time
}

// OpenCoverage opens (creating if needed) the coverage file and replays it.
func OpenCoverage(path string) (*Coverage, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	if err := endWithNewline(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	c := &Coverage{f: f, nodes: map[string]*nodeCov{}}
	// endWithNewline may have moved the offset; O_APPEND still writes at the end.
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, err
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var e covEvent
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue // a torn last line from a crash
		}
		c.apply(e)
	}
	if err := sc.Err(); err != nil {
		_ = f.Close()
		return nil, err
	}
	return c, nil
}

// endWithNewline makes sure a torn last line cannot swallow the next event.
func endWithNewline(f *os.File) error {
	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return err
	}
	var b [1]byte
	if _, err := f.ReadAt(b[:], st.Size()-1); err != nil {
		return err
	}
	if b[0] == '\n' {
		return nil
	}
	_, err = f.Write([]byte{'\n'})
	return err
}

// Close closes the file.
func (c *Coverage) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.f.Close()
}

// Err returns the first error writing the file, if any.
func (c *Coverage) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *Coverage) node(name string) *nodeCov {
	n := c.nodes[name]
	if n == nil {
		n = &nodeCov{}
		c.nodes[name] = n
	}
	return n
}

// apply changes in-memory state. It reports whether the event changed anything.
func (c *Coverage) apply(e covEvent) bool {
	if e.Kind == evBeat {
		if !e.T.After(c.lastBeat) {
			return false
		}
		c.lastBeat = e.T
		return true
	}
	n := c.node(e.Node)
	switch e.Kind {
	case evSeen:
		if n.seen && !n.gone {
			return false
		}
		n.seen, n.gone = true, false
	case evGone:
		if n.gone {
			return false
		}
		n.gone = true
		n.seen, n.ready, n.readyKnown, n.vm = false, false, false, false
	case evReady:
		if n.gone || (n.readyKnown && n.ready == e.On) {
			return false
		}
		if !n.seen {
			n.seen = true
			n.events = append(n.events, covEvent{T: e.T, Node: e.Node, Kind: evSeen})
		}
		n.ready, n.readyKnown = e.On, true
		n.readyAt = e.T
	case evVM:
		if n.gone || n.vm == e.On {
			return false
		}
		n.vm = e.On
		n.vmAt = e.T
		return true
	case evRec:
		if e.T.After(n.lastRec) {
			n.lastRec = e.T
		}
		if e.T.After(n.lastPersist) {
			n.lastPersist = e.T
		}
		return true
	case evSilent:
		n.silentEnd = append(n.silentEnd, e)
		return true
	case evDown:
		n.down = append(n.down, e)
		// The restart is accounted for up to its end, so it is not a silence too.
		if e.To.After(n.lastRec) {
			n.lastRec = e.To
		}
		return true
	default:
		return false
	}
	n.events = append(n.events, e)
	return true
}

func (c *Coverage) record(e covEvent) {
	if !c.apply(e) {
		return
	}
	b, _ := json.Marshal(e)
	if _, err := c.f.Write(append(b, '\n')); err != nil && c.err == nil {
		c.err = err
	}
}

// NodeSeen says a worker exists.
func (c *Coverage) NodeSeen(node string, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.record(covEvent{T: at.UTC(), Node: node, Kind: evSeen})
}

// AgentReady says whether the node's agent is Ready.
func (c *Coverage) AgentReady(node string, ready bool, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at = at.UTC()
	if !ready {
		c.closeSilence(node, at)
	}
	c.record(covEvent{T: at, Node: node, Kind: evReady, On: ready})
}

// HasManagedVM says whether the node runs a managed VM.
func (c *Coverage) HasManagedVM(node string, has bool, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at = at.UTC()
	if !has {
		c.closeSilence(node, at)
	}
	c.record(covEvent{T: at, Node: node, Kind: evVM, On: has})
}

// closeSilence stores, as a gap, the silence of a Ready agent on a node with a
// managed VM up to at. Call it before the node stops being Ready or loses its
// VM, after which the silence rule no longer applies.
func (c *Coverage) closeSilence(node string, at time.Time) {
	n := c.nodes[node]
	if n == nil || !n.ready || !n.vm {
		return
	}
	if base := n.silenceBase(); at.Sub(base) > SilenceAfter {
		c.record(covEvent{T: base, To: at, Node: node, Kind: evSilent})
		n.lastRec = at // the silence is accounted for up to here
	}
}

// silenceBase is when the current silence began: the latest of the agent
// becoming Ready, the node getting a VM, and the last record.
func (n *nodeCov) silenceBase() time.Time {
	b := n.readyAt
	if n.vmAt.After(b) {
		b = n.vmAt
	}
	if n.lastRec.After(b) {
		b = n.lastRec
	}
	return b
}

// RecordFrom notes that a record arrived from the node's agent.
func (c *Coverage) RecordFrom(node string, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at = at.UTC()
	n := c.node(node)
	if n.ready && n.vm {
		if base := n.silenceBase(); at.Sub(base) > SilenceAfter {
			c.record(covEvent{T: base, To: at, Node: node, Kind: evSilent})
		}
	}
	if at.After(n.lastRec) {
		n.lastRec = at
	}
	// Persist the record time at most once a minute per node, so a restart
	// does not forget or invent silence.
	if at.Sub(n.lastPersist) >= time.Minute {
		c.record(covEvent{T: at, Node: node, Kind: evRec})
	}
}

// Gaps lists, for the window [from, to], every period in which a worker had no
// working agent. A Ready agent that has sent nothing for SilenceAfter from a
// node with a managed VM counts as a gap up to `to`.
func (c *Coverage) Gaps(from, to time.Time) []Gap {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []Gap
	add := func(node string, a, b time.Time, reason string) {
		if a.Before(from) {
			a = from
		}
		if b.After(to) {
			b = to
		}
		if b.After(a) {
			out = append(out, Gap{Node: node, From: a.UTC(), To: b.UTC(), Reason: reason})
		}
	}
	for name, n := range c.nodes {
		reason := ""
		var start time.Time
		for _, e := range n.events {
			next := ""
			switch {
			case e.Kind == evSeen:
				next = ReasonNoAgent
			case e.Kind == evReady && !e.On:
				next = ReasonNotReady
			}
			if next == reason {
				continue
			}
			if reason != "" {
				add(name, start, e.T, reason)
			}
			reason, start = next, e.T
		}
		if reason != "" {
			add(name, start, to, reason)
		}
		for _, s := range n.silentEnd {
			add(name, s.T, s.To, ReasonSilent)
		}
		for _, d := range n.down {
			add(name, d.T, d.To, ReasonCollectorDown)
		}
		if n.ready && n.vm {
			if base := n.silenceBase(); to.Sub(base) > SilenceAfter {
				add(name, base, to, ReasonSilent)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Node != out[j].Node {
			return out[i].Node < out[j].Node
		}
		return out[i].From.Before(out[j].From)
	})
	return out
}

// Ready reports whether the node's agent is Ready as far as coverage knows,
// including state replayed from the file.
func (c *Coverage) Ready(node string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.nodes[node]
	return n != nil && n.ready
}

// Heartbeat says the collector is running. The collector calls it at each
// flush, so a restart shows as a gap from the last one.
func (c *Coverage) Heartbeat(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.record(covEvent{T: at.UTC(), Kind: evBeat})
}

// CollectorStarted says the collector takes records again from at. Every
// tracked node gets a gap from the last heartbeat to at: nothing was counted
// in that time. A file with no heartbeat (a first start) records nothing.
func (c *Coverage) CollectorStarted(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at = at.UTC()
	if !c.lastBeat.IsZero() && at.After(c.lastBeat) {
		names := make([]string, 0, len(c.nodes))
		for name, n := range c.nodes {
			if n.seen && !n.gone {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		for _, name := range names {
			c.record(covEvent{T: c.lastBeat, To: at, Node: name, Kind: evDown})
		}
	}
	c.record(covEvent{T: at, Kind: evBeat})
}

// NodeGone says the worker was removed. Its gaps before at stay; it reports
// none after at unless it is seen again.
func (c *Coverage) NodeGone(node string, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at = at.UTC()
	c.closeSilence(node, at)
	c.record(covEvent{T: at, Node: node, Kind: evGone})
}

// Nodes lists, in order, the workers coverage tracks: seen and not removed.
func (c *Coverage) Nodes() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for name, n := range c.nodes {
		if n.seen && !n.gone {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}
