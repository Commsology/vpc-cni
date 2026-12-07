package main

import (
	"crypto/tls"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	authAddress   = "address"
	authMTLS      = "mtls"
	minCertTTL    = 5 * time.Minute
	defaultTTL    = 24 * time.Hour
	defaultServer = "/tls/serving"
	enrollAddr    = ":9998"
)

// authConfig is how the collector decides which worker sent a batch.
type authConfig struct {
	Mode       string // authAddress (default) or authMTLS
	CertTTL    time.Duration
	ServingDir string // holds tls.crt and tls.key
	// The rest are needed only in mtls mode.
	CASecret            string
	Namespace           string
	AgentServiceAccount string
}

func loadAuthConfig(getenv func(string) string) (authConfig, error) {
	c := authConfig{
		Mode:       getenv("FLOW_AUTH"),
		CertTTL:    defaultTTL,
		ServingDir: getenv("FLOW_SERVING_CERT_DIR"),
	}
	if c.Mode == "" {
		c.Mode = authAddress
	}
	if c.Mode != authAddress && c.Mode != authMTLS {
		return authConfig{}, fmt.Errorf("FLOW_AUTH must be %q or %q, got %q", authAddress, authMTLS, c.Mode)
	}
	if c.ServingDir == "" {
		c.ServingDir = defaultServer
	}
	if s := getenv("FLOW_CERT_TTL"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d < minCertTTL {
			return authConfig{}, fmt.Errorf("FLOW_CERT_TTL must be a duration of at least %v, got %q", minCertTTL, s)
		}
		c.CertTTL = d
	}
	if c.Mode == authMTLS {
		c.CASecret, c.Namespace, c.AgentServiceAccount = getenv("FLOW_CA_SECRET"), getenv("POD_NAMESPACE"), getenv("FLOW_AGENT_SERVICEACCOUNT")
		for name, v := range map[string]string{"FLOW_CA_SECRET": c.CASecret, "POD_NAMESPACE": c.Namespace, "FLOW_AGENT_SERVICEACCOUNT": c.AgentServiceAccount} {
			if v == "" {
				return authConfig{}, fmt.Errorf("%s is required when FLOW_AUTH is %q", name, authMTLS)
			}
		}
	}
	return c, nil
}

// certReloader serves the collector's serving certificate and picks up a
// renewed one from the same files without a restart.
type certReloader struct {
	crt, key string
	mu       sync.Mutex
	cert     *tls.Certificate
	crtMod   time.Time
	keyMod   time.Time
}

func newCertReloader(dir string) (*certReloader, error) {
	r := &certReloader{crt: filepath.Join(dir, "tls.crt"), key: filepath.Join(dir, "tls.key")}
	if _, err := r.get(nil); err != nil {
		return nil, fmt.Errorf("loading the serving certificate from %s: %w", dir, err)
	}
	return r, nil
}

// get is a tls.Config.GetCertificate.
func (r *certReloader) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ci, err1 := os.Stat(r.crt)
	ki, err2 := os.Stat(r.key)
	if err1 != nil || err2 != nil {
		if r.cert != nil {
			return r.cert, nil // keep serving what we have
		}
		if err1 != nil {
			return nil, err1
		}
		return nil, err2
	}
	if r.cert != nil && ci.ModTime().Equal(r.crtMod) && ki.ModTime().Equal(r.keyMod) {
		return r.cert, nil
	}
	c, err := tls.LoadX509KeyPair(r.crt, r.key)
	if err != nil {
		if r.cert != nil {
			return r.cert, nil // a half-written renewal: keep the old one
		}
		return nil, err
	}
	r.cert, r.crtMod, r.keyMod = &c, ci.ModTime(), ki.ModTime()
	return r.cert, nil
}
