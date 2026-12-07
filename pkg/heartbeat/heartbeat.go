// Package heartbeat lets the two operators of a prod and DR pair see each
// other's site state, so a site that is Active at a lower epoch than a live
// peer can step down by itself. A beat can only demote a site, never promote
// one; a beat that cannot be read or trusted is ignored.
package heartbeat

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Beat is what a site publishes: its own name, the state and epoch its VPCSite
// asks for, and when it was made.
type Beat struct {
	Site  string    `json:"site"`
	Epoch int64     `json:"epoch"`
	State string    `json:"state"`
	Time  time.Time `json:"time"`
}

// envelope is the object stored: the beat as JSON and its Ed25519 signature,
// both base64.
type envelope struct {
	Payload string `json:"payload"`
	Sig     string `json:"sig"`
}

// maxSkew is how far ahead of this clock a beat may be.
const maxSkew = time.Minute

// Sign returns the stored form of b, signed with priv.
func Sign(priv ed25519.PrivateKey, b Beat) ([]byte, error) {
	payload, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope{
		Payload: base64.StdEncoding.EncodeToString(payload),
		Sig:     base64.StdEncoding.EncodeToString(ed25519.Sign(priv, payload)),
	})
}

// Verify reads a stored beat and returns it only if the peer signed it, it
// names wantSite, its state and epoch are valid, and its time is neither older
// than maxAge nor more than a minute ahead of now.
func Verify(pub ed25519.PublicKey, data []byte, wantSite string, now time.Time, maxAge time.Duration) (Beat, error) {
	var env envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return Beat{}, fmt.Errorf("read the heartbeat: %w", err)
	}
	payload, err1 := base64.StdEncoding.DecodeString(env.Payload)
	sig, err2 := base64.StdEncoding.DecodeString(env.Sig)
	if err1 != nil || err2 != nil || len(payload) == 0 {
		return Beat{}, errors.New("read the heartbeat: payload or signature is not base64")
	}
	if len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, payload, sig) {
		return Beat{}, errors.New("the heartbeat signature does not match the peer's public key")
	}
	var b Beat
	if err := json.Unmarshal(payload, &b); err != nil {
		return Beat{}, fmt.Errorf("read the heartbeat: %w", err)
	}
	switch {
	case b.Site != wantSite:
		return Beat{}, fmt.Errorf("the heartbeat is for site %q, not %q", b.Site, wantSite)
	case b.State != "Active" && b.State != "Standby":
		return Beat{}, fmt.Errorf("the heartbeat has an unknown state %q", b.State)
	case b.Epoch < 0:
		return Beat{}, fmt.Errorf("the heartbeat has a negative epoch %d", b.Epoch)
	case now.Sub(b.Time) > maxAge:
		return Beat{}, fmt.Errorf("the heartbeat is too old (%s)", now.Sub(b.Time).Round(time.Second))
	case b.Time.Sub(now) > maxSkew:
		return Beat{}, fmt.Errorf("the heartbeat is from the future (%s ahead)", b.Time.Sub(now).Round(time.Second))
	}
	return b, nil
}

// Decision is what a site does about the peer's beat.
type Decision struct {
	// Demote is true when this site must act as Standby.
	Demote bool
	// Reason says why, in plain words.
	Reason string
}

// Decide says whether a site that asks to be state at epoch must step down:
// only when it is Active and a trusted, fresh beat shows the peer Active at a
// higher epoch. The same epoch is left to the Transit Gateway filters, which
// already keep the two sites from announcing together. No beat means no change.
func Decide(state string, epoch int64, peer *Beat) Decision {
	if state != "Active" || peer == nil || peer.State != "Active" || peer.Epoch <= epoch {
		return Decision{}
	}
	return Decision{
		Demote: true,
		Reason: fmt.Sprintf("site %s is Active at epoch %d, above this site's epoch %d; this site acts as Standby until its VPCSite is set to Standby or its epoch is raised on purpose", peer.Site, peer.Epoch, epoch),
	}
}

// ParsePrivateKey reads a base64 Ed25519 private key: the 64-byte key or the
// 32-byte seed.
func ParsePrivateKey(s string) (ed25519.PrivateKey, error) {
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("the signing key is not base64: %w", err)
	}
	switch len(raw) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(raw), nil
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(raw), nil
	}
	return nil, fmt.Errorf("the signing key is %d bytes; want %d (seed) or %d", len(raw), ed25519.SeedSize, ed25519.PrivateKeySize)
}

// ParsePublicKey reads a base64 Ed25519 public key.
func ParsePublicKey(s string) (ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("the public key is not base64: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("the public key is %d bytes; want %d", len(raw), ed25519.PublicKeySize)
	}
	return ed25519.PublicKey(raw), nil
}
