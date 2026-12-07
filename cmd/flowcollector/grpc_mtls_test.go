package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"log/slog"
	"math/big"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/flow"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/flow/pbflow"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/flowauth"
)

// selfSignedServer makes a server certificate for 127.0.0.1 and the pool a
// client needs to trust it.
func selfSignedServer(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "collector"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

// clientCert asks ca for a certificate for node, valid at signAt for ttl.
func clientCert(t *testing.T, ca *flowauth.CA, node string, signAt time.Time, ttl time.Duration) tls.Certificate {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM, _, err := ca.SignCSR(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER}), node, ttl, signAt)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := pem.Decode(certPEM)
	return tls.Certificate{Certificate: [][]byte{b.Bytes}, PrivateKey: key}
}

// startMTLS serves r on a localhost TLS listener the way main does in mtls
// mode and returns a dial function for a client holding the given certificate.
func startMTLS(t *testing.T, r *receiver, ca *flowauth.CA) func(*tls.Certificate) pbflow.CollectorClient {
	t.Helper()
	serverCert, serverPool := selfSignedServer(t)
	r.caPool = ca.Pool()
	cfg := mtlsServerConfig(func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &serverCert, nil }, ca.Pool())
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(cfg)))
	pbflow.RegisterCollectorServer(srv, r)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return func(c *tls.Certificate) pbflow.CollectorClient {
		cc := &tls.Config{RootCAs: serverPool, MinVersion: tls.VersionTLS13}
		if c != nil {
			cc.Certificates = []tls.Certificate{*c}
		}
		conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(cc)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return pbflow.NewCollectorClient(conn)
	}
}

func mtlsReceiver(t *testing.T, ready func(string) bool, got chan []flow.Record) *receiver {
	t.Helper()
	nodes := newNodeAddrs()
	nt := &nodeTracker{addrs: nodes, cov: openTestCoverage(t), now: time.Now}
	nt.upsert(testNode("n1", "10.240.0.21"))
	nt.upsert(testNode("n2", "10.240.0.22"))
	return &receiver{
		nodes: nodes, agentReady: ready, mtls: true,
		now:  func() time.Time { return t0 },
		sink: func(x []flow.Record) { got <- x },
	}
}

func send(client pbflow.CollectorClient, recs ...*pbflow.Record) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := client.Send(ctx, &pbflow.Records{Entries: recs})
	return err
}

func TestMTLS_NodeComesFromCertificate(t *testing.T) {
	ca, _ := flowauth.GenerateCA(t0)
	got := make(chan []flow.Record, 4)
	r := mtlsReceiver(t, allReady, got)
	dial := startMTLS(t, r, ca)
	c2 := clientCert(t, ca, "n2", time.Now(), time.Hour)

	// n2's certificate; one honest record, one claiming n1's agent address.
	if err := send(dial(&c2), simpleRecord("10.240.0.22", t0), simpleRecord("10.240.0.21", t0)); err != nil {
		t.Fatal(err)
	}
	select {
	case recs := <-got:
		if len(recs) != 1 || recs[0].Node != "n2" {
			t.Fatalf("records = %+v, want one for n2", recs)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("nothing reached the sink")
	}
	if n := r.agentMismatch.Load(); n != 1 {
		t.Errorf("agentMismatch = %d, want 1", n)
	}
}

func TestMTLS_RecordWithUnknownAgentAddressDropped(t *testing.T) {
	ca, _ := flowauth.GenerateCA(t0)
	got := make(chan []flow.Record, 4)
	r := mtlsReceiver(t, allReady, got)
	dial := startMTLS(t, r, ca)
	c1 := clientCert(t, ca, "n1", time.Now(), time.Hour)
	if err := send(dial(&c1), simpleRecord("100.64.0.9", t0)); err != nil {
		t.Fatal(err)
	}
	select {
	case recs := <-got:
		t.Fatalf("records = %+v, want none", recs)
	case <-time.After(300 * time.Millisecond):
	}
	if n := r.agentMismatch.Load(); n != 1 {
		t.Errorf("agentMismatch = %d, want 1", n)
	}
}

func TestMTLS_StillGatesOnReadyAgent(t *testing.T) {
	ca, _ := flowauth.GenerateCA(t0)
	got := make(chan []flow.Record, 4)
	r := mtlsReceiver(t, func(n string) bool { return n == "n1" }, got)
	dial := startMTLS(t, r, ca)
	c2 := clientCert(t, ca, "n2", time.Now(), time.Hour)
	if err := send(dial(&c2), simpleRecord("10.240.0.22", t0)); err != nil {
		t.Fatal(err)
	}
	select {
	case recs := <-got:
		t.Fatalf("records = %+v, want none", recs)
	case <-time.After(300 * time.Millisecond):
	}
	if n := r.agentNotReady.Load(); n != 1 {
		t.Errorf("agentNotReady = %d, want 1", n)
	}
}

func TestMTLS_RefusedConnections(t *testing.T) {
	ca, _ := flowauth.GenerateCA(t0)
	otherCA, _ := flowauth.GenerateCA(t0)
	got := make(chan []flow.Record, 4)
	r := mtlsReceiver(t, allReady, got)
	dial := startMTLS(t, r, ca)
	foreign := clientCert(t, otherCA, "n1", time.Now(), time.Hour)
	expired := clientCert(t, ca, "n1", time.Now().Add(-3*time.Hour), time.Hour)
	for name, c := range map[string]*tls.Certificate{"no client certificate": nil, "different CA": &foreign, "expired": &expired} {
		if err := send(dial(c), simpleRecord("10.240.0.21", t0)); err == nil {
			t.Errorf("%s: Send succeeded, want it refused", name)
		}
	}
	select {
	case recs := <-got:
		t.Fatalf("records = %+v, want none", recs)
	default:
	}
}

// selfSignedPEM is a throwaway certificate and key as PEM files hold them.
func selfSignedPEM(t *testing.T, cn string) (certPEM, keyPEM []byte) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, _ := x509.MarshalECPrivateKey(key)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder})
}

