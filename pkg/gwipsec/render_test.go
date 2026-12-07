package gwipsec

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func conn(vpn, name, mode string) Conn {
	return Conn{
		VPN: vpn, Name: name, Mode: mode, Enabled: true,
		PeerAddress:   "203.0.113.9",
		LocalNetworks: []string{"10.1.0.0/24", "10.2.0.0/24"},
		PeerNetworks:  []string{"192.168.0.0/16"},
		Cred:          Credentials{PSK: "s3cret"},
	}
}

func input(conns ...Conn) Input {
	return Input{LocalAddress: "198.51.100.7", UplinkGateway: "10.9.0.1", Conns: conns}
}

func mustRender(t *testing.T, in Input) Rendered {
	t.Helper()
	r, err := Render(in)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	return r
}

func wantAll(t *testing.T, text string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(text, s) {
			t.Errorf("missing %q in:\n%s", s, text)
		}
	}
}

func TestRender_RouteMode(t *testing.T) {
	r := mustRender(t, input(conn("a", "x", "route")))
	wantAll(t, r.Files["swanctl.conf"],
		"t1 {", "version = 2", "encap = yes", "if_id_in = 1", "if_id_out = 1",
		"local_ts = 0.0.0.0/0", "remote_ts = 0.0.0.0/0",
		"local_addrs = 198.51.100.7", "remote_addrs = 203.0.113.9",
		"dpd_action = clear\n", "start_action = start\n", "close_action = none\n",
		"ike-t1 {")
	if strings.Contains(r.Files["swanctl.conf"], "= restart") {
		t.Errorf("a dropped tunnel must not be restarted with its old selectors:\n%s", r.Files["swanctl.conf"])
	}
}

func TestRender_PolicyModeSelectors(t *testing.T) {
	r := mustRender(t, input(conn("a", "x", "policy")))
	s := r.Files["swanctl.conf"]
	wantAll(t, s, "local_ts = 10.1.0.0/24,10.2.0.0/24", "remote_ts = 192.168.0.0/16",
		"dpd_action = clear\n", "start_action = start\n", "close_action = none\n")
	if strings.Contains(s, "if_id_in") || strings.Contains(s, "0.0.0.0/0") {
		t.Errorf("policy mode must have no if_id or wildcard selectors:\n%s", s)
	}
}

func TestRender_DefaultCrypto(t *testing.T) {
	s := mustRender(t, input(conn("a", "x", "route"))).Files["swanctl.conf"]
	wantAll(t, s,
		"proposals = aes256gcm16-prfsha256-ecp256,aes256gcm16-prfsha256-modp2048",
		"esp_proposals = aes256gcm16-ecp256,aes256gcm16-modp2048",
		"dpd_delay = 10", "dpd_timeout = 30")
}

func TestRender_CustomCrypto(t *testing.T) {
	c := conn("a", "x", "route")
	c.IKE = []string{"aes256-sha256-ecp384"}
	c.ESP = []string{"aes128-sha256", "aes256-sha384"}
	c.DPDInterval, c.DPDTimeout = 5, 15
	s := mustRender(t, input(c)).Files["swanctl.conf"]
	wantAll(t, s, "proposals = aes256-sha256-ecp384", "esp_proposals = aes128-sha256,aes256-sha384",
		"dpd_delay = 5", "dpd_timeout = 15")
	if strings.Contains(s, "ecp256") {
		t.Errorf("defaults leaked into custom crypto:\n%s", s)
	}
}

func TestRender_DisabledLeftOutButKeepsID(t *testing.T) {
	off := conn("a", "z-off", "route")
	off.Enabled = false
	r := mustRender(t, input(conn("a", "a-on", "route"), off))
	s := r.Files["swanctl.conf"]
	if strings.Contains(s, "t2") {
		t.Errorf("disabled connection in swanctl.conf:\n%s", s)
	}
	if r.IDs["a/z-off"] != 2 || r.IDs["a/a-on"] != 1 {
		t.Errorf("IDs = %v", r.IDs)
	}
	var doc struct {
		Tunnels []Tunnel `json:"tunnels"`
	}
	if err := json.Unmarshal([]byte(r.Files["tunnels.json"]), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Tunnels) != 2 || doc.Tunnels[1].Enabled || doc.Tunnels[1].IfID != 2 {
		t.Errorf("tunnels = %+v", doc.Tunnels)
	}
}

