package v1alpha1

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

// The admission policy that guards the Secrets a VPCSiteVPN names lives in the
// Helm chart. This test renders it with helm (it skips when helm is missing),
// installs it in the envtest API server and sends requests as a user who may read
// only some Secrets. Run it with make test-cel.

const (
	policyDenied   = "may not read a Secret this VPN names"
	policyTooMany  = "at most 28 per change"
	readableSecret = 28 // r00 to r27, each readable by the test user
)

// pskConn is a connection whose pre-shared key is in Secret secret under key.
func pskConn(name, secret, key string) m {
	return conn(name, m{"pskRef": m{"name": secret, "key": key}})
}

// readableName is the i-th of the extra Secrets the test user may read.
func readableName(i int) string { return fmt.Sprintf("r%02d", i) }

func renderSiteVPNPolicy(t *testing.T) []*unstructured.Unstructured {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm not installed")
	}
	var out, stderr bytes.Buffer
	cmd := exec.Command("helm", "template", "r", "../../deploy/helm/rovs-vpc-cni-lite", "-n", "ns",
		"--set", "gateway.image=example.invalid/router@sha256:0", "--set", "vpc.resourceGroupID=rg",
		"--show-only", "templates/site-vpn-key-admission-policy.yaml")
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("helm template: %v\n%s", err, stderr.String())
	}
	var objs []*unstructured.Unstructured
	dec := k8syaml.NewYAMLOrJSONDecoder(&out, 4096)
	for {
		u := &unstructured.Unstructured{}
		if err := dec.Decode(&u.Object); err != nil {
			break
		}
		if len(u.Object) > 0 {
			objs = append(objs, u)
		}
	}
	if len(objs) != 2 {
		t.Fatalf("want the policy and its binding, got %d objects", len(objs))
	}
	return objs
}

