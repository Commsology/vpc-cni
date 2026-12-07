package gwipsec

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"path"
	"regexp"
	"sort"
	"strings"
)

// Defaults used when a connection does not set its own.
var (
	defaultIKE = []string{"aes256gcm16-prfsha256-ecp256", "aes256gcm16-prfsha256-modp2048"}
	defaultESP = []string{"aes256gcm16-ecp256", "aes256gcm16-modp2048"}
)

const (
	defaultDPDInterval = 10
	defaultDPDTimeout  = 30
	maxIfID            = 999
)

// Credentials is how one connection logs in: a pre-shared key, or a
// certificate (PEM), its private key and the CA that signed the peer's.
type Credentials struct {
	PSK           string
	Cert, Key, CA []byte
}

// isCert says the connection logs in with a certificate.
// peerIDPattern is the allowlist for a peer identity. The value goes inside
// quotes in swanctl.conf, so nothing that can end or escape the quote is allowed.
var peerIDPattern = regexp.MustCompile(`^[A-Za-z0-9 .,=@*_:/+-]+$`)

func (c Conn) isCert() bool {
	return c.PeerID != "" || len(c.Cred.Cert) > 0 || len(c.Cred.Key) > 0 || len(c.Cred.CA) > 0
}

// Translate maps a local network to the range the peer sees it as.
type Translate struct {
	Local  string `json:"local"`
	Mapped string `json:"mapped"`
}

// Conn is one IPsec connection of a VPCSiteVPN.
type Conn struct {
	VPN, Name               string // VPCSiteVPN name and connection name
	Mode                    string // "route" | "policy"
	Enabled                 bool
	PeerAddress             string
	LocalNetworks           []string // as the peer sees them: already translated
	PeerNetworks            []string
	Cred                    Credentials
	PeerID                  string      // certificate login: the identity the peer's certificate must carry
	Translate               []Translate // for the pod's nft; the swanctl selectors use LocalNetworks
	IKE, ESP                []string    // validated proposal keywords; empty = defaults
	DPDInterval, DPDTimeout int32       // seconds; 0 = defaults
}

// Input is everything the pod's IPsec config is rendered from.
type Input struct {
	LocalAddress  string         // the public address on net1
	UplinkGateway string         // first host of the uplink subnet
	Conns         []Conn         //
	IDs           map[string]int // previous "<vpn>/<conn>" -> if_id, to keep ids stable
	ConfigDir     string         // where the pod mounts the rendered files, for certificate paths
	NextID        int            // previous Rendered.NextID; 0 = none yet (ids start at 1, or after the highest id in IDs)
}

// Tunnel is one connection as the pod daemon sees it. It never holds a key.
type Tunnel struct {
	Key          string      `json:"key"`  // "<vpn>/<conn>"
	Name         string      `json:"name"` // swanctl connection name, "t<ifid>"
	Iface        string      `json:"iface"`
	IfID         int         `json:"ifId"`
	Mode         string      `json:"mode"`
	PeerNetworks []string    `json:"peerNetworks"`
	Enabled      bool        `json:"enabled"`
	Translate    []Translate `json:"translate,omitempty"`
}

// Rendered is the pod's IPsec config.
type Rendered struct {
	Files   map[string]string // swanctl.conf, tunnels.json, ids.json, and t<id>-<hash> certificate files
	Tunnels []Tunnel
	IDs     map[string]int // current "<vpn>/<conn>" -> if_id
	NextID  int            // the id the next new connection gets; pass it back as Input.NextID
}

type idsJSON struct {
	IDs  map[string]int `json:"ids"`
	Next int            `json:"next"`
}

type tunnelsJSON struct {
	UplinkGateway string   `json:"uplinkGateway"`
	Tunnels       []Tunnel `json:"tunnels"`
}

