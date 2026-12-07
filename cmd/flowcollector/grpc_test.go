package main

import (
	"context"
	"net"
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/flow"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/flow/pbflow"
)

func v4(s string) *pbflow.IP {
	a := netip.MustParseAddr(s).As4()
	return &pbflow.IP{IpFamily: &pbflow.IP_Ipv4{Ipv4: uint32(a[0])<<24 | uint32(a[1])<<16 | uint32(a[2])<<8 | uint32(a[3])}}
}

func v6(s string) *pbflow.IP {
	a := netip.MustParseAddr(s).As16()
	return &pbflow.IP{IpFamily: &pbflow.IP_Ipv6{Ipv6: a[:]}}
}

func testNode(name, internalIP string) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{
			{Type: corev1.NodeHostName, Address: name},
			{Type: corev1.NodeInternalIP, Address: internalIP},
		}},
	}
}

// peerListener makes every accepted connection appear to come from one
// address, as an agent on the host network of that node would.
type peerListener struct {
	net.Listener
	remote net.Addr
}

type peerConn struct {
	net.Conn
	remote net.Addr
}

func (c peerConn) RemoteAddr() net.Addr { return c.remote }

func (l peerListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return peerConn{Conn: c, remote: l.remote}, nil
}

// startReceiver serves the receiver over an in-process connection whose peer
// is peerIP, and returns a client for it.
func startReceiver(t *testing.T, r *receiver, peerIP string) pbflow.CollectorClient {
	t.Helper()
	buf := bufconn.Listen(1 << 20)
	lis := peerListener{Listener: buf, remote: &net.TCPAddr{IP: net.ParseIP(peerIP), Port: 40123}}
	srv := grpc.NewServer()
	pbflow.RegisterCollectorServer(srv, r)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return buf.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return pbflow.NewCollectorClient(conn)
}

func TestGRPC_DecodesAgentRecord(t *testing.T) {
	nodes := newNodeAddrs()
	nt := &nodeTracker{addrs: nodes, cov: openTestCoverage(t), now: time.Now}
	nt.upsert(testNode("n1", "10.240.0.21"))

	end := time.Date(2026, 10, 29, 12, 0, 7, 250_000_000, time.UTC)
	got := make(chan []flow.Record, 1)
	client := startReceiver(t, &receiver{nodes: nodes, agentReady: allReady, now: func() time.Time { return end.Add(5 * time.Second) },
		sink: func(r []flow.Record) { got <- r }}, "10.240.0.21")

	// The gate's tf-d -> tf-b record, reported by n1's agent.
	gate := &pbflow.Record{
		EthProtocol: 0x0800,
		TimeFlowEnd: timestamppb.New(end),
		Network:     &pbflow.Network{SrcAddr: v4("10.250.3.12"), DstAddr: v4("10.250.3.11")},
		Transport:   &pbflow.Transport{SrcPort: 53054, DstPort: 8080, Protocol: 6},
		Bytes:       1500,
		Packets:     3,
		AgentIp:     v4("10.240.0.21"),
		DupList:     []*pbflow.DupMapEntry{{Interface: "5f1d2c_3"}, {Interface: "9a8b7c_4"}},
	}
	// An IPv4 address carried as IPv4-mapped IPv6, with only the old
	// interface field.
	mapped := &pbflow.Record{
		EthProtocol: 0x86DD,
		TimeFlowEnd: timestamppb.New(end),
		Network:     &pbflow.Network{SrcAddr: v6("::ffff:198.51.100.73"), DstAddr: v6("::ffff:10.250.3.11")},
		Transport:   &pbflow.Transport{SrcPort: 55984, DstPort: 8080, Protocol: 6},
		Bytes:       60,
		Packets:     1,
		AgentIp:     v4("10.240.0.21"),
		Interface:   "5f1d2c_3",
	}
	// A record that names another agent than the connection it came on.
	stray := &pbflow.Record{
		TimeFlowEnd: timestamppb.New(end),
		Network:     &pbflow.Network{SrcAddr: v4("10.250.3.12"), DstAddr: v4("10.250.3.11")},
		Transport:   &pbflow.Transport{SrcPort: 1, DstPort: 2, Protocol: 17},
		AgentIp:     v4("10.240.0.99"),
	}
	if _, err := client.Send(context.Background(), &pbflow.Records{Entries: []*pbflow.Record{gate, mapped, stray}}); err != nil {
		t.Fatal(err)
	}

	var recs []flow.Record
	select {
	case recs = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("no records reached the sink")
	}
	if len(recs) != 2 {
		t.Fatalf("want 2 records (mismatched agent dropped), got %d: %+v", len(recs), recs)
	}
	r := recs[0]
	want := flow.Record{
		Node: "n1", End: end,
		Src: netip.MustParseAddr("10.250.3.12"), Dst: netip.MustParseAddr("10.250.3.11"),
		SrcPort: 53054, DstPort: 8080, Proto: 6, Bytes: 1500, Packets: 3,
	}
	if r.Node != want.Node || !r.End.Equal(want.End) || r.Src != want.Src || r.Dst != want.Dst ||
		r.SrcPort != want.SrcPort || r.DstPort != want.DstPort || r.Proto != want.Proto ||
		r.Bytes != want.Bytes || r.Packets != want.Packets {
		t.Errorf("decoded = %+v, want %+v", r, want)
	}
	if len(r.Interfaces) != 2 || r.Interfaces[0] != "5f1d2c_3" || r.Interfaces[1] != "9a8b7c_4" {
		t.Errorf("Interfaces = %v", r.Interfaces)
	}
	m := recs[1]
	if m.Src != netip.MustParseAddr("198.51.100.73") || m.Dst != netip.MustParseAddr("10.250.3.11") {
		t.Errorf("mapped addresses = %v -> %v, want plain IPv4", m.Src, m.Dst)
	}
	if len(m.Interfaces) != 1 || m.Interfaces[0] != "5f1d2c_3" {
		t.Errorf("mapped Interfaces = %v", m.Interfaces)
	}
}