func TestRender_IDsStableAcrossRerender(t *testing.T) {
	in := input(conn("a", "one", "route"), conn("a", "two", "route"), conn("a", "three", "route"))
	r1 := mustRender(t, in)
	in.Conns = in.Conns[1:]
	in.IDs, in.NextID = r1.IDs, r1.NextID
	r2 := mustRender(t, in)
	for _, k := range []string{"a/two", "a/three"} {
		if r2.IDs[k] != r1.IDs[k] {
			t.Errorf("%s id %d -> %d", k, r1.IDs[k], r2.IDs[k])
		}
	}
	if _, ok := r2.IDs["a/one"]; ok {
		t.Errorf("removed connection kept an id")
	}
	// A new connection never takes the id of a removed one, even when the
	// caller passes only the ids and not the counter.
	in.Conns = append(in.Conns, conn("a", "four", "route"))
	in.IDs = r2.IDs
	in.NextID = 0
	r3 := mustRender(t, in)
	if r3.IDs["a/four"] != 4 {
		t.Errorf("new id = %d, want a fresh 4", r3.IDs["a/four"])
	}
	// Removing and adding in the same render gives the new one a fresh id.
	in2 := input(conn("a", "two", "route"), conn("a", "three", "route"), conn("a", "five", "route"))
	in2.IDs, in2.NextID = r1.IDs, r1.NextID
	r4 := mustRender(t, in2)
	if r4.IDs["a/five"] != 4 || r4.NextID != 5 {
		t.Errorf("five = %d next = %d, want 4 and 5", r4.IDs["a/five"], r4.NextID)
	}
	var doc struct {
		IDs  map[string]int `json:"ids"`
		Next int            `json:"next"`
	}
	if err := json.Unmarshal([]byte(r4.Files["ids.json"]), &doc); err != nil || doc.IDs["a/five"] != 4 || doc.Next != 5 {
		t.Errorf("ids.json = %q (%v)", r4.Files["ids.json"], err)
	}
}

func TestRender_IDsWrapWhenExhausted(t *testing.T) {
	in := input(conn("a", "x", "route"), conn("a", "y", "route"))
	in.IDs = map[string]int{"a/x": 5}
	in.NextID = 1000
	r := mustRender(t, in)
	if r.IDs["a/x"] != 5 || r.IDs["a/y"] != 1 {
		t.Errorf("IDs = %v", r.IDs)
	}
}