// Render writes swanctl.conf and tunnels.json. The output depends only on its
// input, in VPN name order, then connection name. Disabled connections keep
// their interface id but get no swanctl connection and no secret.
func Render(in Input) (Rendered, error) {
	conns := append([]Conn(nil), in.Conns...)
	sort.SliceStable(conns, func(i, j int) bool {
		if conns[i].VPN != conns[j].VPN {
			return conns[i].VPN < conns[j].VPN
		}
		return conns[i].Name < conns[j].Name
	})

	ids, next, err := assignIDs(conns, in.IDs, in.NextID)
	if err != nil {
		return Rendered{}, err
	}

	var conf, secrets strings.Builder
	conf.WriteString("connections {\n")
	secrets.WriteString("secrets {\n")
	tunnels := []Tunnel{}
	peerPSK := map[string]string{}
	peerKind := map[string]string{}
	files := map[string]string{}
	for _, c := range conns {
		key := connKey(c)
		id := ids[key]
		if c.Mode != "route" && c.Mode != "policy" {
			return Rendered{}, fmt.Errorf("%s: mode %q is not route or policy", key, c.Mode)
		}
		if err := checkCIDRs(key, "local", c.LocalNetworks); err != nil {
			return Rendered{}, err
		}
		if err := checkCIDRs(key, "peer", c.PeerNetworks); err != nil {
			return Rendered{}, err
		}
		name := fmt.Sprintf("t%d", id)
		peers := append([]string{}, c.PeerNetworks...)
		tunnels = append(tunnels, Tunnel{
			Key: key, Name: name, Iface: fmt.Sprintf("gwx%d", id), IfID: id,
			Mode: c.Mode, PeerNetworks: peers, Enabled: c.Enabled,
			Translate: append([]Translate(nil), c.Translate...),
		})
		if !c.Enabled {
			continue
		}
		kind := "key"
		if c.isCert() {
			kind = "certificate"
			if len(c.Cred.Cert) == 0 || len(c.Cred.Key) == 0 || len(c.Cred.CA) == 0 {
				return Rendered{}, fmt.Errorf("%s: certificate, key or CA is empty", key)
			}
			if !peerIDPattern.MatchString(c.PeerID) || len(c.PeerID) > 255 {
				return Rendered{}, fmt.Errorf("%s: peerID %q may contain only letters, digits, spaces and . , = @ * _ : / + -", key, c.PeerID)
			}
			if in.ConfigDir == "" {
				return Rendered{}, fmt.Errorf("%s: a certificate connection needs the pod's config directory", key)
			}
		} else if c.Cred.PSK == "" {
			return Rendered{}, fmt.Errorf("%s: pre-shared key is empty", key)
		}
		if c.Mode == "policy" && (len(c.LocalNetworks) == 0 || len(c.PeerNetworks) == 0) {
			return Rendered{}, fmt.Errorf("%s: policy mode needs local and peer networks", key)
		}
		if prev, ok := peerKind[c.PeerAddress]; ok && prev != kind {
			return Rendered{}, fmt.Errorf("%s: peer %s is used with a key and a certificate", key, c.PeerAddress)
		}
		peerKind[c.PeerAddress] = kind
		if !c.isCert() {
			if prev, ok := peerPSK[c.PeerAddress]; ok && prev != c.Cred.PSK {
				return Rendered{}, fmt.Errorf("%s: peer %s is used with two different keys", key, c.PeerAddress)
			}
			peerPSK[c.PeerAddress] = c.Cred.PSK
		}
		if net.ParseIP(c.PeerAddress) == nil {
			return Rendered{}, fmt.Errorf("%s: peer address %q is not an IP address", key, c.PeerAddress)
		}
		if net.ParseIP(in.LocalAddress) == nil {
			return Rendered{}, fmt.Errorf("local address %q is not an IP address", in.LocalAddress)
		}
		if !c.isCert() {
			writeConn(&conf, name, id, in.LocalAddress, c, nil)
			fmt.Fprintf(&secrets, "    ike-%s {\n        id = %s\n        secret = \"0s%s\"\n    }\n",
				name, c.PeerAddress, base64.StdEncoding.EncodeToString([]byte(c.Cred.PSK)))
			continue
		}
		crt := hashedFile(files, name, ".crt", c.Cred.Cert)
		keyFile := hashedFile(files, name, ".key", c.Cred.Key)
		ca := hashedFile(files, name, "-ca.crt", c.Cred.CA)
		// No secret for the key: the pod copies t*-*.key into swanctl's
		// private/ folder, where charon finds it by the certificate's public key.
		writeConn(&conf, name, id, in.LocalAddress, c, &certPaths{cert: path.Join(in.ConfigDir, crt), ca: path.Join(in.ConfigDir, ca), key: keyFile})
	}
	conf.WriteString("}\n")
	secrets.WriteString("}\n")

	tj, err := json.MarshalIndent(tunnelsJSON{UplinkGateway: in.UplinkGateway, Tunnels: tunnels}, "", "  ")
	if err != nil {
		return Rendered{}, err
	}
	ij, err := json.MarshalIndent(idsJSON{IDs: ids, Next: next}, "", "  ")
	if err != nil {
		return Rendered{}, err
	}
	files["swanctl.conf"] = conf.String() + secrets.String()
	files["tunnels.json"] = string(tj) + "\n"
	files["ids.json"] = string(ij) + "\n"
	return Rendered{
		Files:   files,
		Tunnels: tunnels,
		IDs:     ids,
		NextID:  next,
	}, nil
}

// hashedFile adds a certificate file named t<id>-<hash><suffix> to files, where
// the hash is the first 12 hex digits of the content's SHA-256, so a changed
// file gets a new name and the pod's config changes with it. It returns the name.
func hashedFile(files map[string]string, conn, suffix string, content []byte) string {
	sum := sha256.Sum256(content)
	h := hex.EncodeToString(sum[:])[:12]
	name := conn + "-" + h + suffix
	files[name] = string(content)
	return name
}