// sendAndCollect sends one batch and returns what reached the sink, or nil.
func sendAndCollect(t *testing.T, r *receiver, peerIP string, recs ...*pbflow.Record) []flow.Record {
	t.Helper()
	got := make(chan []flow.Record, 1)
	r.sink = func(x []flow.Record) { got <- x }
	client := startReceiver(t, r, peerIP)
	if _, err := client.Send(context.Background(), &pbflow.Records{Entries: recs}); err != nil {
		t.Fatal(err)
	}
	select {
	case x := <-got:
		return x
	case <-time.After(300 * time.Millisecond):
		return nil
	}
}

func simpleRecord(agentIP string, end time.Time) *pbflow.Record {
	r := &pbflow.Record{
		Network:   &pbflow.Network{SrcAddr: v4("10.250.3.12"), DstAddr: v4("10.250.3.11")},
		Transport: &pbflow.Transport{SrcPort: 53054, DstPort: 8080, Protocol: 6},
		Bytes:     100, Packets: 1,
		AgentIp: v4(agentIP),
	}
	if !end.IsZero() {
		r.TimeFlowEnd = timestamppb.New(end)
	}
	return r
}

func TestGRPC_NodeFromPeerNotAgentIP(t *testing.T) {
	nodes := newNodeAddrs()
	nt := &nodeTracker{addrs: nodes, cov: openTestCoverage(t), now: time.Now}
	nt.upsert(testNode("n1", "10.240.0.21"))
	nt.upsert(testNode("n2", "10.240.0.22"))
	now := t0
	r := &receiver{nodes: nodes, agentReady: allReady, now: func() time.Time { return now }}

	// n2's connection carries one honest record and one claiming to be n1's.
	got := sendAndCollect(t, r, "10.240.0.22", simpleRecord("10.240.0.22", now), simpleRecord("10.240.0.21", now))
	if len(got) != 1 || got[0].Node != "n2" {
		t.Errorf("records = %+v, want one, on n2", got)
	}
	if n := r.agentMismatch.Load(); n != 1 {
		t.Errorf("agentMismatch = %d, want 1", n)
	}

	// A connection from an address that is no node's is not counted at all.
	if got := sendAndCollect(t, r, "10.240.0.99", simpleRecord("10.240.0.99", now)); got != nil {
		t.Errorf("records from an unknown peer = %+v, want none", got)
	}
	if n := r.unknown.Load(); n != 1 {
		t.Errorf("unknown = %d, want 1", n)
	}
}

func TestGRPC_DropsOutOfRangeTimes(t *testing.T) {
	nodes := newNodeAddrs()
	nt := &nodeTracker{addrs: nodes, cov: openTestCoverage(t), now: time.Now}
	nt.upsert(testNode("n1", "10.240.0.21"))
	now := t0
	r := &receiver{nodes: nodes, agentReady: allReady, now: func() time.Time { return now }}

	got := sendAndCollect(t, r, "10.240.0.21",
		simpleRecord("10.240.0.21", now.Add(2*time.Minute)),   // future
		simpleRecord("10.240.0.21", now.Add(-11*time.Minute)), // too old
		simpleRecord("10.240.0.21", time.Time{}),              // no end time
		simpleRecord("10.240.0.21", now.Add(-9*time.Minute)),
		simpleRecord("10.240.0.21", now.Add(30*time.Second)),
	)
	if len(got) != 2 {
		t.Errorf("kept %d records, want 2: %+v", len(got), got)
	}
	if n := r.outOfRange.Load(); n != 3 {
		t.Errorf("outOfRange = %d, want 3", n)
	}
}

