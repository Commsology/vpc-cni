package v1alpha1

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

// These tests run the CRD's validation rules against a real API server. They
// need the envtest binaries; without KUBEBUILDER_ASSETS they are skipped, so
// go test ./... stays green on a machine that does not have them. Run them
// with make test-cel.

var celClient client.Client

// celEnv is the running API server, for tests that need another user.
var celEnv *envtest.Environment

func TestMain(m *testing.M) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		os.Exit(m.Run())
	}
	env := &envtest.Environment{CRDDirectoryPaths: []string{"../../deploy/helm/rovs-vpc-cni-lite/crds"}}
	cfg, err := env.Start()
	if err != nil {
		fmt.Fprintln(os.Stderr, "envtest start:", err)
		os.Exit(1)
	}
	celEnv = env
	celClient, err = client.New(cfg, client.Options{})
	if err != nil {
		fmt.Fprintln(os.Stderr, "envtest client:", err)
		_ = env.Stop()
		os.Exit(1)
	}
	code := m.Run()
	_ = env.Stop()
	os.Exit(code)
}

type m = map[string]any

// celNamespace makes a fresh namespace, or skips the test when there is no API server.
func celNamespace(t *testing.T) string {
	t.Helper()
	if celClient == nil {
		t.Skip("KUBEBUILDER_ASSETS not set; run make test-cel")
	}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "cel-"}}
	if err := celClient.Create(context.Background(), ns); err != nil {
		t.Fatal(err)
	}
	return ns.Name
}

func conn(name string, extra m) m {
	c := m{
		"name":         name,
		"peerAddress":  "203.0.113.10",
		"peerNetworks": []any{"192.168.0.0/24"},
		"pskRef":       m{"name": "psk", "key": "key"},
	}
	for k, v := range extra {
		if v == nil {
			delete(c, k)
		} else {
			c[k] = v
		}
	}
	return c
}

func certConn(name string, extra m) m {
	e := m{"pskRef": nil, "certRef": "cert", "peerID": "CN=peer.example.com", "peerCARef": "ca"}
	for k, v := range extra {
		e[k] = v
	}
	return conn(name, e)
}

func vpnObject(ns, name string, spec m) *unstructured.Unstructured {
	base := m{
		"provider":      "gateway",
		"mode":          "route",
		"gatewayRef":    "gw",
		"localNetworks": []any{"10.1.0.0/24"},
		"connections":   []any{conn("a", nil)},
	}
	for k, v := range spec {
		if v == nil {
			delete(base, k)
		} else {
			base[k] = v
		}
	}
	u := &unstructured.Unstructured{Object: m{"spec": base}}
	u.SetGroupVersionKind(GroupVersion.WithKind("VPCSiteVPN"))
	u.SetNamespace(ns)
	u.SetName(name)
	return u
}

func vpcSpec(extra m) m {
	s := m{"provider": "vpc", "subnetRef": "sn", "gatewayRef": nil}
	for k, v := range extra {
		s[k] = v
	}
	return s
}

func connections(n int) []any {
	out := make([]any, n)
	for i := range out {
		out[i] = conn(fmt.Sprintf("c%d", i), nil)
	}
	return out
}

func create(t *testing.T, spec m) error {
	t.Helper()
	ns := celNamespace(t)
	return celClient.Create(context.Background(), vpnObject(ns, "v", spec))
}

func accepted(t *testing.T, spec m) {
	t.Helper()
	if err := create(t, spec); err != nil {
		t.Fatalf("want accepted, got: %v", err)
	}
}

func refused(t *testing.T, spec m, msg string) {
	t.Helper()
	err := create(t, spec)
	if err == nil {
		t.Fatalf("want refused with %q, got accepted", msg)
	}
	if !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), msg) {
		t.Fatalf("want refused with %q, got: %v", msg, err)
	}
}

func TestCEL_GatewayNeedsGatewayRef(t *testing.T) {
	refused(t, m{"gatewayRef": nil}, "provider gateway needs gatewayRef")
}

func TestCEL_GatewayRefusesSubnetRef(t *testing.T) {
	refused(t, m{"subnetRef": "sn"}, "provider gateway does not take subnetRef")
}

func TestCEL_VPCRefusesGatewayRef(t *testing.T) {
	accepted(t, vpcSpec(nil))
	refused(t, vpcSpec(m{"gatewayRef": "gw"}), "provider vpc does not take gatewayRef")
}

