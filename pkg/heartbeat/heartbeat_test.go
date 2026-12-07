package heartbeat

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)

func keys(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func signed(t *testing.T, priv ed25519.PrivateKey, b Beat) []byte {
	t.Helper()
	data, err := Sign(priv, b)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestVerify_AcceptsAFreshBeatFromThePeer(t *testing.T) {
	pub, priv := keys(t)
	b := Beat{Site: "prod", Epoch: 3, State: "Active", Time: t0}
	got, err := Verify(pub, signed(t, priv, b), "prod", t0.Add(30*time.Second), 2*time.Minute)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if got != b {
		t.Fatalf("got %+v, want %+v", got, b)
	}
}

func TestVerify_RefusesWhatCannotBeTrusted(t *testing.T) {
	pub, priv := keys(t)
	otherPub, otherPriv := keys(t)
	_ = otherPub
	good := Beat{Site: "prod", Epoch: 3, State: "Active", Time: t0}
	now := t0.Add(30 * time.Second)
	tampered := signed(t, priv, good)
	var env map[string]string
	if err := json.Unmarshal(tampered, &env); err != nil {
		t.Fatal(err)
	}
	forged, _ := json.Marshal(Beat{Site: "prod", Epoch: 99, State: "Active", Time: t0})
	env["payload"] = base64.StdEncoding.EncodeToString(forged)
	tamperedData, _ := json.Marshal(env)

	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"signed with another key", signed(t, otherPriv, good), "signature"},
		{"payload changed after signing", tamperedData, "signature"},
		{"the wrong site", signed(t, priv, Beat{Site: "dr", Epoch: 3, State: "Active", Time: t0}), "site"},
		{"an unknown state", signed(t, priv, Beat{Site: "prod", Epoch: 3, State: "Maybe", Time: t0}), "state"},
		{"a negative epoch", signed(t, priv, Beat{Site: "prod", Epoch: -1, State: "Active", Time: t0}), "epoch"},
		{"stale", signed(t, priv, Beat{Site: "prod", Epoch: 3, State: "Active", Time: t0.Add(-10 * time.Minute)}), "old"},
		{"from the future", signed(t, priv, Beat{Site: "prod", Epoch: 3, State: "Active", Time: t0.Add(10 * time.Minute)}), "future"},
		{"not json", []byte("nope"), "read"},
		{"empty", nil, "read"},
	}
	for _, c := range cases {
		_, err := Verify(pub, c.data, "prod", now, 2*time.Minute)
		if err == nil {
			t.Errorf("%s: accepted", c.name)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %q, want it to mention %q", c.name, err, c.want)
		}
	}
}

func TestVerify_ToleratesSmallClockSkew(t *testing.T) {
	pub, priv := keys(t)
	b := Beat{Site: "prod", Epoch: 1, State: "Standby", Time: t0.Add(30 * time.Second)}
	if _, err := Verify(pub, signed(t, priv, b), "prod", t0, 2*time.Minute); err != nil {
		t.Fatalf("a beat 30 s ahead was refused: %v", err)
	}
}

func TestDecide(t *testing.T) {
	active := func(e int64) Beat { return Beat{Site: "prod", Epoch: e, State: "Active", Time: t0} }
	standby := Beat{Site: "prod", Epoch: 9, State: "Standby", Time: t0}
	cases := []struct {
		name    string
		state   string
		epoch   int64
		peer    *Beat
		demote  bool
		mention string
	}{
		{"peer Active at a higher epoch: demote", "Active", 2, ptr(active(3)), true, "epoch 3"},
		{"peer Active at the same epoch: leave it to the filters", "Active", 3, ptr(active(3)), false, ""},
		{"peer Active at a lower epoch: stay", "Active", 3, ptr(active(2)), false, ""},
		{"peer Standby at any epoch: stay", "Active", 1, &standby, false, ""},
		{"no beat from the peer: stay", "Active", 1, nil, false, ""},
		{"this site is Standby: nothing to demote", "Standby", 1, ptr(active(5)), false, ""},
	}
	for _, c := range cases {
		d := Decide(c.state, c.epoch, c.peer)
		if d.Demote != c.demote {
			t.Errorf("%s: Demote = %v, want %v", c.name, d.Demote, c.demote)
		}
		if c.mention != "" && !strings.Contains(d.Reason, c.mention) {
			t.Errorf("%s: reason %q, want it to mention %q", c.name, d.Reason, c.mention)
		}
	}
}

func ptr(b Beat) *Beat { return &b }

func TestParseKeys(t *testing.T) {
	pub, priv := keys(t)
	gotPriv, err := ParsePrivateKey(base64.StdEncoding.EncodeToString(priv))
	if err != nil || !gotPriv.Equal(priv) {
		t.Fatalf("64-byte private key: %v", err)
	}
	gotSeed, err := ParsePrivateKey(base64.StdEncoding.EncodeToString(priv.Seed()))
	if err != nil || !gotSeed.Equal(priv) {
		t.Fatalf("32-byte seed: %v", err)
	}
	gotPub, err := ParsePublicKey(base64.StdEncoding.EncodeToString(pub))
	if err != nil || !gotPub.Equal(pub) {
		t.Fatalf("public key: %v", err)
	}
	for _, bad := range []string{"", "not base64!!", base64.StdEncoding.EncodeToString([]byte("short"))} {
		if _, err := ParsePrivateKey(bad); err == nil {
			t.Errorf("private key %q accepted", bad)
		}
		if _, err := ParsePublicKey(bad); err == nil {
			t.Errorf("public key %q accepted", bad)
		}
	}
}
