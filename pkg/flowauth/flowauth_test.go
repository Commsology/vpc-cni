package flowauth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"testing"
	"time"
)

var t0 = time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

func newCSR(t *testing.T, key any, cn string) []byte {
	t.Helper()
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: cn}}, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}

func p256(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func leaf(t *testing.T, pemBytes []byte) *x509.Certificate {
	t.Helper()
	b, _ := pem.Decode(pemBytes)
	if b == nil {
		t.Fatal("no PEM block")
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestGenerateCA_Properties(t *testing.T) {
	ca, err := GenerateCA(t0)
	if err != nil {
		t.Fatal(err)
	}
	c := leaf(t, ca.CertPEM())
	if !c.IsCA || !c.BasicConstraintsValid {
		t.Error("CA certificate is not a CA")
	}
	if _, ok := c.PublicKey.(*ecdsa.PublicKey); !ok || c.PublicKey.(*ecdsa.PublicKey).Curve != elliptic.P256() {
		t.Error("CA key is not ECDSA P-256")
	}
	if got := c.NotAfter.Sub(c.NotBefore); got < 10*365*24*time.Hour {
		t.Errorf("CA life = %v, want at least 10 years", got)
	}
}

func TestLoadCA_RoundTrip(t *testing.T) {
	ca, _ := GenerateCA(t0)
	keyPEM, err := ca.KeyPEM()
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadCA(ca.CertPEM(), keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	certPEM, _, err := loaded.SignCSR(newCSR(t, p256(t), "x"), "n1", time.Hour, t0)
	if err != nil {
		t.Fatal(err)
	}
	if node, err := NodeFromCert(leaf(t, certPEM), ca.Pool(), t0.Add(time.Minute)); err != nil || node != "n1" {
		t.Fatalf("node = %q, err = %v", node, err)
	}
}

func TestLoadCA_Rejects(t *testing.T) {
	ca, _ := GenerateCA(t0)
	other, _ := GenerateCA(t0)
	otherKey, _ := other.KeyPEM()
	keyPEM, _ := ca.KeyPEM()
	cases := map[string]struct{ cert, key []byte }{
		"garbage cert": {[]byte("x"), keyPEM},
		"garbage key":  {ca.CertPEM(), []byte("x")},
		"mismatched":   {ca.CertPEM(), otherKey},
		"empty":        {nil, nil},
	}
	for name, c := range cases {
		if _, err := LoadCA(c.cert, c.key); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestSignCSR_CertShape(t *testing.T) {
	ca, _ := GenerateCA(t0)
	key := p256(t)
	certPEM, notAfter, err := ca.SignCSR(newCSR(t, key, "ignored"), "worker-1", 24*time.Hour, t0)
	if err != nil {
		t.Fatal(err)
	}
	c := leaf(t, certPEM)
	if c.Subject.CommonName != "flow-agent:worker-1" || len(c.Subject.Names) != 1 {
		t.Errorf("subject = %v", c.Subject)
	}
	if len(c.ExtKeyUsage) != 1 || c.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth {
		t.Errorf("ext key usage = %v", c.ExtKeyUsage)
	}
	if c.IsCA {
		t.Error("leaf is a CA")
	}
	if !c.NotBefore.Equal(t0.Add(-time.Minute)) {
		t.Errorf("NotBefore = %v, want one minute before now", c.NotBefore)
	}
	if !c.NotAfter.Equal(t0.Add(24*time.Hour)) || !notAfter.Equal(c.NotAfter) {
		t.Errorf("NotAfter = %v / %v", c.NotAfter, notAfter)
	}
	if len(c.DNSNames)+len(c.IPAddresses)+len(c.EmailAddresses)+len(c.URIs) != 0 {
		t.Error("leaf has SANs")
	}
	if !c.PublicKey.(*ecdsa.PublicKey).Equal(&key.PublicKey) {
		t.Error("leaf does not carry the CSR's public key")
	}
}

func TestSignCSR_Rejects(t *testing.T) {
	ca, _ := GenerateCA(t0)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	good := newCSR(t, p256(t), "x")
	// A CSR whose signature does not match: flip a byte of the signature.
	b, _ := pem.Decode(good)
	bad := append([]byte{}, b.Bytes...)
	bad[len(bad)-3] ^= 0xff
	badSig := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: bad})

	cases := map[string]struct {
		csr  []byte
		node string
		ttl  time.Duration
	}{
		"not PEM":      {[]byte("nope"), "n1", time.Hour},
		"wrong block":  {pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: b.Bytes}), "n1", time.Hour},
		"rsa key":      {newCSR(t, rsaKey, "x"), "n1", time.Hour},
		"p384 key":     {newCSR(t, p384, "x"), "n1", time.Hour},
		"bad sig":      {badSig, "n1", time.Hour},
		"empty node":   {good, "", time.Hour},
		"zero ttl":     {good, "n1", 0},
		"negative ttl": {good, "n1", -time.Hour},
	}
	for name, c := range cases {
		if _, _, err := ca.SignCSR(c.csr, c.node, c.ttl, t0); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestNodeFromCert(t *testing.T) {
	ca, _ := GenerateCA(t0)
	otherCA, _ := GenerateCA(t0)
	sign := func(c *CA, node string, ttl time.Duration) *x509.Certificate {
		p, _, err := c.SignCSR(newCSR(t, p256(t), "x"), node, ttl, t0)
		if err != nil {
			t.Fatal(err)
		}
		return leaf(t, p)
	}
	// Hand-made leaves signed by the real CA key, to test shapes SignCSR never makes.
	forge := func(tmpl *x509.Certificate) *x509.Certificate {
		tmpl.SerialNumber = big.NewInt(1)
		tmpl.NotBefore, tmpl.NotAfter = t0.Add(-time.Minute), t0.Add(time.Hour)
		tmpl.KeyUsage = x509.KeyUsageDigitalSignature
		if tmpl.ExtKeyUsage == nil {
			tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &p256(t).PublicKey, ca.key)
		if err != nil {
			t.Fatal(err)
		}
		c, _ := x509.ParseCertificate(der)
		return c
	}
	now := t0.Add(time.Minute)
	cases := []struct {
		name string
		cert *x509.Certificate
		now  time.Time
		want string
		fail bool
	}{
		{"good", sign(ca, "worker-1", time.Hour), now, "worker-1", false},
		{"node with colon", sign(ca, "a:b", time.Hour), now, "a:b", false},
		{"expired", sign(ca, "worker-1", time.Hour), t0.Add(2 * time.Hour), "", true},
		{"not yet valid", sign(ca, "worker-1", time.Hour), t0.Add(-time.Hour), "", true},
		{"wrong CA", sign(otherCA, "worker-1", time.Hour), now, "", true},
		{"wrong prefix", forge(&x509.Certificate{Subject: pkix.Name{CommonName: "worker-1"}}), now, "", true},
		{"other prefix", forge(&x509.Certificate{Subject: pkix.Name{CommonName: "flow-agentx:worker-1"}}), now, "", true},
		{"empty node", forge(&x509.Certificate{Subject: pkix.Name{CommonName: "flow-agent:"}}), now, "", true},
		{"extra RDN", forge(&x509.Certificate{Subject: pkix.Name{CommonName: "flow-agent:w", Organization: []string{"o"}}}), now, "", true},
		{"SAN present", forge(&x509.Certificate{Subject: pkix.Name{CommonName: "flow-agent:w"}, DNSNames: []string{"w"}}), now, "", true},
		{"IP SAN present", forge(&x509.Certificate{Subject: pkix.Name{CommonName: "flow-agent:w"}, IPAddresses: []net.IP{net.ParseIP("10.0.0.1")}}), now, "", true},
		{"server auth only", forge(&x509.Certificate{Subject: pkix.Name{CommonName: "flow-agent:w"}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}), now, "", true},
		{"CA leaf", forge(&x509.Certificate{Subject: pkix.Name{CommonName: "flow-agent:w"}, IsCA: true, BasicConstraintsValid: true}), now, "", true},
	}
	for _, c := range cases {
		got, err := NodeFromCert(c.cert, ca.Pool(), c.now)
		if c.fail {
			if err == nil {
				t.Errorf("%s: want an error, got node %q", c.name, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: node = %q, err = %v", c.name, got, err)
		}
	}
	if _, err := NodeFromCert(nil, ca.Pool(), now); err == nil {
		t.Error("nil cert: want an error")
	}
}