func TestCEL_VPCAtMost10Connections(t *testing.T) {
	accepted(t, vpcSpec(m{"connections": connections(10)}))
	refused(t, vpcSpec(m{"connections": connections(11)}), "provider vpc holds at most 10 connections")
}

func TestCEL_Gateway50Connections(t *testing.T) {
	accepted(t, m{"connections": connections(50)})
	err := create(t, m{"connections": connections(51)})
	if err == nil || !strings.Contains(err.Error(), "Too many") && !strings.Contains(err.Error(), "must have at most 50") {
		t.Fatalf("51 connections must be refused for being too many, got: %v", err)
	}
}

func TestCEL_Gateway50CertConnectionsWithTranslate(t *testing.T) {
	tr := make([]any, 16)
	for i := range tr {
		tr[i] = m{"local": fmt.Sprintf("10.1.%d.0/24", i), "mapped": fmt.Sprintf("10.200.%d.0/24", i)}
	}
	conns := make([]any, 50)
	for i := range conns {
		conns[i] = certConn(fmt.Sprintf("c%d", i), m{"translate": tr})
	}
	accepted(t, m{"connections": conns})
}

func TestCEL_ProviderImmutable(t *testing.T) {
	ns := celNamespace(t)
	ctx := context.Background()
	u := vpnObject(ns, "v", nil)
	if err := celClient.Create(ctx, u); err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedField(u.Object, "vpc", "spec", "provider"); err != nil {
		t.Fatal(err)
	}
	err := celClient.Update(ctx, u)
	if err == nil || !strings.Contains(err.Error(), "provider cannot change") {
		t.Fatalf("want provider immutable, got: %v", err)
	}
}

func TestCEL_DPDTimeoutNotBelowInterval(t *testing.T) {
	dpd := func(i, to int64) m { return m{"dpd": m{"intervalSeconds": i, "timeoutSeconds": to}} }
	accepted(t, m{"connections": []any{conn("a", dpd(10, 30))}})
	refused(t, m{"connections": []any{conn("a", dpd(30, 10))}}, "timeoutSeconds must not be below intervalSeconds")
}

func TestCEL_EitherPSKOrCert(t *testing.T) {
	accepted(t, m{"connections": []any{certConn("a", nil)}})
	refused(t, m{"connections": []any{certConn("a", m{"pskRef": m{"name": "psk", "key": "key"}})}}, "set either pskRef or certRef")
	refused(t, m{"connections": []any{conn("a", m{"pskRef": nil})}}, "set either pskRef or certRef")
}

func TestCEL_CertNeedsPeerIDAndCA(t *testing.T) {
	refused(t, m{"connections": []any{certConn("a", m{"peerID": nil})}}, "certRef needs peerID and peerCARef")
	refused(t, m{"connections": []any{certConn("a", m{"peerCARef": nil})}}, "certRef needs peerID and peerCARef")
}

func TestCEL_PeerIDWithoutCertRefused(t *testing.T) {
	refused(t, m{"connections": []any{conn("a", m{"peerID": "CN=x"})}}, "peerID and peerCARef are for certRef")
	refused(t, m{"connections": []any{conn("a", m{"peerCARef": "ca"})}}, "peerID and peerCARef are for certRef")
}

func TestCEL_PeerIDPattern(t *testing.T) {
	refused(t, m{"connections": []any{certConn("a", m{"peerID": `CN=a\`})}}, "peerID")
	accepted(t, m{"connections": []any{certConn("a", m{"peerID": "CN=peer.example.com"})}})
}

func TestCEL_VPCRefusesCertAndTranslate(t *testing.T) {
	const msg = "ike, esp, dpd, certRef and translate are for provider gateway only"
	refused(t, vpcSpec(m{"connections": []any{certConn("a", nil)}}), msg)
	refused(t, vpcSpec(m{"connections": []any{conn("a", m{"translate": []any{m{"local": "10.1.0.0/24", "mapped": "10.200.0.0/24"}}})}}), msg)
	accepted(t, m{"connections": []any{conn("a", m{"translate": []any{m{"local": "10.1.0.0/24", "mapped": "10.200.0.0/24"}}})}})
}

func TestCEL_TranslateCIDRPattern(t *testing.T) {
	tr := func(l, mp string) m {
		return m{"connections": []any{conn("a", m{"translate": []any{m{"local": l, "mapped": mp}}})}}
	}
	accepted(t, tr("10.1.0.0/24", "10.200.0.0/24"))
	refused(t, tr("10.1.0.0", "10.200.0.0/24"), "should match")
	refused(t, tr("10.1.0.0/24", "mapped"), "should match")
}