func connKey(c Conn) string { return c.VPN + "/" + c.Name }

// assignIDs keeps the id of every connection still present and gives each new
// one the next counter value. An id is never reused for another connection
// while the counter has room, because the running pod may still hold the old
// interface and IKE SA. Only when the counter passes maxIfID does a new
// connection take the lowest id not in use now.
func assignIDs(conns []Conn, prev map[string]int, next int) (map[string]int, int, error) {
	ids := map[string]int{}
	used := map[int]bool{}
	for _, id := range prev {
		if id >= next {
			next = id + 1
		}
	}
	if next < 1 {
		next = 1
	}
	for _, c := range conns {
		key := connKey(c)
		if _, dup := ids[key]; dup {
			return nil, 0, fmt.Errorf("%s: duplicate connection", key)
		}
		ids[key] = 0
		if id := prev[key]; id >= 1 && id <= maxIfID && !used[id] {
			ids[key] = id
			used[id] = true
		}
	}
	free := 1
	for _, c := range conns {
		key := connKey(c)
		if ids[key] != 0 {
			continue
		}
		id := next
		if next <= maxIfID {
			next++
		} else {
			for used[free] {
				free++
			}
			id = free
		}
		if id > maxIfID {
			return nil, 0, fmt.Errorf("more than %d connections", maxIfID)
		}
		ids[key] = id
		used[id] = true
	}
	return ids, next, nil
}

func checkCIDRs(key, what string, cidrs []string) error {
	for _, c := range cidrs {
		if _, _, err := net.ParseCIDR(c); err != nil {
			return fmt.Errorf("%s: %s network %q is not a CIDR", key, what, c)
		}
	}
	return nil
}

func orDefault(v, def []string) string {
	if len(v) == 0 {
		v = def
	}
	return strings.Join(v, ",")
}

// certPaths are where the pod finds a certificate connection's files; key is
// only the key file's name, written as a comment so a new key changes the block.
type certPaths struct{ cert, ca, key string }

// writeConn writes one swanctl connection; certs is nil for a pre-shared key.
func writeConn(b *strings.Builder, name string, id int, local string, c Conn, certs *certPaths) {
	dpd, timeout := c.DPDInterval, c.DPDTimeout
	if dpd == 0 {
		dpd = defaultDPDInterval
	}
	if timeout == 0 {
		timeout = defaultDPDTimeout
	}
	localTS, remoteTS := strings.Join(c.LocalNetworks, ","), strings.Join(c.PeerNetworks, ",")
	if c.Mode == "route" {
		localTS, remoteTS = "0.0.0.0/0", "0.0.0.0/0"
	}
	fmt.Fprintf(b, "    %s {\n", name)
	if certs != nil {
		fmt.Fprintf(b, "        # key %s\n", certs.key)
	}
	fmt.Fprintf(b, "        version = 2\n")
	fmt.Fprintf(b, "        encap = yes\n")
	fmt.Fprintf(b, "        keyingtries = 0\n") // retry forever: a new active member brings its tunnels up even if the peer was briefly unreachable
	fmt.Fprintf(b, "        proposals = %s\n", orDefault(c.IKE, defaultIKE))
	fmt.Fprintf(b, "        local_addrs = %s\n", local)
	fmt.Fprintf(b, "        remote_addrs = %s\n", c.PeerAddress)
	fmt.Fprintf(b, "        dpd_delay = %d\n", dpd)
	fmt.Fprintf(b, "        dpd_timeout = %d\n", timeout)
	if c.Mode == "route" {
		fmt.Fprintf(b, "        if_id_in = %d\n        if_id_out = %d\n", id, id)
	}
	if certs != nil {
		fmt.Fprintf(b, "        local {\n            auth = pubkey\n            certs = %s\n        }\n", certs.cert)
		fmt.Fprintf(b, "        remote {\n            auth = pubkey\n            id = \"%s\"\n            cacerts = %s\n        }\n", c.PeerID, certs.ca)
	} else {
		fmt.Fprintf(b, "        local {\n            auth = psk\n            id = %s\n        }\n", local)
		fmt.Fprintf(b, "        remote {\n            auth = psk\n            id = %s\n        }\n", c.PeerAddress)
	}
	fmt.Fprintf(b, "        children {\n            %s {\n", name)
	fmt.Fprintf(b, "                esp_proposals = %s\n", orDefault(c.ESP, defaultESP))
	fmt.Fprintf(b, "                local_ts = %s\n", localTS)
	fmt.Fprintf(b, "                remote_ts = %s\n", remoteTS)
	// A dropped child is not restarted by charon, which would propose the
	// selectors the peer last narrowed it to; gw-ipsecd starts it again from
	// the config, so a peer's changed networks are taken.
	fmt.Fprintf(b, "                dpd_action = clear\n                start_action = start\n                close_action = none\n")
	fmt.Fprintf(b, "            }\n        }\n    }\n")
}
