package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"log/slog"
	"net"
	"net/netip"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/flow"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/flow/pbflow"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/flowauth"
)

// nodeAddrs maps the addresses an agent's connection can come from to the
// node's name, so a record can be placed on the node whose agent sent it.
// Those are the node's InternalIP addresses and, for each of its OVN pod
// subnets, the management-port address (the subnet's network address + 2,
// ovn-k8s-mp0): a host-network agent that reaches a pod or a ClusterIP
// leaves through that port. Any other pod-subnet address is an ordinary pod
// and maps to no node. It is safe for concurrent use.
type nodeAddrs struct {
	mu     sync.RWMutex
	byAddr map[netip.Addr]string
	byNode map[string][]netip.Addr
}

func newNodeAddrs() *nodeAddrs {
	return &nodeAddrs{byAddr: map[netip.Addr]string{}, byNode: map[string][]netip.Addr{}}
}

func (n *nodeAddrs) set(node string, addrs []netip.Addr, subnets []netip.Prefix) {
	for _, p := range subnets {
		if mp := managementPort(p); mp.IsValid() {
			addrs = append(addrs, mp)
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, a := range n.byNode[node] {
		delete(n.byAddr, a)
	}
	n.byNode[node] = addrs
	for _, a := range addrs {
		n.byAddr[a] = node
	}
}

// managementPort is OVN-Kubernetes' ovn-k8s-mp0 address in a node pod
// subnet: the network address + 2. It is invalid when the subnet is too
// small to hold it.
func managementPort(p netip.Prefix) netip.Addr {
	a := p.Masked().Addr().Next().Next()
	if !p.Contains(a) {
		return netip.Addr{}
	}
	return a
}

func (n *nodeAddrs) remove(node string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, a := range n.byNode[node] {
		delete(n.byAddr, a)
	}
	delete(n.byNode, node)
}

// names lists the known nodes.
func (n *nodeAddrs) names() []string {
	n.mu.RLock()
	defer n.mu.RUnlock()
	out := make([]string, 0, len(n.byNode))
	for name := range n.byNode {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func (n *nodeAddrs) lookup(a netip.Addr) (string, bool) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	node, ok := n.byAddr[a]
	return node, ok
}

// A record whose end time is outside [now-maxRecordAge, now+maxRecordAhead]
// is dropped: a late or forged time must not rewrite old minutes.
const (
	maxRecordAge   = 10 * time.Minute
	maxRecordAhead = time.Minute
)

// receiver is the agent's gRPC Collector service. Agents run on the host
// network, so the connection's peer address is the sending node's address,
// and the node is taken from it, not from what the record says.
type receiver struct {
	pbflow.UnimplementedCollectorServer
	nodes *nodeAddrs
	sink  func([]flow.Record)
	now   func() time.Time // nil means time.Now
	// agentReady says whether the node has a Ready flow-agent pod. Records
	// from a node without one are refused (ruling 14). nil refuses all.
	agentReady func(node string) bool
	// mtls says the node is taken from the verified client certificate, never
	// from the peer address. caPool is the CA that signed it.
	mtls   bool
	caPool *x509.CertPool

	unknown       atomic.Uint64 // dropped: the peer address is no node's
	agentMismatch atomic.Uint64 // dropped: the record's agent address is not the peer's
	outOfRange    atomic.Uint64 // dropped: no end time, or one too old or in the future
	undecoded     atomic.Uint64 // dropped: no usable addresses
	agentNotReady atomic.Uint64 // dropped: the node has no Ready agent pod
	loggedMu      sync.Mutex
	loggedIPs     map[netip.Addr]bool
	// logNow and logWindow pace the mTLS drop log; nil and 0 mean time.Now
	// and one minute.
	logNow    func() time.Time
	logWindow time.Duration
	dropLogs  map[dropKey]*dropLogState
}

// Send decodes a batch of agent records and hands them to the sink.
func (r *receiver) Send(ctx context.Context, in *pbflow.Records) (*pbflow.CollectorReply, error) {
	if r.mtls {
		return r.sendMTLS(ctx, in)
	}
	entries := in.GetEntries()
	from, ok := peerAddr(ctx)
	node := ""
	if ok {
		node, ok = r.nodes.lookup(from)
	}
	if !ok {
		r.unknown.Add(uint64(len(entries)))
		r.logOnce(from, "dropping records from a peer that is no known node")
		return &pbflow.CollectorReply{}, nil
	}
	if r.agentReady == nil || !r.agentReady(node) {
		r.agentNotReady.Add(uint64(len(entries)))
		r.logOnce(from, "dropping records from a node that has no Ready flow agent")
		return &pbflow.CollectorReply{}, nil
	}
	now := time.Now()
	if r.now != nil {
		now = r.now()
	}
	out := make([]flow.Record, 0, len(entries))
	for _, p := range entries {
		// The agent names its node's address. It must be the same node as the
		// connection's; the two addresses differ when the agent left through
		// the management port.
		agent, _ := pbAddr(p.GetAgentIp())
		if !r.sameNode(agent, from, node) {
			r.agentMismatch.Add(1)
			r.logOnce(agent, "dropping records whose agent address is not the sending node's")
			continue
		}
		rec, ok := r.decodeIn(p, now)
		if !ok {
			continue
		}
		rec.Node = node
		out = append(out, rec)
	}
	if len(out) > 0 {
		r.sink(out)
	}
	return &pbflow.CollectorReply{}, nil
}

// decodeIn checks a record's end time and decodes it, counting a drop.
func (r *receiver) decodeIn(p *pbflow.Record, now time.Time) (flow.Record, bool) {
	end := p.GetTimeFlowEnd()
	if end == nil || end.AsTime().Before(now.Add(-maxRecordAge)) || end.AsTime().After(now.Add(maxRecordAhead)) {
		r.outOfRange.Add(1)
		return flow.Record{}, false
	}
	rec, ok := decodeRecord(p)
	if !ok {
		r.undecoded.Add(1)
	}
	return rec, ok
}

// sendMTLS handles a batch on a connection whose client certificate the TLS
// layer has verified. The node is the certificate's, never the peer address's.
// A record must still name an agent address that belongs to that node.
func (r *receiver) sendMTLS(ctx context.Context, in *pbflow.Records) (*pbflow.CollectorReply, error) {
	entries := in.GetEntries()
	node, err := r.certNode(ctx)
	if err != nil {
		r.unknown.Add(uint64(len(entries)))
		return nil, status.Error(codes.Unauthenticated, "no valid agent certificate")
	}
	if r.agentReady == nil || !r.agentReady(node) {
		r.agentNotReady.Add(uint64(len(entries)))
		r.logDrop(node, "agentNotReady", "dropping records from a node that has no Ready flow agent", "")
		return &pbflow.CollectorReply{}, nil
	}
	now := time.Now()
	if r.now != nil {
		now = r.now()
	}
	out := make([]flow.Record, 0, len(entries))
	for _, p := range entries {
		agent, _ := pbAddr(p.GetAgentIp())
		if n, known := r.nodes.lookup(agent); !known || n != node {
			r.agentMismatch.Add(1)
			r.logDrop(node, "agentMismatch", "dropping records whose agent address is not the certificate's node", agent.String())
			continue
		}
		rec, ok := r.decodeIn(p, now)
		if !ok {
			continue
		}
		rec.Node = node
		out = append(out, rec)
	}
	if len(out) > 0 {
		r.sink(out)
	}
	return &pbflow.CollectorReply{}, nil
}

// certNode is the node named by the connection's verified client certificate.
func (r *receiver) certNode(ctx context.Context) (string, error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return "", status.Error(codes.Unauthenticated, "no peer")
	}
	ti, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(ti.State.PeerCertificates) == 0 {
		return "", status.Error(codes.Unauthenticated, "no client certificate")
	}
	// Certificate life is judged by the real clock; r.now only moves the window
	// for record times.
	return flowauth.NodeFromCert(ti.State.PeerCertificates[0], r.caPool, time.Now())
}

// mtlsServerConfig is the gRPC server's TLS setup in mtls mode: TLS 1.3, and a
// client certificate signed by the CA is required.
func mtlsServerConfig(getCert func(*tls.ClientHelloInfo) (*tls.Certificate, error), clientCAs *x509.CertPool) *tls.Config {
	return &tls.Config{
		MinVersion:     tls.VersionTLS13,
		GetCertificate: getCert,
		ClientAuth:     tls.RequireAndVerifyClientCert,
		ClientCAs:      clientCAs,
	}
}

func (r *receiver) sameNode(agent, from netip.Addr, node string) bool {
	if agent == from {
		return true
	}
	n, ok := r.nodes.lookup(agent)
	return ok && n == node
}

// peerAddr is the address the gRPC connection came from.
func peerAddr(ctx context.Context) (netip.Addr, bool) {
	p, ok := peer.FromContext(ctx)
	if !ok || p.Addr == nil {
		return netip.Addr{}, false
	}
	if t, ok := p.Addr.(*net.TCPAddr); ok {
		a, ok := netip.AddrFromSlice(t.IP)
		return a.Unmap(), ok
	}
	ap, err := netip.ParseAddrPort(p.Addr.String())
	if err != nil {
		return netip.Addr{}, false
	}
	return ap.Addr().Unmap(), true
}

// logOnce logs a drop reason once per address, so a misbehaving sender
// cannot flood the log.
func (r *receiver) logOnce(a netip.Addr, msg string) {
	r.loggedMu.Lock()
	defer r.loggedMu.Unlock()
	if r.loggedIPs == nil {
		r.loggedIPs = map[netip.Addr]bool{}
	}
	if len(r.loggedIPs) < 1024 && !r.loggedIPs[a] {
		r.loggedIPs[a] = true
		slog.Warn(msg, "address", a.String())
	}
}

// dropKey names one kind of drop for one authenticated node. Both parts are
// bounded: nodes by the CA's certificates, reasons by the code. Nothing the
// sender writes in a record is part of it.
type dropKey struct{ node, reason string }

type dropLogState struct {
	last    time.Time
	pending uint64 // dropped since the last line, this record included
}

const defaultDropLogWindow = time.Minute

// logDrop counts one dropped record and writes at most one line per node and
// reason per window. The line says how many records were dropped since the
// previous one, which node's certificate sent them and, for the first record
// of the window, the agent address that record claimed.
func (r *receiver) logDrop(node, reason, msg, claimed string) {
	now := time.Now()
	if r.logNow != nil {
		now = r.logNow()
	}
	window := r.logWindow
	if window <= 0 {
		window = defaultDropLogWindow
	}
	r.loggedMu.Lock()
	if r.dropLogs == nil {
		r.dropLogs = map[dropKey]*dropLogState{}
	}
	k := dropKey{node, reason}
	st := r.dropLogs[k]
	if st == nil {
		st = &dropLogState{}
		r.dropLogs[k] = st
	}
	st.pending++
	if !st.last.IsZero() && now.Sub(st.last) < window {
		r.loggedMu.Unlock()
		return
	}
	n := st.pending
	st.last, st.pending = now, 0
	r.loggedMu.Unlock()
	slog.Warn(msg, "node", node, "agent", claimed, "dropped", int64(n))
}

// decodeRecord turns an agent record into a flow.Record, without its node.
// The caller has checked the end time.
func decodeRecord(p *pbflow.Record) (flow.Record, bool) {
	src, ok1 := pbAddr(p.GetNetwork().GetSrcAddr())
	dst, ok2 := pbAddr(p.GetNetwork().GetDstAddr())
	if !ok1 || !ok2 {
		return flow.Record{}, false
	}
	tr := p.GetTransport()
	rec := flow.Record{
		End:     p.GetTimeFlowEnd().AsTime().UTC(),
		Src:     src,
		Dst:     dst,
		SrcPort: uint16(tr.GetSrcPort()),
		DstPort: uint16(tr.GetDstPort()),
		Proto:   uint8(tr.GetProtocol()),
		Bytes:   p.GetBytes(),
		Packets: p.GetPackets(),
	}
	for _, d := range p.GetDupList() {
		if d.GetInterface() != "" {
			rec.Interfaces = append(rec.Interfaces, d.GetInterface())
		}
	}
	if len(rec.Interfaces) == 0 && p.GetInterface() != "" {
		rec.Interfaces = []string{p.GetInterface()}
	}
	return rec, true
}

// pbAddr reads the agent's address encoding: IPv4 as a big-endian 32-bit
// number, IPv6 as 16 bytes. IPv4-mapped IPv6 addresses become plain IPv4.
func pbAddr(ip *pbflow.IP) (netip.Addr, bool) {
	switch f := ip.GetIpFamily().(type) {
	case *pbflow.IP_Ipv4:
		n := f.Ipv4
		return netip.AddrFrom4([4]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}), true
	case *pbflow.IP_Ipv6:
		a, ok := netip.AddrFromSlice(f.Ipv6)
		return a.Unmap(), ok
	}
	return netip.Addr{}, false
}
