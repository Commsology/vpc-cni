package flow

import (
	"net/netip"
	"sort"
	"sync"
	"time"
)

// migrationSlack is how far either side of a node change a record still counts
// at the old or the new node. It covers a live migration, where both workers
// can see the VM's traffic for a short time.
const migrationSlack = 60 * time.Second

// VMIInterface is one network interface of a VM instance and its addresses.
type VMIInterface struct {
	Network string // NAD "ns/name"
	Addrs   []netip.Addr
}

// VMISnapshot is what the KubeVirt VM instance status says at one moment.
// VMRef.Network is empty here; each interface carries its own network.
// Node is empty when the VM runs nowhere.
type VMISnapshot struct {
	VMRef      VMRef
	Node       string
	Interfaces []VMIInterface
	At         time.Time
}

// span says which VM held an address on one network, and on which node, from
// one time to another. A zero to means it still does.
type span struct {
	ref      VMRef
	node     string
	from, to time.Time
}

func (s span) holds(at time.Time) bool {
	return !at.Before(s.from) && (s.to.IsZero() || at.Before(s.to))
}

// holdsNear is holds with the migration slack added to both ends.
func (s span) holdsNear(at time.Time) bool {
	if at.Before(s.from.Add(-migrationSlack)) {
		return false
	}
	return s.to.IsZero() || at.Before(s.to.Add(migrationSlack))
}

// overlaps reports whether the span, with the migration slack, touches [from, to).
func (s span) overlaps(from, to time.Time) bool {
	if !s.from.Add(-migrationSlack).Before(to) {
		return false
	}
	return s.to.IsZero() || s.to.Add(migrationSlack).After(from)
}

// Holder is a VM that held an address, and the node it ran on.
type Holder struct {
	Ref  VMRef
	Node string
}

// addrNet is one address on one network. An address has at most one holder
// per network at a time, but may be live on several networks at once.
type addrNet struct {
	addr    netip.Addr
	network string
}

// VMIndex answers which VMs held an address at a given time. It keeps history,
// so a record is named by the VM it belonged to when it was seen.
type VMIndex struct {
	mu    sync.RWMutex
	spans map[netip.Addr][]span // per address, all networks, oldest first
	byVM  map[vmKey][]addrNet
	// nodes is each VM's node history, kept with or without addresses.
	nodes map[vmKey][]span
}

type vmKey struct{ ns, name string }

// NewVMIndex returns an empty index.
func NewVMIndex() *VMIndex {
	return &VMIndex{
		spans: map[netip.Addr][]span{},
		byVM:  map[vmKey][]addrNet{},
		nodes: map[vmKey][]span{},
	}
}

// Observe records the current state of one VM. An address the VM no longer
// has is closed at s.At. An address that changes hands on its network, or
// moves node, is closed at s.At and reopened. The same address on another
// network is another holder and is left open.
func (x *VMIndex) Observe(s VMISnapshot) {
	x.mu.Lock()
	defer x.mu.Unlock()

	key := vmKey{s.VMRef.Namespace, s.VMRef.Name}
	x.setNode(key, s.Node, s.At)
	seen := map[addrNet]bool{}
	var held []addrNet
	if s.Node != "" {
		for _, ifc := range s.Interfaces {
			ref := VMRef{Namespace: s.VMRef.Namespace, Name: s.VMRef.Name, Network: ifc.Network, VVM: s.VMRef.VVM}
			for _, a := range ifc.Addrs {
				an := addrNet{a, ifc.Network}
				if !a.IsValid() || seen[an] {
					continue
				}
				seen[an] = true
				held = append(held, an)
				x.open(a, ref, s.Node, s.At)
			}
		}
	}
	for _, old := range x.byVM[key] {
		if !seen[old] {
			x.closeFor(old, key, s.At)
		}
	}
	x.byVM[key] = held
}

// setNode keeps the VM's node history ("" = runs nowhere). Call with x.mu held.
func (x *VMIndex) setNode(key vmKey, node string, at time.Time) {
	list := x.nodes[key]
	if n := len(list); n > 0 && list[n-1].to.IsZero() {
		if list[n-1].node == node {
			return
		}
		list[n-1].to = at
	}
	if node != "" {
		list = append(list, span{node: node, from: at})
	}
	x.nodes[key] = list
}

// open makes ref the holder of a on ref's network from at, unless it already
// is on that node. Call with x.mu held.
func (x *VMIndex) open(a netip.Addr, ref VMRef, node string, at time.Time) {
	list := x.spans[a]
	for i := range list {
		s := &list[i]
		if !s.to.IsZero() || s.ref.Network != ref.Network {
			continue
		}
		if s.ref == ref && s.node == node {
			return
		}
		s.to = at
	}
	x.spans[a] = append(list, span{ref: ref, node: node, from: at})
}

// closeFor ends the VM's open span at an address on a network. Call with
// x.mu held.
func (x *VMIndex) closeFor(an addrNet, key vmKey, at time.Time) {
	list := x.spans[an.addr]
	for i := range list {
		s := &list[i]
		if s.to.IsZero() && s.ref.Network == an.network && s.ref.Namespace == key.ns && s.ref.Name == key.name {
			s.to = at
		}
	}
}

// Forget ends every address the VM holds, and its node, at the given time.
// History before that time stays.
func (x *VMIndex) Forget(ns, name string, at time.Time) {
	x.mu.Lock()
	defer x.mu.Unlock()
	key := vmKey{ns, name}
	for _, an := range x.byVM[key] {
		x.closeFor(an, key, at)
	}
	delete(x.byVM, key)
	x.setNode(key, "", at)
}

// Lookup lists every VM that held a at the given time, one per network, in
// the order they took it.
func (x *VMIndex) Lookup(a netip.Addr, at time.Time) []Holder {
	x.mu.RLock()
	defer x.mu.RUnlock()
	var out []Holder
	for _, s := range x.spans[a] {
		if s.holds(at) {
			out = append(out, Holder{Ref: s.ref, Node: s.node})
		}
	}
	return out
}

// onNode lists the distinct VMs that held a on node at the given time. If
// none held it exactly then, it lists those that held it within 60 seconds,
// which covers a live migration. A VM seen again with another VVM flag is one
// VM, and the latest span names it.
func (x *VMIndex) onNode(a netip.Addr, node string, at time.Time) []VMRef {
	x.mu.RLock()
	defer x.mu.RUnlock()
	var exact, near []VMRef
	for _, s := range x.spans[a] {
		if s.node != node || !s.holdsNear(at) {
			continue
		}
		near = putRef(near, s.ref)
		if s.holds(at) {
			exact = putRef(exact, s.ref)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return near
}

// putRef adds r to list, replacing an entry for the same VM on the same network.
func putRef(list []VMRef, r VMRef) []VMRef {
	for i, x := range list {
		if x.Namespace == r.Namespace && x.Name == r.Name && x.Network == r.Network {
			list[i] = r
			return list
		}
	}
	return append(list, r)
}

// VMNodes lists, in order, the nodes that ran the VM at any time in [from,
// to), with the migration slack. The index knows only what it has seen since
// the collector started.
func (x *VMIndex) VMNodes(ns, name string, from, to time.Time) []string {
	x.mu.RLock()
	defer x.mu.RUnlock()
	var out []string
	for _, s := range x.nodes[vmKey{ns, name}] {
		if s.overlaps(from, to) && !containsString(out, s.node) {
			out = append(out, s.node)
		}
	}
	sort.Strings(out)
	return out
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
