package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/flowauth"
)

type fakeReviewer struct {
	id        tokenIdentity
	err       error
	gotToken  string
	gotAud    []string
	callCount int
}

func (f *fakeReviewer) Review(_ context.Context, token string, aud []string) (tokenIdentity, error) {
	f.callCount++
	f.gotToken, f.gotAud = token, aud
	return f.id, f.err
}

type fakePods map[string]*corev1.Pod // namespace/name

func (f fakePods) Get(_ context.Context, ns, name string) (*corev1.Pod, error) {
	if p, ok := f[ns+"/"+name]; ok {
		return p, nil
	}
	return nil, errors.New("not found")
}

func enrollAgentPod(node, uid string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "flow", Name: "agent-1", UID: types.UID(uid),
			Labels: map[string]string{"app.kubernetes.io/component": "flow-agent"},
		},
		Spec: corev1.PodSpec{NodeName: node},
	}
}

func goodIdentity() tokenIdentity {
	return tokenIdentity{
		Authenticated: true,
		Username:      "system:serviceaccount:flow:flow-agent",
		Audiences:     []string{"flow-collector"},
		Extra: map[string][]string{
			"authentication.kubernetes.io/node-name": {"worker-1"},
			"authentication.kubernetes.io/pod-name":  {"agent-1"},
			"authentication.kubernetes.io/pod-uid":   {"uid-1"},
		},
	}
}

type enrollFixture struct {
	e   *enroller
	rev *fakeReviewer
	ca  *flowauth.CA
	now time.Time
}

func newEnrollFixture(t *testing.T) *enrollFixture {
	t.Helper()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	ca, err := flowauth.GenerateCA(now)
	if err != nil {
		t.Fatal(err)
	}
	f := &enrollFixture{ca: ca, rev: &fakeReviewer{id: goodIdentity()}, now: now}
	f.e = &enroller{
		ca: ca, reviewer: f.rev, pods: fakePods{"flow/agent-1": enrollAgentPod("worker-1", "uid-1")},
		namespace: "flow", serviceAccount: "flow-agent", ttl: 24 * time.Hour,
		now: func() time.Time { return f.now },
	}
	return f
}

func csrPEM(t *testing.T) []byte {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "x"}}, k)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}

func (f *enrollFixture) post(token string, body []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/v1/enroll", strings.NewReader(string(body)))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	f.e.ServeHTTP(w, r)
	return w
}

func TestEnroll_Success(t *testing.T) {
	f := newEnrollFixture(t)
	w := f.post("tok", csrPEM(t))
	if w.Code != 200 {
		t.Fatalf("code = %d: %s", w.Code, w.Body)
	}
	var resp struct{ Cert, CA, NotAfter string }
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	b, _ := pem.Decode([]byte(resp.Cert))
	if b == nil {
		t.Fatal("no certificate in the response")
	}
	cert, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	node, err := flowauth.NodeFromCert(cert, f.ca.Pool(), f.now)
	if err != nil || node != "worker-1" {
		t.Fatalf("node = %q, err = %v", node, err)
	}
	if resp.CA != string(f.ca.CertPEM()) {
		t.Error("response CA is not the CA certificate")
	}
	if na, err := time.Parse(time.RFC3339, resp.NotAfter); err != nil || !na.Equal(f.now.Add(24*time.Hour)) {
		t.Errorf("notAfter = %q (%v)", resp.NotAfter, err)
	}
	if f.rev.gotToken != "tok" || len(f.rev.gotAud) != 1 || f.rev.gotAud[0] != "flow-collector" {
		t.Errorf("review got token %q audiences %v", f.rev.gotToken, f.rev.gotAud)
	}
	if f.e.stats().OK != 1 {
		t.Errorf("ok counter = %d", f.e.stats().OK)
	}
}