func TestGRPC_PeerInNodePodSubnetMapsToNode(t *testing.T) {
	nodes := newNodeAddrs()
	nt := &nodeTracker{addrs: nodes, cov: openTestCoverage(t), now: time.Now}
	n1 := testNode("n1", "10.240.0.21")
	n1.Annotations = map[string]string{"k8s.ovn.org/node-subnets": `{"default":["10.128.2.0/23"]}`}
	n2 := testNode("n2", "10.240.0.22")
	n2.Annotations = map[string]string{"k8s.ovn.org/node-subnets": `{"default":"10.129.0.0/23"}`}
	nt.upsert(n1)
	nt.upsert(n2)
	now := t0
	r := &receiver{nodes: nodes, agentReady: allReady, now: func() time.Time { return now }}

	// n1's agent leaves through OVN's management port, 10.128.2.2. Its
	// records name its InternalIP; one claims to be n2's.
	got := sendAndCollect(t, r, "10.128.2.2", simpleRecord("10.240.0.21", now), simpleRecord("10.240.0.22", now))
	if len(got) != 1 || got[0].Node != "n1" {
		t.Errorf("records = %+v, want one, on n1", got)
	}
	if n := r.agentMismatch.Load(); n != 1 {
		t.Errorf("agentMismatch = %d, want 1", n)
	}
	if n := r.unknown.Load(); n != 0 {
		t.Errorf("unknown = %d, want 0", n)
	}
	// The single-string form of the annotation works too.
	if node, ok := nodes.lookup(netip.MustParseAddr("10.129.0.2")); !ok || node != "n2" {
		t.Errorf("10.129.0.2 = %q (ok %v), want n2", node, ok)
	}
}

func TestGRPC_OrdinaryPodInSubnetRefused(t *testing.T) {
	nodes := newNodeAddrs()
	nt := &nodeTracker{addrs: nodes, cov: openTestCoverage(t), now: time.Now}
	n1 := testNode("n1", "10.240.0.21")
	n1.Annotations = map[string]string{"k8s.ovn.org/node-subnets": `{"default":["10.128.2.0/23"]}`}
	nt.upsert(n1)
	now := t0
	r := &receiver{nodes: nodes, agentReady: allReady, now: func() time.Time { return now }}

	// An ordinary pod on n1 names n1's address to pass as its agent.
	if got := sendAndCollect(t, r, "10.128.2.17", simpleRecord("10.240.0.21", now), simpleRecord("10.240.0.21", now)); got != nil {
		t.Errorf("records from an ordinary pod = %+v, want none", got)
	}
	if n := r.unknown.Load(); n != 2 {
		t.Errorf("unknown = %d, want 2", n)
	}
	for _, a := range []string{"10.128.2.0", "10.128.2.1", "10.128.3.2", "10.128.2.17"} {
		if node, ok := nodes.lookup(netip.MustParseAddr(a)); ok {
			t.Errorf("%s maps to %q, want no node: only .2 is the management port", a, node)
		}
	}
}

// A connection from OVN's join network (100.64.0.0/16) names no node, so the
// address mode refuses it like any other unknown peer. Agents behind it
// authenticate with a certificate instead.
func TestGRPC_JoinNetworkPeerRefused(t *testing.T) {
	nodes := newNodeAddrs()
	nt := &nodeTracker{addrs: nodes, cov: openTestCoverage(t), now: time.Now}
	nt.upsert(testNode("n1", "10.240.0.21"))
	now := t0
	r := &receiver{nodes: nodes, agentReady: allReady, now: func() time.Time { return now }}
	if got := sendAndCollect(t, r, "100.64.0.3", simpleRecord("10.240.0.21", now)); got != nil {
		t.Errorf("records from the join network = %+v, want none", got)
	}
	if n := r.unknown.Load(); n != 1 {
		t.Errorf("unknown = %d, want 1", n)
	}
}