func TestPolicy_SiteVPNCertRefs(t *testing.T) {
	ns := celNamespace(t)
	ctx := context.Background()

	for _, o := range renderSiteVPNPolicy(t) {
		if err := celClient.Create(ctx, o); err != nil {
			t.Fatal(err)
		}
		o := o
		t.Cleanup(func() { _ = celClient.Delete(ctx, o) })
	}

	// A user who may read three Secrets and write VPCSiteVPNs, and nothing else.
	readable := []string{"psk", "site-cert", "site-ca", "psk-0", "psk-1", "psk-2"}
	for i := 0; i < readableSecret; i++ {
		readable = append(readable, readableName(i))
	}
	role := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: "vpn-writer", Namespace: ns},
		Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{GroupVersion.Group}, Resources: []string{"vpcsitevpns"}, Verbs: []string{"get", "create", "update"}},
			{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get"}, ResourceNames: readable},
		},
	}
	binding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "vpn-writer", Namespace: ns},
		Subjects:   []rbacv1.Subject{{Kind: "User", Name: "policy-tester", APIGroup: rbacv1.GroupName}},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: "vpn-writer"},
	}
	for _, o := range []client.Object{role, binding} {
		if err := celClient.Create(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	user, err := celEnv.AddUser(envtest.User{Name: "policy-tester"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	userClient, err := client.New(user.Config(), client.Options{})
	if err != nil {
		t.Fatal(err)
	}

	withConns := func(name string, conns ...m) *unstructured.Unstructured {
		c := make([]any, len(conns))
		for i := range conns {
			c[i] = conns[i]
		}
		return vpnObject(ns, name, m{"connections": c})
	}

	// The policy and the user's rights take a moment to take effect: wait until a
	// Secret the user may not read is refused.
	deadline := time.Now().Add(30 * time.Second)
	for i := 0; ; i++ {
		err := userClient.Create(ctx, withConns("probe", certConn("a", m{"certRef": "other-cert", "peerCARef": "site-ca"})))
		if err != nil && strings.Contains(err.Error(), policyDenied) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the policy never took effect, last result: %v", err)
		}
		_ = celClient.Delete(ctx, withConns("probe"))
		time.Sleep(500 * time.Millisecond)
	}

	denied := func(t *testing.T, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), policyDenied) {
			t.Fatalf("want denied by the policy, got: %v", err)
		}
	}
	// distinct makes one connection per Secret name.
	distinct := func(names ...string) []m {
		out := make([]m, len(names))
		for i, n := range names {
			out[i] = pskConn(fmt.Sprintf("c%d", i), n, "key")
		}
		return out
	}
	readableNames := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = readableName(i)
		}
		return out
	}

	t.Run("readable cert and CA are allowed", func(t *testing.T) {
		if err := userClient.Create(ctx, withConns("ok", certConn("a", m{"certRef": "site-cert", "peerCARef": "site-ca"}))); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a connection without pskRef is allowed when its Secrets are readable", func(t *testing.T) {
		if err := userClient.Create(ctx, withConns("mixed",
			conn("psk", nil), certConn("cert", m{"certRef": "site-cert", "peerCARef": "site-ca"}))); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a certificate Secret the user cannot read is denied", func(t *testing.T) {
		denied(t, userClient.Create(ctx, withConns("bad-cert", certConn("a", m{"certRef": "other-cert", "peerCARef": "site-ca"}))))
	})
	t.Run("a CA Secret the user cannot read is denied", func(t *testing.T) {
		denied(t, userClient.Create(ctx, withConns("bad-ca", certConn("a", m{"certRef": "site-cert", "peerCARef": "other-ca"}))))
	})
	t.Run("a pskRef Secret the user cannot read is denied", func(t *testing.T) {
		denied(t, userClient.Create(ctx, withConns("bad-psk", conn("a", m{"pskRef": m{"name": "other-psk", "key": "key"}}))))
	})

	t.Run("an update that leaves the connection as it was is allowed", func(t *testing.T) {
		// Written by an administrator, so it names Secrets the user cannot read.
		if err := celClient.Create(ctx, withConns("existing", certConn("a", m{"certRef": "other-cert", "peerCARef": "other-ca"}))); err != nil {
			t.Fatal(err)
		}
		get := func() *unstructured.Unstructured {
			u := &unstructured.Unstructured{}
			u.SetGroupVersionKind(GroupVersion.WithKind("VPCSiteVPN"))
			if err := userClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: "existing"}, u); err != nil {
				t.Fatal(err)
			}
			return u
		}

		u := get()
		_ = unstructured.SetNestedStringSlice(u.Object, []string{"10.2.0.0/24"}, "spec", "localNetworks")
		if err := userClient.Update(ctx, u); err != nil {
			t.Fatalf("an unchanged connection must not be checked again: %v", err)
		}

		for field, value := range map[string]string{"peerCARef": "another-ca", "certRef": "another-cert", "peerID": "CN=other.example.com"} {
			u := get()
			conns, _, _ := unstructured.NestedSlice(u.Object, "spec", "connections")
			conns[0].(map[string]any)[field] = value
			_ = unstructured.SetNestedSlice(u.Object, conns, "spec", "connections")
			err := userClient.Update(ctx, u)
			if err == nil || !strings.Contains(err.Error(), policyDenied) {
				t.Fatalf("changing %s must be checked, got: %v", field, err)
			}
		}
	})

	// The authorizer check is costly: the API server allows only 2 per expression
	// and 28 per request. These cases sit on and around those limits.
	t.Run("three PSK connections and a certificate connection are allowed", func(t *testing.T) {
		if err := userClient.Create(ctx, withConns("live",
			pskConn("a", "psk-0", "key"), pskConn("b", "psk-1", "key"), pskConn("c", "psk-2", "key"),
			certConn("d", m{"certRef": "site-cert", "peerCARef": "site-ca"}))); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("50 connections sharing one Secret are allowed", func(t *testing.T) {
		conns := make([]m, 50)
		for i := range conns {
			conns[i] = pskConn(fmt.Sprintf("c%d", i), "psk", fmt.Sprintf("k%d", i))
		}
		if err := userClient.Create(ctx, withConns("shared", conns...)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("20 distinct readable Secrets are allowed", func(t *testing.T) {
		if err := userClient.Create(ctx, withConns("twenty", distinct(readableNames(20)...)...)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("28 distinct readable Secrets are allowed", func(t *testing.T) {
		if err := userClient.Create(ctx, withConns("twenty-eight", distinct(readableNames(28)...)...)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("one unreadable Secret among many is denied", func(t *testing.T) {
		denied(t, userClient.Create(ctx, withConns("one-bad", distinct(append(readableNames(19), "other-psk")...)...)))
	})
	t.Run("29 distinct Secrets are refused with the limit message", func(t *testing.T) {
		err := userClient.Create(ctx, withConns("twenty-nine", distinct(append(readableNames(28), "psk")...)...))
		if err == nil || !strings.Contains(err.Error(), policyTooMany) || !strings.Contains(err.Error(), "names 29 Secrets") {
			t.Fatalf("want refused for naming too many Secrets, got: %v", err)
		}
	})
	t.Run("turning connections off in a 50-connection VPN checks nothing", func(t *testing.T) {
		// Written by an administrator with a Secret the user cannot read: any check fails.
		conns := make([]m, 50)
		for i := range conns {
			conns[i] = pskConn(fmt.Sprintf("c%d", i), "other-psk", fmt.Sprintf("k%d", i))
		}
		if err := celClient.Create(ctx, withConns("toggle", conns...)); err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(GroupVersion.WithKind("VPCSiteVPN"))
		if err := userClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: "toggle"}, u); err != nil {
			t.Fatal(err)
		}
		got, _, _ := unstructured.NestedSlice(u.Object, "spec", "connections")
		for _, c := range got {
			c.(map[string]any)["enabled"] = false
		}
		_ = unstructured.SetNestedSlice(u.Object, got, "spec", "connections")
		if err := userClient.Update(ctx, u); err != nil {
			t.Fatalf("toggling enabled must not check any Secret: %v", err)
		}
	})
	t.Run("changing every one of 50 certificate connections is allowed", func(t *testing.T) {
		// The largest name list a VPN can make (100 references, all to be checked),
		// compared with 50 old connections.
		conns := make([]m, 50)
		for i := range conns {
			conns[i] = certConn(fmt.Sprintf("c%d", i), m{"certRef": "site-cert", "peerCARef": "site-ca",
				"translate": []any{m{"local": "10.1.0.0/24", "mapped": "10.200.0.0/24"}}})
		}
		if err := celClient.Create(ctx, withConns("all-certs", conns...)); err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(GroupVersion.WithKind("VPCSiteVPN"))
		if err := userClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: "all-certs"}, u); err != nil {
			t.Fatal(err)
		}
		got, _, _ := unstructured.NestedSlice(u.Object, "spec", "connections")
		for _, c := range got {
			c.(map[string]any)["peerID"] = "CN=new.example.com"
		}
		_ = unstructured.SetNestedSlice(u.Object, got, "spec", "connections")
		if err := userClient.Update(ctx, u); err != nil {
			t.Fatalf("want allowed, got: %v", err)
		}
	})
}
