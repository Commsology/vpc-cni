package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	crand "crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/flow/pbflow"
)

const (
	defaultListen = "127.0.0.1:9997"
	maxGRPCMsg    = 64 << 20 // the collector accepts the same
	statsEvery    = time.Minute
)

// config is read from the environment.
type config struct {
	Listen        string // where the agent sends, plain gRPC on the pod's loopback
	CollectorAddr string // the collector's gRPC address
	ServerName    string // the name on the collector's serving certificate
	ServiceCAFile string // trust bundle for the collector's serving certificate
	EnrollURL     string
	TokenPath     string // projected service-account token, re-read for every enrollment
}

func loadConfig(getenv func(string) string) (config, error) {
	c := config{
		Listen:        getenv("FLOW_LISTEN"),
		CollectorAddr: getenv("FLOW_COLLECTOR_ADDR"),
		ServerName:    getenv("FLOW_SERVER_NAME"),
		ServiceCAFile: getenv("FLOW_SERVICE_CA"),
		EnrollURL:     getenv("FLOW_ENROLL_URL"),
		TokenPath:     getenv("FLOW_TOKEN_PATH"),
	}
	if c.Listen == "" {
		c.Listen = defaultListen
	}
	for name, v := range map[string]string{
		"FLOW_COLLECTOR_ADDR": c.CollectorAddr, "FLOW_SERVER_NAME": c.ServerName,
		"FLOW_SERVICE_CA": c.ServiceCAFile, "FLOW_ENROLL_URL": c.EnrollURL, "FLOW_TOKEN_PATH": c.TokenPath,
	} {
		if v == "" {
			return config{}, fmt.Errorf("%s is required", name)
		}
	}
	return c, nil
}

// forwarderStats are the counters the forwarder logs.
type forwarderStats struct {
	Forwarded      uint64 // batches the collector accepted
	Dropped        uint64 // batches that could not be sent
	Enrolled       uint64
	EnrollFailures uint64
}

// forwarder is the Collector service the agent calls. It sends every batch on,
// unchanged, to the real collector over mutual TLS, using a certificate it
// enrolled for itself and renews.
type forwarder struct {
	pbflow.UnimplementedCollectorServer
	cfg     config
	rootCAs *x509.CertPool
	http    *http.Client

	sendTimeout time.Duration
	backoffBase time.Duration
	backoffMax  time.Duration

	mu     sync.RWMutex
	cert   *tls.Certificate
	conn   *grpc.ClientConn
	client pbflow.CollectorClient

	forwarded, dropped, enrolled, enrollFailed atomic.Uint64
}

func newForwarder(cfg config) (*forwarder, error) {
	b, err := os.ReadFile(cfg.ServiceCAFile)
	if err != nil {
		return nil, fmt.Errorf("reading the service CA bundle: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(b) {
		return nil, errors.New("the service CA bundle holds no certificate")
	}
	return &forwarder{
		cfg: cfg, rootCAs: pool,
		http: &http.Client{
			Timeout:   10 * time.Second,
			Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: cfg.ServerName, MinVersion: tls.VersionTLS12}},
		},
		sendTimeout: 5 * time.Second,
		backoffBase: time.Second,
		backoffMax:  60 * time.Second,
	}, nil
}

func (f *forwarder) hasCert() bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.cert != nil
}

func (f *forwarder) stats() forwarderStats {
	return forwarderStats{f.forwarded.Load(), f.dropped.Load(), f.enrolled.Load(), f.enrollFailed.Load()}
}

// clientCertificate is the tls.Config callback: whatever certificate is
// current when a connection starts.
func (f *forwarder) clientCertificate(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.cert == nil {
		return nil, errors.New("no client certificate yet")
	}
	return f.cert, nil
}

// Send forwards one batch. It never waits longer than the send timeout.
func (f *forwarder) Send(ctx context.Context, in *pbflow.Records) (*pbflow.CollectorReply, error) {
	f.mu.RLock()
	client := f.client
	f.mu.RUnlock()
	if client == nil {
		f.dropped.Add(1)
		return nil, status.Error(codes.Unavailable, "not enrolled yet")
	}
	ctx, cancel := context.WithTimeout(ctx, f.sendTimeout)
	defer cancel()
	reply, err := client.Send(ctx, in)
	if err != nil {
		f.dropped.Add(1)
		return nil, err
	}
	f.forwarded.Add(1)
	return reply, nil
}