func TestRender_RefusesBadInput(t *testing.T) {
	cases := map[string]func(*Input){
		"bad peer address":  func(in *Input) { in.Conns[0].PeerAddress = "nope" },
		"bad local address": func(in *Input) { in.LocalAddress = "nope" },
		"bad mode":          func(in *Input) { in.Conns[0].Mode = "tunnel" },
		"empty PSK":         func(in *Input) { in.Conns[0].Cred.PSK = "" },
		"policy no local":   func(in *Input) { in.Conns[0].Mode = "policy"; in.Conns[0].LocalNetworks = nil },
		"policy no peer":    func(in *Input) { in.Conns[0].Mode = "policy"; in.Conns[0].PeerNetworks = nil },
		"same peer, other PSK": func(in *Input) {
			in.Conns = append(in.Conns, conn("a", "y", "route"))
			in.Conns[1].Cred.PSK = "different"
		},
	}
	for name, mod := range cases {
		in := input(conn("a", "x", "route"))
		mod(&in)
		if _, err := Render(in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRender_SamePeerSamePSKAllowed(t *testing.T) {
	mustRender(t, input(conn("a", "x", "route"), conn("a", "y", "route")))
	off := conn("a", "y", "route")
	off.Enabled, off.Cred.PSK = false, ""
	mustRender(t, input(conn("a", "x", "route"), off))
}

func TestRender_SameConnNameInTwoVPNs(t *testing.T) {
	r := mustRender(t, input(conn("a-b", "c", "route"), conn("a", "b-c", "route")))
	if r.IDs["a-b/c"] == r.IDs["a/b-c"] {
		t.Fatalf("ids collide: %v", r.IDs)
	}
	s := r.Files["swanctl.conf"]
	if strings.Count(s, "\n    t1 {") != 1 || strings.Count(s, "\n    t2 {") != 1 {
		t.Errorf("want one t1 and one t2 connection:\n%s", s)
	}
}

func TestRender_PSKBase64(t *testing.T) {
	c := conn("a", "x", "route")
	c.Cred.PSK = "pa\"ss\nword"
	s := mustRender(t, input(c)).Files["swanctl.conf"]
	want := "0s" + base64.StdEncoding.EncodeToString([]byte(c.Cred.PSK))
	wantAll(t, s, want, "id = 203.0.113.9")
	if strings.Contains(s, "pa\"ss") {
		t.Errorf("raw PSK in output")
	}
}

func TestRender_NoKeyInTunnelsJSON(t *testing.T) {
	c := conn("a", "x", "route")
	c.Cred.PSK = "topsecretvalue"
	r := mustRender(t, input(c))
	b64 := base64.StdEncoding.EncodeToString([]byte(c.Cred.PSK))
	for name, body := range r.Files {
		if name == "swanctl.conf" {
			continue
		}
		if strings.Contains(body, c.Cred.PSK) || strings.Contains(body, b64) {
			t.Errorf("key in %s", name)
		}
	}
	wantAll(t, r.Files["tunnels.json"], `"uplinkGateway": "10.9.0.1"`, `"key": "a/x"`, `"name": "t1"`,
		`"iface": "gwx1"`, `"ifId": 1`, `"mode": "route"`, `"peerNetworks"`, `"enabled": true`)
}

func TestRender_RefusesBadCIDR(t *testing.T) {
	c := conn("a", "x", "policy")
	c.PeerNetworks = []string{"192.168.0.0/33"}
	if _, err := Render(input(c)); err == nil {
		t.Error("bad peer CIDR accepted")
	}
	c = conn("a", "x", "policy")
	c.LocalNetworks = []string{"not-a-cidr"}
	if _, err := Render(input(c)); err == nil {
		t.Error("bad local CIDR accepted")
	}
}

func TestRender_RetriesForever(t *testing.T) {
	r := mustRender(t, input(conn("a", "x", "route"), conn("a", "y", "policy")))
	if n := strings.Count(r.Files["swanctl.conf"], "keyingtries = 0\n"); n != 2 {
		t.Errorf("keyingtries = 0 appears %d times, want once per connection:\n%s", n, r.Files["swanctl.conf"])
	}
}

func certConn(name string) Conn {
	c := conn("a", name, "route")
	c.Cred = Credentials{Cert: []byte("CERT-PEM"), Key: []byte("KEY-PEM"), CA: []byte("CA-PEM")}
	c.PeerID = "CN=peer.example.com"
	return c
}

func certInput(conns ...Conn) Input {
	in := input(conns...)
	in.ConfigDir = "/etc/gw-ipsec"
	return in
}

func fileNamed(t *testing.T, r Rendered, prefix, suffix string) string {
	t.Helper()
	for n := range r.Files {
		if strings.HasPrefix(n, prefix) && strings.HasSuffix(n, suffix) {
			return n
		}
	}
	t.Fatalf("no file %s*%s in %v", prefix, suffix, r.Files)
	return ""
}

func TestRender_CertConnection(t *testing.T) {
	r := mustRender(t, certInput(certConn("x")))
	key := fileNamed(t, r, "t1-", ".key")
	ca := fileNamed(t, r, "t1-", "-ca.crt")
	crt := ""
	for n := range r.Files {
		if strings.HasPrefix(n, "t1-") && strings.HasSuffix(n, ".crt") && n != ca {
			crt = n
		}
	}
	if len(crt) != len("t1-")+12+len(".crt") || r.Files[crt] != "CERT-PEM" || r.Files[key] != "KEY-PEM" || r.Files[ca] != "CA-PEM" {
		t.Fatalf("files = %v", r.Files)
	}
	s := r.Files["swanctl.conf"]
	wantAll(t, s,
		"local {\n            auth = pubkey\n            certs = /etc/gw-ipsec/"+crt+"\n        }",
		"remote {\n            auth = pubkey\n            id = \"CN=peer.example.com\"\n            cacerts = /etc/gw-ipsec/"+ca+"\n        }",
		// The key file name sits inside the connection block, so a new key
		// changes that connection and the pod ends its SA.
		"    t1 {\n        # key "+key+"\n")
	if strings.Contains(s, "auth = psk") || strings.Contains(s, "ike-t1") {
		t.Errorf("certificate connection has PSK parts:\n%s", s)
	}
	// charon reads private keys from its own private/ folder, where the pod
	// copies them; a private-<name> secret would only be a passphrase entry.
	if strings.Contains(s, "private-") {
		t.Errorf("certificate connection has a private-<name> secret:\n%s", s)
	}
}

func TestRender_CertKeyChangeChangesConnBlock(t *testing.T) {
	c := certConn("x")
	c.Cred.Key = []byte("KEY-PEM-2")
	r1, r2 := mustRender(t, certInput(certConn("x"))), mustRender(t, certInput(c))
	k1, k2 := fileNamed(t, r1, "t1-", ".key"), fileNamed(t, r2, "t1-", ".key")
	if k1 == k2 {
		t.Fatalf("new key bytes kept the name %s", k1)
	}
	wantAll(t, r2.Files["swanctl.conf"], "# key "+k2+"\n")
	if strings.Contains(r2.Files["swanctl.conf"], k1) {
		t.Errorf("old key name %s still in swanctl.conf", k1)
	}
}

func TestRender_CertRefusedWithoutConfigDir(t *testing.T) {
	in := certInput(certConn("x"))
	in.ConfigDir = ""
	if _, err := Render(in); err == nil || !strings.Contains(err.Error(), "config directory") {
		t.Errorf("err = %v", err)
	}
	c := certConn("x")
	c.Enabled = false
	in = input(c)
	mustRender(t, in)
	mustRender(t, input(conn("a", "p", "route")))
}

func TestRender_CertFileNameFollowsContent(t *testing.T) {
	r1 := mustRender(t, certInput(certConn("x")))
	c := certConn("x")
	c.Cred.Cert = []byte("CERT-PEM-2")
	r2 := mustRender(t, certInput(c))
	if r1.Files["swanctl.conf"] == r2.Files["swanctl.conf"] {
		t.Error("new certificate bytes gave the same swanctl.conf")
	}
	if r1.Files["swanctl.conf"] != mustRender(t, certInput(certConn("x"))).Files["swanctl.conf"] {
		t.Error("render is not repeatable")
	}
}

func TestRender_PeerIDQuoted(t *testing.T) {
	c := certConn("x")
	c.PeerID = "C=GB, O=Acme Ltd, CN=vpn peer"
	wantAll(t, mustRender(t, certInput(c)).Files["swanctl.conf"], `id = "C=GB, O=Acme Ltd, CN=vpn peer"`)
	c.PeerID = "CN=peer.example.com, O=Example"
	wantAll(t, mustRender(t, certInput(c)).Files["swanctl.conf"], `id = "CN=peer.example.com, O=Example"`)
	for _, bad := range []string{`CN=a\`, `CN=a"b`, "CN=a\nb", `CN=a\"b`, "CN=a;b", "CN=a{b"} {
		c.PeerID = bad
		_, err := Render(certInput(c))
		if err == nil || !strings.Contains(err.Error(), "may contain only letters, digits, spaces and . , = @ * _ : / + -") {
			t.Errorf("peer ID %q: want allowlist refusal, got %v", bad, err)
		}
	}
}

func TestRender_PolicyModeUsesMappedLocal(t *testing.T) {
	c := conn("a", "x", "policy")
	c.LocalNetworks = []string{"172.16.0.0/24", "10.2.0.0/24"}
	c.Translate = []Translate{{Local: "10.1.0.0/24", Mapped: "172.16.0.0/24"}}
	wantAll(t, mustRender(t, input(c)).Files["swanctl.conf"], "local_ts = 172.16.0.0/24,10.2.0.0/24")
}

func TestRender_TranslateInTunnelsJSON(t *testing.T) {
	c := conn("a", "x", "route")
	c.Translate = []Translate{{Local: "10.1.0.0/24", Mapped: "172.16.0.0/24"}}
	r := mustRender(t, input(c, conn("a", "y", "route")))
	wantAll(t, r.Files["tunnels.json"], `"translate": [`, `"local": "10.1.0.0/24"`, `"mapped": "172.16.0.0/24"`)
	if n := strings.Count(r.Files["tunnels.json"], `"translate"`); n != 1 {
		t.Errorf("translate appears %d times, want only for the connection that has it", n)
	}
}

func TestRender_DisabledCertConnWritesNoFiles(t *testing.T) {
	c := certConn("x")
	c.Enabled = false
	r := mustRender(t, certInput(c))
	if len(r.Files) != 3 {
		t.Errorf("files = %v", r.Files)
	}
	c.Cred = Credentials{}
	mustRender(t, certInput(c))
}

func TestRender_NoKeyMaterialInTunnelsJSON(t *testing.T) {
	c := certConn("x")
	c.Cred.Cert, c.Cred.Key, c.Cred.CA = []byte("-----BEGIN CERTIFICATE-----\nAAA"), []byte("-----BEGIN PRIVATE KEY-----\nBBB"), []byte("-----BEGIN CERTIFICATE-----\nCCC")
	other := conn("a", "y", "route")
	other.PeerAddress = "203.0.113.10"
	r := mustRender(t, certInput(c, other))
	for _, name := range []string{"tunnels.json", "ids.json"} {
		for _, bad := range []string{"BEGIN", "AAA", "BBB", "CCC", "s3cret"} {
			if strings.Contains(r.Files[name], bad) {
				t.Errorf("%s holds %q", name, bad)
			}
		}
	}
}

func TestRender_CertRefusals(t *testing.T) {
	cases := map[string]func(*Conn){
		"no cert":    func(c *Conn) { c.Cred.Cert = nil },
		"no key":     func(c *Conn) { c.Cred.Key = nil },
		"no CA":      func(c *Conn) { c.Cred.CA = nil },
		"no peer ID": func(c *Conn) { c.PeerID = "" },
	}
	for name, mod := range cases {
		c := certConn("x")
		mod(&c)
		if _, err := Render(certInput(c)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRender_PeerWithKeyAndCertificateRefused(t *testing.T) {
	_, err := Render(certInput(conn("a", "p", "route"), certConn("q")))
	if err == nil || !strings.Contains(err.Error(), "is used with a key and a certificate") {
		t.Errorf("err = %v", err)
	}
}