// Other addresses outside the nodes still refuse, including ones next to the join range.
func TestGRPC_PeerOutsideJoinNetworkStillRefused(t *testing.T) {
	nodes := newNodeAddrs()
	nt := &nodeTracker{addrs: nodes, cov: openTestCoverage(t), now: time.Now}
	nt.upsert(testNode("n1", "10.240.0.21"))
	now := t0
	r := &receiver{nodes: nodes, agentReady: allReady, now: func() time.Time { return now }}
	for _, peer := range []string{"100.65.0.3", "100.63.255.255", "172.23.0.17"} {
		if got := sendAndCollect(t, r, peer, simpleRecord("10.240.0.21", now)); got != nil {
			t.Errorf("records from %s = %+v, want none", peer, got)
		}
	}
	if n := r.unknown.Load(); n != 3 {
		t.Errorf("unknown = %d, want 3", n)
	}
}

// The start path: once the receiver listens again, every tracked node gets a
// "collector not running" gap from the last heartbeat (written at each flush).
func TestStart_RestartGapFromLastFlushHeartbeat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "coverage.jsonl")
	cov, err := flow.OpenCoverage(path)
	if err != nil {
		t.Fatal(err)
	}
	clk := &clock{t: t0}
	cov.NodeSeen("n1", t0)
	cov.AgentReady("n1", true, t0)
	tc := newCollector(collectorConfig{Store: openTestStore(t, clk), Coverage: cov, Index: flow.NewVMIndex(),
		Agents: newAgentTracker(cov, clk.now), Now: clk.now, APIToken: testToken})
	clk.set(t0.Add(time.Minute))
	tc.flush() // heartbeat at 12:01
	if err := cov.Close(); err != nil {
		t.Fatal(err)
	}

	cov2, err := flow.OpenCoverage(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cov2.Close() })
	lis, err := openReceiver("127.0.0.1:0", cov2, func() time.Time { return t0.Add(4 * time.Minute) })
	if err != nil {
		t.Fatal(err)
	}
	_ = lis.Close()
	gaps := cov2.Gaps(t0, t0.Add(5*time.Minute))
	if len(gaps) != 1 || gaps[0].Reason != flow.ReasonCollectorDown || gaps[0].Node != "n1" ||
		!gaps[0].From.Equal(t0.Add(time.Minute)) || !gaps[0].To.Equal(t0.Add(4*time.Minute)) {
		t.Errorf("gaps = %+v, want one restart gap on n1 from 12:01 to 12:04", gaps)
	}
}

func openTestStore(t *testing.T, clk *clock) *flow.Store {
	t.Helper()
	s, err := flow.OpenStore(flow.StoreOptions{Dir: filepath.Join(t.TempDir(), "rows"), Now: clk.now})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func allReady(string) bool { return true }

// Ruling 14: records from a node with no Ready flow-agent pod are refused and
// counted, so a privileged host-network workload cannot pose as the agent of a
// node that has none.
func TestGRPC_RefusesNodeWithNoReadyAgent(t *testing.T) {
	nodes := newNodeAddrs()
	cov := openTestCoverage(t)
	nt := &nodeTracker{addrs: nodes, cov: cov, now: time.Now}
	nt.upsert(testNode("n1", "10.240.0.21"))
	nt.upsert(testNode("n2", "10.240.0.22"))
	agents := newAgentTracker(cov, time.Now)
	agents.upsert(agentPod("agent-1", "n1", true, t0))
	agents.upsert(agentPod("agent-2", "n2", false, t0))
	now := t0
	r := &receiver{nodes: nodes, agentReady: agents.readyOn, now: func() time.Time { return now }}

	if got := sendAndCollect(t, r, "10.240.0.21", simpleRecord("10.240.0.21", now)); len(got) != 1 {
		t.Errorf("records from n1 (Ready agent) = %+v, want one", got)
	}
	if got := sendAndCollect(t, r, "10.240.0.22", simpleRecord("10.240.0.22", now), simpleRecord("10.240.0.22", now)); got != nil {
		t.Errorf("records from n2 (agent not Ready) = %+v, want none", got)
	}
	if n := r.agentNotReady.Load(); n != 2 {
		t.Errorf("agentNotReady = %d, want 2", n)
	}
	// A receiver with no readiness check refuses everything.
	bare := &receiver{nodes: nodes, now: func() time.Time { return now }}
	if got := sendAndCollect(t, bare, "10.240.0.21", simpleRecord("10.240.0.21", now)); got != nil {
		t.Errorf("records with no readiness check = %+v, want none", got)
	}
	tc := newTestCollector(t)
	tc.recv = r
	var status map[string]any
	get(t, tc.routes(), "/v1/status", &status)
	if status["agentNotReadyRecords"] != float64(2) {
		t.Errorf("status agentNotReadyRecords = %v, want 2", status["agentNotReadyRecords"])
	}
}
