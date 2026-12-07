package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/peer"
	"google.golang.org/protobuf/proto"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/flow/pbflow"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/flowauth"
)

const testServerName = "collector.test"

// env is a fake enrollment endpoint and a fake collector that share one
// serving certificate and one CA, plus the files the forwarder reads.
type env struct {
	pbflow.UnimplementedCollectorServer
	t        *testing.T
	ca       *flowauth.CA
	certTTL  time.Duration
	tokenDir string
	cfg      config

	enrollCalls atomic.Int64
	failFirst   atomic.Int64 // enrollments to refuse before succeeding
	tokenSeen   atomic.Value // last bearer token

	mu      sync.Mutex
	serials []string // client certificate serials seen by the collector, in order
	batches []*pbflow.Records
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ca, err := flowauth.GenerateCA(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, ca: ca, certTTL: time.Hour}
	e.tokenDir = t.TempDir()
	e.writeToken("token-1")

	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: testServerName},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{testServerName}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		IsCA: true, BasicConstraintsValid: true,
	}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	serverCert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}

	hs := httptest.NewUnstartedServer(http.HandlerFunc(e.handleEnroll))
	hs.TLS = &tls.Config{Certificates: []tls.Certificate{serverCert}}
	hs.StartTLS()
	t.Cleanup(hs.Close)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{serverCert}, MinVersion: tls.VersionTLS13,
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.Pool(),
	})))
	pbflow.RegisterCollectorServer(gs, e)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)

	e.cfg = config{
		Listen: "127.0.0.1:0", CollectorAddr: lis.Addr().String(), ServerName: testServerName,
		ServiceCAFile: caFile, EnrollURL: hs.URL + "/v1/enroll", TokenPath: filepath.Join(e.tokenDir, "token"),
	}
	return e
}

func (e *env) writeToken(s string) {
	if err := os.WriteFile(filepath.Join(e.tokenDir, "token"), []byte(s+"\n"), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) handleEnroll(w http.ResponseWriter, r *http.Request) {
	e.enrollCalls.Add(1)
	e.tokenSeen.Store(r.Header.Get("Authorization"))
	if e.failFirst.Add(-1) >= 0 {
		http.Error(w, "no", http.StatusServiceUnavailable)
		return
	}
	body, _ := io.ReadAll(r.Body)
	certPEM, notAfter, err := e.ca.SignCSR(body, "n1", e.certTTL, time.Now())
	if err != nil {
		http.Error(w, "bad", http.StatusBadRequest)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{
		"cert": string(certPEM), "ca": string(e.ca.CertPEM()), "notAfter": notAfter.UTC().Format(time.RFC3339),
	})
}

// Send is the fake collector.
func (e *env) Send(ctx context.Context, in *pbflow.Records) (*pbflow.CollectorReply, error) {
	p, _ := peer.FromContext(ctx)
	ti := p.AuthInfo.(credentials.TLSInfo)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.serials = append(e.serials, ti.State.PeerCertificates[0].SerialNumber.String())
	e.batches = append(e.batches, in)
	return &pbflow.CollectorReply{}, nil
}

func (e *env) records() ([]string, []*pbflow.Records) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.serials...), append([]*pbflow.Records(nil), e.batches...)
}

