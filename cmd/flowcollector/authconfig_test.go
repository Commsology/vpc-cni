package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func envMap(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestLoadAuthConfig(t *testing.T) {
	cases := []struct {
		name    string
		env     map[string]string
		want    authConfig
		wantErr bool
	}{
		{"default is address mode", map[string]string{}, authConfig{Mode: "address", CertTTL: 24 * time.Hour, ServingDir: "/tls/serving"}, false},
		{"mtls", map[string]string{
			"FLOW_AUTH": "mtls", "FLOW_CA_SECRET": "ca", "POD_NAMESPACE": "flow", "FLOW_AGENT_SERVICEACCOUNT": "agent", "FLOW_CERT_TTL": "12h", "FLOW_SERVING_CERT_DIR": "/s",
		}, authConfig{Mode: "mtls", CertTTL: 12 * time.Hour, ServingDir: "/s", CASecret: "ca", Namespace: "flow", AgentServiceAccount: "agent"}, false},
		{"unknown mode", map[string]string{"FLOW_AUTH": "tls"}, authConfig{}, true},
		{"mtls without CA secret", map[string]string{"FLOW_AUTH": "mtls", "POD_NAMESPACE": "flow", "FLOW_AGENT_SERVICEACCOUNT": "a"}, authConfig{}, true},
		{"mtls without namespace", map[string]string{"FLOW_AUTH": "mtls", "FLOW_CA_SECRET": "ca", "FLOW_AGENT_SERVICEACCOUNT": "a"}, authConfig{}, true},
		{"mtls without service account", map[string]string{"FLOW_AUTH": "mtls", "FLOW_CA_SECRET": "ca", "POD_NAMESPACE": "flow"}, authConfig{}, true},
		{"bad ttl", map[string]string{"FLOW_CERT_TTL": "soon"}, authConfig{}, true},
		{"ttl too short", map[string]string{"FLOW_CERT_TTL": "1s"}, authConfig{}, true},
	}
	for _, c := range cases {
		got, err := loadAuthConfig(envMap(c.env))
		if c.wantErr {
			if err == nil {
				t.Errorf("%s: want an error", c.name)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: got %+v, err %v; want %+v", c.name, got, err, c.want)
		}
	}
}

func TestCertReloader_PicksUpNewFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(cn string) {
		c, k := selfSignedPEM(t, cn)
		if err := os.WriteFile(filepath.Join(dir, "tls.crt"), c, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "tls.key"), k, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("one")
	rl, err := newCertReloader(dir)
	if err != nil {
		t.Fatal(err)
	}
	c1, err := rl.get(nil)
	if err != nil {
		t.Fatal(err)
	}
	write("two")
	// Force a different modification time on filesystems with coarse clocks.
	later := time.Now().Add(time.Hour)
	_ = os.Chtimes(filepath.Join(dir, "tls.crt"), later, later)
	c2, err := rl.get(nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(c1.Certificate[0]) == string(c2.Certificate[0]) {
		t.Error("still serving the old certificate after the files changed")
	}
}

func TestCertReloader_MissingFilesFailAtStart(t *testing.T) {
	if _, err := newCertReloader(t.TempDir()); err == nil {
		t.Fatal("want an error when the serving certificate is missing")
	}
}