func TestEnroll_Refusals(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(f *enrollFixture)
		token  string
		body   func(t *testing.T) []byte
		code   int
		reason string
	}{
		{"no token", nil, "-", nil, 401, "unauthenticated"},
		{"not authenticated", func(f *enrollFixture) { f.rev.id = tokenIdentity{Authenticated: false} }, "", nil, 401, "unauthenticated"},
		{"wrong audience in result", func(f *enrollFixture) { f.rev.id.Audiences = []string{"other"} }, "", nil, 401, "unauthenticated"},
		{"review fails", func(f *enrollFixture) { f.rev.err = errors.New("api down") }, "", nil, 503, "reviewError"},
		{"other service account", func(f *enrollFixture) { f.rev.id.Username = "system:serviceaccount:flow:other" }, "", nil, 403, "wrongServiceAccount"},
		{"other namespace", func(f *enrollFixture) { f.rev.id.Username = "system:serviceaccount:evil:flow-agent" }, "", nil, 403, "wrongServiceAccount"},
		{"no node in token", func(f *enrollFixture) { delete(f.rev.id.Extra, "authentication.kubernetes.io/node-name") }, "", nil, 403, "wrongServiceAccount"},
		{"no pod in token", func(f *enrollFixture) { delete(f.rev.id.Extra, "authentication.kubernetes.io/pod-name") }, "", nil, 403, "wrongServiceAccount"},
		{"pod missing", func(f *enrollFixture) { f.e.pods = fakePods{} }, "", nil, 403, "podMismatch"},
		{"pod on another node", func(f *enrollFixture) { f.e.pods = fakePods{"flow/agent-1": enrollAgentPod("worker-2", "uid-1")} }, "", nil, 403, "podMismatch"},
		{"uid mismatch", func(f *enrollFixture) { f.e.pods = fakePods{"flow/agent-1": enrollAgentPod("worker-1", "uid-2")} }, "", nil, 403, "podMismatch"},
		{"pod without agent label", func(f *enrollFixture) {
			p := enrollAgentPod("worker-1", "uid-1")
			p.Labels = map[string]string{"app": "x"}
			f.e.pods = fakePods{"flow/agent-1": p}
		}, "", nil, 403, "podMismatch"},
		{"bad CSR", nil, "", func(*testing.T) []byte { return []byte("not a csr") }, 400, "badRequest"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newEnrollFixture(t)
			if c.mutate != nil {
				c.mutate(f)
			}
			token := c.token
			switch token {
			case "":
				token = "tok"
			case "-":
				token = ""
			}
			body := csrPEM(t)
			if c.body != nil {
				body = c.body(t)
			}
			w := f.post(token, body)
			if w.Code != c.code {
				t.Fatalf("code = %d, want %d (%s)", w.Code, c.code, w.Body)
			}
			if strings.Contains(w.Body.String(), "worker") || strings.Contains(w.Body.String(), "api down") {
				t.Errorf("response leaks detail: %s", w.Body)
			}
			s := f.e.stats()
			if s.OK != 0 || s.Refused[c.reason] != 1 {
				t.Errorf("stats = %+v, want one %q refusal", s, c.reason)
			}
		})
	}
}

func TestEnroll_RateLimitPerNode(t *testing.T) {
	f := newEnrollFixture(t)
	if w := f.post("tok", csrPEM(t)); w.Code != 200 {
		t.Fatalf("first: %d", w.Code)
	}
	if w := f.post("tok", csrPEM(t)); w.Code != http.StatusTooManyRequests {
		t.Fatalf("second at the same time: %d", w.Code)
	}
	if f.e.stats().Refused["rateLimited"] != 1 {
		t.Errorf("stats = %+v", f.e.stats())
	}
	// Another node is not held back.
	f.rev.id.Extra["authentication.kubernetes.io/node-name"] = []string{"worker-2"}
	f.e.pods = fakePods{"flow/agent-1": enrollAgentPod("worker-2", "uid-1")}
	if w := f.post("tok", csrPEM(t)); w.Code != 200 {
		t.Fatalf("other node: %d", w.Code)
	}
	// The first node may enroll again after the interval.
	f.rev.id.Extra["authentication.kubernetes.io/node-name"] = []string{"worker-1"}
	f.e.pods = fakePods{"flow/agent-1": enrollAgentPod("worker-1", "uid-1")}
	f.now = f.now.Add(6 * time.Second)
	if w := f.post("tok", csrPEM(t)); w.Code != 200 {
		t.Fatalf("after the interval: %d", w.Code)
	}
}

func TestEnroll_OnlyPost(t *testing.T) {
	f := newEnrollFixture(t)
	w := httptest.NewRecorder()
	f.e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/enroll", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET code = %d", w.Code)
	}
}