// startForwarder runs a forwarder against e and returns a plain client for its
// listener, which is what the agent uses.
func startForwarder(t *testing.T, e *env, tune func(*forwarder)) (*forwarder, pbflow.CollectorClient) {
	t.Helper()
	f, err := newForwarder(e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.backoffBase, f.backoffMax = 10*time.Millisecond, 50*time.Millisecond
	f.sendTimeout = time.Second
	if tune != nil {
		tune(f)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = f.Run(ctx, lis) }()
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return f, pbflow.NewCollectorClient(conn)
}

func waitFor(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func batch() *pbflow.Records {
	return &pbflow.Records{Entries: []*pbflow.Record{{Bytes: 42, Packets: 3, Interface: "eth0"}, {Bytes: 7}}}
}

func TestForwarder_ForwardsBatchUnchanged(t *testing.T) {
	e := newEnv(t)
	f, agent := startForwarder(t, e, nil)
	waitFor(t, "enrollment", 5*time.Second, f.hasCert)

	if _, err := agent.Send(context.Background(), batch()); err != nil {
		t.Fatal(err)
	}
	serials, batches := e.records()
	if len(batches) != 1 || !proto.Equal(batches[0], batch()) {
		t.Fatalf("collector got %v", batches)
	}
	if got, _ := e.tokenSeen.Load().(string); got != "Bearer token-1" {
		t.Errorf("enrollment authorization = %q", got)
	}
	if len(serials) != 1 {
		t.Errorf("serials = %v", serials)
	}
	if s := f.stats(); s.Forwarded != 1 || s.Dropped != 0 {
		t.Errorf("stats = %+v", s)
	}
}

func TestForwarder_RenewsAndNextConnectionUsesNewCert(t *testing.T) {
	e := newEnv(t)
	e.certTTL = 3 * time.Second // renews after about 1.5 s
	f, agent := startForwarder(t, e, nil)
	waitFor(t, "enrollment", 5*time.Second, f.hasCert)
	if _, err := agent.Send(context.Background(), batch()); err != nil {
		t.Fatal(err)
	}
	e.writeToken("token-2") // projected tokens rotate; every enrollment re-reads the file
	waitFor(t, "renewal", 6*time.Second, func() bool { return e.enrollCalls.Load() >= 2 })
	waitFor(t, "renewed certificate in use", 3*time.Second, func() bool {
		if _, err := agent.Send(context.Background(), batch()); err != nil {
			return false
		}
		serials, _ := e.records()
		return serials[len(serials)-1] != serials[0]
	})
	if got, _ := e.tokenSeen.Load().(string); got != "Bearer token-2" {
		t.Errorf("renewal authorization = %q, want the rotated token", got)
	}
}

func TestForwarder_RetriesFailedEnrollment(t *testing.T) {
	e := newEnv(t)
	e.failFirst.Store(3)
	f, agent := startForwarder(t, e, nil)

	// Before a certificate exists a send fails at once and does not block.
	start := time.Now()
	_, _ = agent.Send(context.Background(), batch())
	if time.Since(start) > 2*time.Second {
		t.Errorf("send without a certificate took %v", time.Since(start))
	}
	waitFor(t, "enrollment after failures", 5*time.Second, f.hasCert)
	if n := e.enrollCalls.Load(); n < 4 {
		t.Errorf("enrollment calls = %d, want at least 4", n)
	}
	if s := f.stats(); s.EnrollFailures < 3 {
		t.Errorf("stats = %+v, want 3 enrollment failures", s)
	}
}

func TestForwarder_CollectorDownReturnsErrorWithinTimeout(t *testing.T) {
	e := newEnv(t)
	l, _ := net.Listen("tcp", "127.0.0.1:0") // a port nothing listens on
	e.cfg.CollectorAddr = l.Addr().String()
	_ = l.Close()
	f, agent := startForwarder(t, e, func(f *forwarder) { f.sendTimeout = 500 * time.Millisecond })
	waitFor(t, "enrollment", 5*time.Second, f.hasCert)

	start := time.Now()
	if _, err := agent.Send(context.Background(), batch()); err == nil {
		t.Fatal("want an error")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("send took %v, want within the timeout", d)
	}
	if s := f.stats(); s.Dropped != 1 {
		t.Errorf("stats = %+v, want 1 dropped", s)
	}
}

func TestForwarder_CollectorHangingReturnsErrorWithinTimeout(t *testing.T) {
	e := newEnv(t)
	l, _ := net.Listen("tcp", "127.0.0.1:0") // accepts, never answers
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	e.cfg.CollectorAddr = l.Addr().String()
	f, agent := startForwarder(t, e, func(f *forwarder) { f.sendTimeout = 500 * time.Millisecond })
	waitFor(t, "enrollment", 5*time.Second, f.hasCert)

	start := time.Now()
	if _, err := agent.Send(context.Background(), batch()); err == nil {
		t.Fatal("want an error")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("send took %v, want within the timeout", d)
	}
}

func TestLoadConfig(t *testing.T) {
	full := map[string]string{
		"FLOW_COLLECTOR_ADDR": "c:9999", "FLOW_SERVER_NAME": "c.svc", "FLOW_SERVICE_CA": "/ca",
		"FLOW_ENROLL_URL": "https://c:9998/v1/enroll", "FLOW_TOKEN_PATH": "/tok",
	}
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	c, err := loadConfig(get(full))
	if err != nil || c.Listen != "127.0.0.1:9997" || c.CollectorAddr != "c:9999" {
		t.Fatalf("config = %+v, err = %v", c, err)
	}
	for k := range full {
		m := map[string]string{}
		for kk, v := range full {
			if kk != k {
				m[kk] = v
			}
		}
		if _, err := loadConfig(get(m)); err == nil {
			t.Errorf("missing %s: want an error", k)
		}
	}
}