type countingHandler struct{ n *atomic.Int64 }

func (h countingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h countingHandler) Handle(context.Context, slog.Record) error {
	h.n.Add(1)
	return nil
}
func (h countingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h countingHandler) WithGroup(string) slog.Handler      { return h }

func TestMTLS_MismatchDropsLogOncePerAddress(t *testing.T) {
	var lines atomic.Int64
	old := slog.Default()
	slog.SetDefault(slog.New(countingHandler{&lines}))
	t.Cleanup(func() { slog.SetDefault(old) })

	ca, _ := flowauth.GenerateCA(t0)
	got := make(chan []flow.Record, 4)
	r := mtlsReceiver(t, allReady, got)
	dial := startMTLS(t, r, ca)
	c2 := clientCert(t, ca, "n2", time.Now(), time.Hour)
	recs := make([]*pbflow.Record, 1000)
	for i := range recs {
		recs[i] = simpleRecord("10.240.0.21", t0)
	}
	if err := send(dial(&c2), recs...); err != nil {
		t.Fatal(err)
	}
	if n := r.agentMismatch.Load(); n != 1000 {
		t.Errorf("agentMismatch = %d, want 1000", n)
	}
	if n := lines.Load(); n != 1 {
		t.Errorf("log lines = %d, want 1", n)
	}
}

func TestMTLS_NotReadyDropsLogOncePerNode(t *testing.T) {
	var lines atomic.Int64
	old := slog.Default()
	slog.SetDefault(slog.New(countingHandler{&lines}))
	t.Cleanup(func() { slog.SetDefault(old) })

	ca, _ := flowauth.GenerateCA(t0)
	r := mtlsReceiver(t, func(string) bool { return false }, make(chan []flow.Record, 1))
	dial := startMTLS(t, r, ca)
	c2 := clientCert(t, ca, "n2", time.Now(), time.Hour)
	client := dial(&c2)
	for i := 0; i < 50; i++ {
		if err := send(client, simpleRecord("10.240.0.22", t0)); err != nil {
			t.Fatal(err)
		}
	}
	if n := r.agentNotReady.Load(); n != 50 {
		t.Errorf("agentNotReady = %d, want 50", n)
	}
	if n := lines.Load(); n != 1 {
		t.Errorf("log lines = %d, want 1", n)
	}
}

type capturedLine struct {
	msg   string
	attrs map[string]any
}

type capHandler struct {
	mu    *sync.Mutex
	lines *[]capturedLine
}

func (h capHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h capHandler) Handle(_ context.Context, r slog.Record) error {
	l := capturedLine{msg: r.Message, attrs: map[string]any{}}
	r.Attrs(func(a slog.Attr) bool { l.attrs[a.Key] = a.Value.Any(); return true })
	h.mu.Lock()
	*h.lines = append(*h.lines, l)
	h.mu.Unlock()
	return nil
}
func (h capHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h capHandler) WithGroup(string) slog.Handler      { return h }