// Run serves the agent on lis until ctx ends, and keeps a certificate
// enrolled and renewed meanwhile.
func (f *forwarder) Run(ctx context.Context, lis net.Listener) error {
	srv := grpc.NewServer(grpc.MaxRecvMsgSize(maxGRPCMsg))
	pbflow.RegisterCollectorServer(srv, f)
	go f.keepEnrolled(ctx)
	go f.logStats(ctx)
	go func() {
		<-ctx.Done()
		srv.Stop()
	}()
	slog.Info("forwarder listening", "addr", lis.Addr().String(), "collector", f.cfg.CollectorAddr)
	err := srv.Serve(lis)
	f.mu.Lock()
	if f.conn != nil {
		_ = f.conn.Close()
	}
	f.mu.Unlock()
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// keepEnrolled enrolls, then renews at half the certificate's remaining life.
// A failed enrollment is retried with growing, jittered delays; until one
// works the old certificate, if any, stays in use.
func (f *forwarder) keepEnrolled(ctx context.Context) {
	for {
		var (
			cert     *tls.Certificate
			notAfter time.Time
		)
		for attempt := 0; ; attempt++ {
			var err error
			cert, notAfter, err = f.enroll(ctx)
			if err == nil {
				break
			}
			if ctx.Err() != nil {
				return
			}
			f.enrollFailed.Add(1)
			delay := f.backoff(attempt)
			slog.Warn("enrollment failed", "error", err, "retryIn", delay.String())
			if !sleep(ctx, delay) {
				return
			}
		}
		f.install(cert)
		f.enrolled.Add(1)
		renewIn := time.Until(notAfter) / 2
		slog.Info("enrolled", "notAfter", notAfter.UTC().Format(time.RFC3339), "renewIn", renewIn.Round(time.Second).String())
		if !sleep(ctx, renewIn) {
			return
		}
		slog.Info("renewing the client certificate")
	}
}

// backoff is the delay before retry number attempt (from 0): exponential up
// to the cap, then spread over its upper half so agents do not retry together.
func (f *forwarder) backoff(attempt int) time.Duration {
	d := f.backoffBase
	for i := 0; i < attempt && d < f.backoffMax; i++ {
		d *= 2
	}
	if d > f.backoffMax {
		d = f.backoffMax
	}
	return d/2 + time.Duration(rand.Int64N(int64(d/2)+1))
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// install makes cert the one new connections present, and starts a new
// connection now so the renewed certificate is what the collector sees. The
// old connection is closed once calls on it have had time to finish.
func (f *forwarder) install(cert *tls.Certificate) {
	conn, err := grpc.NewClient(f.cfg.CollectorAddr,
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
			MinVersion:           tls.VersionTLS13,
			RootCAs:              f.rootCAs,
			ServerName:           f.cfg.ServerName,
			GetClientCertificate: f.clientCertificate,
		})),
		grpc.WithDefaultCallOptions(grpc.MaxCallSendMsgSize(maxGRPCMsg)))
	if err != nil {
		slog.Error("cannot create the collector connection", "error", err)
		return
	}
	f.mu.Lock()
	old := f.conn
	f.cert, f.conn, f.client = cert, conn, pbflow.NewCollectorClient(conn)
	f.mu.Unlock()
	if old != nil {
		time.AfterFunc(f.sendTimeout, func() { _ = old.Close() })
	}
}

type enrollResponse struct {
	Cert     string `json:"cert"`
	NotAfter string `json:"notAfter"`
}

// enroll makes a fresh key and asks the collector to certify it.
func (f *forwarder) enroll(ctx context.Context) (*tls.Certificate, time.Time, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), crand.Reader)
	if err != nil {
		return nil, time.Time{}, err
	}
	csrDER, err := x509.CreateCertificateRequest(crand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		return nil, time.Time{}, err
	}
	token, err := os.ReadFile(f.cfg.TokenPath)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("reading the service-account token: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.cfg.EnrollURL,
		bytes.NewReader(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER})))
	if err != nil {
		return nil, time.Time{}, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	resp, err := f.http.Do(req)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("enrollment request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, time.Time{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, time.Time{}, fmt.Errorf("the collector answered %d", resp.StatusCode)
	}
	var er enrollResponse
	if err := json.Unmarshal(body, &er); err != nil {
		return nil, time.Time{}, fmt.Errorf("enrollment response: %w", err)
	}
	b, _ := pem.Decode([]byte(er.Cert))
	if b == nil {
		return nil, time.Time{}, errors.New("enrollment response holds no certificate")
	}
	leaf, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("enrollment certificate: %w", err)
	}
	return &tls.Certificate{Certificate: [][]byte{b.Bytes}, PrivateKey: key, Leaf: leaf}, leaf.NotAfter, nil
}

func (f *forwarder) logStats(ctx context.Context) {
	t := time.NewTicker(statsEvery)
	defer t.Stop()
	var last forwarderStats
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s := f.stats()
			slog.Info("forwarded batches", "forwarded", s.Forwarded-last.Forwarded, "dropped", s.Dropped-last.Dropped,
				"enrollFailures", s.EnrollFailures-last.EnrollFailures)
			last = s
		}
	}
}
