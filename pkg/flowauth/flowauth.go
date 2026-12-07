// Package flowauth issues and checks the client certificates that flow agents
// use to prove which worker they run on. The collector is its own CA: it signs
// a certificate for a worker after checking the agent's pod, and takes the
// worker's name from the certificate on every later connection.
package flowauth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
)

// CNPrefix starts the common name of every client certificate this package
// signs; the rest of the name is the worker.
const CNPrefix = "flow-agent:"

const (
	caLife        = 10 * 365 * 24 * time.Hour
	backdate      = time.Minute
	pemCertType   = "CERTIFICATE"
	pemCSRType    = "CERTIFICATE REQUEST"
	pemKeyType    = "EC PRIVATE KEY"
	serialMaxBits = 128
)

// CA signs client certificates. It is safe for concurrent use.
type CA struct {
	cert    *x509.Certificate
	key     *ecdsa.PrivateKey
	certPEM []byte
}

// GenerateCA makes a new self-signed ECDSA P-256 CA that is valid from now
// for ten years.
func GenerateCA(now time.Time) (*CA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generating the CA key: %w", err)
	}
	serial, err := newSerial()
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "flow-agent-ca"},
		NotBefore:             now.Add(-backdate),
		NotAfter:              now.Add(caLife),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("signing the CA certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &CA{cert: cert, key: key, certPEM: pem.EncodeToMemory(&pem.Block{Type: pemCertType, Bytes: der})}, nil
}

// LoadCA reads a CA from a PEM certificate and its PEM EC private key.
func LoadCA(certPEM, keyPEM []byte) (*CA, error) {
	cb, _ := pem.Decode(certPEM)
	if cb == nil || cb.Type != pemCertType {
		return nil, errors.New("the CA certificate is not PEM")
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parsing the CA certificate: %w", err)
	}
	if !cert.IsCA {
		return nil, errors.New("the certificate is not a CA")
	}
	kb, _ := pem.Decode(keyPEM)
	if kb == nil {
		return nil, errors.New("the CA key is not PEM")
	}
	key, err := x509.ParseECPrivateKey(kb.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parsing the CA key: %w", err)
	}
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok || !pub.Equal(&key.PublicKey) {
		return nil, errors.New("the CA key does not match the CA certificate")
	}
	return &CA{cert: cert, key: key, certPEM: pem.EncodeToMemory(&pem.Block{Type: pemCertType, Bytes: cb.Bytes})}, nil
}

// CertPEM is the CA certificate in PEM form.
func (c *CA) CertPEM() []byte { return append([]byte(nil), c.certPEM...) }

// KeyPEM is the CA private key in PEM form.
func (c *CA) KeyPEM() ([]byte, error) {
	der, err := x509.MarshalECPrivateKey(c.key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: pemKeyType, Bytes: der}), nil
}

// Pool is a certificate pool that holds only this CA.
func (c *CA) Pool() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(c.cert)
	return p
}

// SignCSR signs a client certificate for node from a PEM certificate request.
// The request must carry an ECDSA P-256 key and a valid signature; nothing
// else in it is used. The certificate's only name is "flow-agent:<node>", it
// is valid for client authentication only, and it lives for ttl from now (its
// start is one minute earlier, for clock skew).
func (c *CA) SignCSR(csrPEM []byte, node string, ttl time.Duration, now time.Time) ([]byte, time.Time, error) {
	if node == "" {
		return nil, time.Time{}, errors.New("no node name")
	}
	if ttl <= 0 {
		return nil, time.Time{}, errors.New("the certificate life must be positive")
	}
	b, _ := pem.Decode(csrPEM)
	if b == nil || b.Type != pemCSRType {
		return nil, time.Time{}, errors.New("the request is not a PEM certificate request")
	}
	csr, err := x509.ParseCertificateRequest(b.Bytes)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("parsing the request: %w", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, time.Time{}, fmt.Errorf("the request signature is wrong: %w", err)
	}
	pub, ok := csr.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return nil, time.Time{}, errors.New("the request key is not ECDSA P-256")
	}
	serial, err := newSerial()
	if err != nil {
		return nil, time.Time{}, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: CNPrefix + node},
		NotBefore:             now.Add(-backdate),
		NotAfter:              now.Add(ttl),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, c.cert, pub, c.key)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("signing the certificate: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: pemCertType, Bytes: der}), tmpl.NotAfter, nil
}

// NodeFromCert checks that cert was signed by the CA in pool, is valid at now
// for client authentication, and has exactly the shape SignCSR makes: one name,
// "flow-agent:<node>", and no alternative names. It returns the node.
func NodeFromCert(cert *x509.Certificate, pool *x509.CertPool, now time.Time) (string, error) {
	if cert == nil {
		return "", errors.New("no certificate")
	}
	if _, err := cert.Verify(x509.VerifyOptions{
		Roots:       pool,
		CurrentTime: now,
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		return "", fmt.Errorf("certificate not accepted: %w", err)
	}
	if cert.IsCA {
		return "", errors.New("a CA certificate is not an agent certificate")
	}
	if len(cert.Subject.Names) != 1 || len(cert.DNSNames)+len(cert.IPAddresses)+len(cert.EmailAddresses)+len(cert.URIs) != 0 {
		return "", errors.New("certificate has names this CA does not issue")
	}
	node, ok := strings.CutPrefix(cert.Subject.CommonName, CNPrefix)
	if !ok || node == "" {
		return "", errors.New("certificate name is not an agent name")
	}
	return node, nil
}

func newSerial() (*big.Int, error) {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), serialMaxBits))
	if err != nil {
		return nil, fmt.Errorf("making a serial number: %w", err)
	}
	return n, nil
}