func captureLogs(t *testing.T) func() []capturedLine {
	t.Helper()
	var mu sync.Mutex
	var lines []capturedLine
	old := slog.Default()
	slog.SetDefault(slog.New(capHandler{&mu, &lines}))
	t.Cleanup(func() { slog.SetDefault(old) })
	return func() []capturedLine {
		mu.Lock()
		defer mu.Unlock()
		return append([]capturedLine(nil), lines...)
	}
}

func distinctAgentRecords(n int, base byte) []*pbflow.Record {
	recs := make([]*pbflow.Record, n)
	for i := range recs {
		recs[i] = simpleRecord(netip.AddrFrom4([4]byte{172, base, byte(i >> 8), byte(i)}).String(), t0)
	}
	return recs
}

func TestMTLS_DropLogKeyedByCertificateNodeNotClaimedAddress(t *testing.T) {
	lines := captureLogs(t)
	ca, _ := flowauth.GenerateCA(t0)
	r := mtlsReceiver(t, allReady, make(chan []flow.Record, 4))
	dial := startMTLS(t, r, ca)
	c1 := clientCert(t, ca, "n1", time.Now(), time.Hour)
	c2 := clientCert(t, ca, "n2", time.Now(), time.Hour)

	// n2's certificate with 10000 made-up agent addresses: one line.
	if err := send(dial(&c2), distinctAgentRecords(10000, 1)...); err != nil {
		t.Fatal(err)
	}
	if n := r.agentMismatch.Load(); n != 10000 {
		t.Fatalf("agentMismatch = %d, want 10000", n)
	}
	if got := lines(); len(got) != 1 {
		t.Fatalf("log lines = %d, want 1", len(got))
	}
	// A real mismatch from another node still logs.
	if err := send(dial(&c1), simpleRecord("10.240.0.22", t0)); err != nil {
		t.Fatal(err)
	}
	got := lines()
	if len(got) != 2 {
		t.Fatalf("log lines = %d, want 2", len(got))
	}
	if got[1].attrs["node"] != "n1" || got[1].attrs["agent"] != "10.240.0.22" {
		t.Errorf("line = %+v, want certificate node n1 and claimed agent 10.240.0.22", got[1])
	}
	if got[0].attrs["node"] != "n2" || got[0].attrs["agent"] == nil {
		t.Errorf("first line = %+v", got[0])
	}
}

func TestMTLS_DropLogRepeatsAfterWindowWithCount(t *testing.T) {
	lines := captureLogs(t)
	ca, _ := flowauth.GenerateCA(t0)
	r := mtlsReceiver(t, allReady, make(chan []flow.Record, 4))
	clock := t0
	r.logNow = func() time.Time { return clock }
	r.logWindow = time.Minute
	dial := startMTLS(t, r, ca)
	c2 := clientCert(t, ca, "n2", time.Now(), time.Hour)
	client := dial(&c2)

	if err := send(client, distinctAgentRecords(10, 1)...); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(30 * time.Second)
	if err := send(client, distinctAgentRecords(5, 2)...); err != nil {
		t.Fatal(err)
	}
	if got := lines(); len(got) != 1 || got[0].attrs["dropped"] != int64(1) {
		t.Fatalf("lines inside the window = %+v, want one line with dropped=1", got)
	}
	clock = clock.Add(2 * time.Minute)
	if err := send(client, distinctAgentRecords(3, 3)...); err != nil {
		t.Fatal(err)
	}
	got := lines()
	if len(got) != 2 {
		t.Fatalf("lines = %d, want 2", len(got))
	}
	// 9 + 5 suppressed earlier, plus the record that logs now.
	if got[1].attrs["dropped"] != int64(15) {
		t.Errorf("dropped = %v, want 15", got[1].attrs["dropped"])
	}
}

func TestMTLS_DropReasonsAreSeparateKeys(t *testing.T) {
	lines := captureLogs(t)
	ca, _ := flowauth.GenerateCA(t0)
	ready := true
	r := mtlsReceiver(t, func(string) bool { return ready }, make(chan []flow.Record, 4))
	dial := startMTLS(t, r, ca)
	c2 := clientCert(t, ca, "n2", time.Now(), time.Hour)
	client := dial(&c2)
	_ = send(client, simpleRecord("10.240.0.21", t0))
	ready = false
	_ = send(client, simpleRecord("10.240.0.22", t0))
	if got := lines(); len(got) != 2 {
		t.Fatalf("lines = %d, want 2 (mismatch and not-ready)", len(got))
	}
}
