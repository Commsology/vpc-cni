package loadbalancer

import (
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// VPC quotas for one load balancer.
const (
	maxListeners        = 10
	maxPools            = 10
	maxRulesPerListener = 10
)

// Plain patterns for values the gateway engine writes into haproxy.cfg. They
// admit no space, quote or '#', so a value cannot end a token or start a
// comment and inject config into a pod with network rights.
var (
	hostPattern          = regexp.MustCompile(`^(\*\.)?[A-Za-z0-9][A-Za-z0-9.-]{0,252}$`) // a wildcard only as "*."
	pathPattern          = regexp.MustCompile(`^/[A-Za-z0-9._~/%-]*$`)
	headerPattern        = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	headerValuePattern   = regexp.MustCompile(`^[A-Za-z0-9._~:/@+=,-]{1,256}$`)
	// No '%': HAProxy reads a redirect location as a log format, where % starts a variable.
	redirectURLPattern   = regexp.MustCompile(`^https?://[A-Za-z0-9.-]+(:[0-9]{1,5})?(/[A-Za-z0-9._~/?&=-]*)?$`)
	namePattern          = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	secretNamePattern    = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)
	expectedCodesPattern = regexp.MustCompile(`^[1-5][0-9]{2}(-[1-5][0-9]{2})?(,[1-5][0-9]{2}(-[1-5][0-9]{2})?)*$`)
)

// Validate makes the static checks that need no API call. The error starts
// with the field it is about.
func Validate(spec v1alpha1.VPCLoadBalancerSpec) error {
	gateway := IsGateway(spec)
	if len(spec.Listeners) > maxListeners {
		return fmt.Errorf("listeners: at most %d listeners, got %d", maxListeners, len(spec.Listeners))
	}
	if len(spec.Pools) > maxPools {
		return fmt.Errorf("pools: at most %d pools, got %d", maxPools, len(spec.Pools))
	}
	if spec.SourceNAT != "" && !gateway {
		return fmt.Errorf("sourceNAT: only the gateway engine sets the source address")
	}
	if spec.Placement.Gateway != "" && !gateway {
		return fmt.Errorf("placement.gateway: only the gateway engine runs in a gateway")
	}
	if spec.Placement.VIP != "" && !gateway {
		return fmt.Errorf("placement.vip: a VPC load balancer takes its addresses from its subnet")
	}
	if gateway {
		if err := validateGatewayPlacement(spec); err != nil {
			return err
		}
	}
	pools := map[string]bool{}
	protocols := map[string]string{}
	for i, p := range spec.Pools {
		protocols[p.Name] = p.Protocol
		if err := validatePool(i, p, gateway, pools); err != nil {
			return err
		}
		pools[p.Name] = true
	}
	names, ports := map[string]bool{}, map[int32]bool{}
	for i, l := range spec.Listeners {
		f := fmt.Sprintf("listeners[%d]", i)
		if names[l.Name] {
			return fmt.Errorf("%s.name: listener %q is named twice", f, l.Name)
		}
		names[l.Name] = true
		if gateway && !namePattern.MatchString(l.Name) {
			return fmt.Errorf("%s.name: %q must be lower-case letters, digits and '-' (it names the listener in the router)", f, l.Name)
		}
		if ports[l.Port] {
			return fmt.Errorf("%s.port: port %d is used by another listener", f, l.Port)
		}
		ports[l.Port] = true
		if !pools[l.Pool] {
			return fmt.Errorf("%s.pool: no pool is named %q", f, l.Pool)
		}
		if gateway && kind(l.Protocol) != kind(protocols[l.Pool]) {
			return fmt.Errorf("%s.pool: a %s listener needs a pool of the same kind; pool %q is %s", f, l.Protocol, l.Pool, protocols[l.Pool])
		}
		if err := validateTLS(f, l, gateway); err != nil {
			return err
		}
		if err := validateRules(f, l, protocols, gateway); err != nil {
			return err
		}
	}
	return nil
}

// validateGatewayPlacement checks where a gateway load balancer listens:
// on a gateway network for segment and vpc, on the gateway's floating IP for
// public.
func validateGatewayPlacement(spec v1alpha1.VPCLoadBalancerSpec) error {
	pl := spec.Placement
	if pl.Gateway == "" {
		return fmt.Errorf("placement.gateway: the gateway engine needs a gateway in this namespace")
	}
	if pl.SubnetID != "" {
		return fmt.Errorf("placement.subnetID: the gateway engine listens on a gateway network; use placement.network")
	}
	if spec.Exposure == "public" {
		if pl.Network != "" || pl.VIP != "" {
			return fmt.Errorf("placement: a public gateway load balancer listens on the gateway's floating IP; leave network and vip empty")
		}
		return nil
	}
	if pl.Network == "" {
		return fmt.Errorf("placement.network: name the gateway network the load balancer listens on")
	}
	if pl.VIP != "" {
		if ip := net.ParseIP(pl.VIP); ip == nil || ip.To4() == nil {
			return fmt.Errorf("placement.vip: %q is not an IPv4 address", pl.VIP)
		}
	}
	return nil
}

// validateGatewayPool checks what the gateway engine cannot do for UDP and
// that the health check suits the pool.
func validateGatewayPool(f string, p v1alpha1.LBPool) error {
	udp := p.Protocol == "udp"
	if udp {
		switch {
		case p.Algorithm == "least_connections":
			return fmt.Errorf("%s.algorithm: a UDP pool cannot count connections; use round_robin or weighted_round_robin", f)
		case p.Persistence == "cookie":
			return fmt.Errorf("%s.persistence: a UDP pool has no cookies; use source_ip", f)
		case p.ProxyProtocol != "" && p.ProxyProtocol != "none":
			return fmt.Errorf("%s.proxyProtocol: a UDP pool cannot send the proxy protocol", f)
		case p.Monitor.Type != "udp" && p.Monitor.Type != "tcp":
			return fmt.Errorf("%s.monitor.type: a UDP pool is checked by udp (ICMP) or tcp", f)
		}
	} else if p.Monitor.Type == "udp" {
		return fmt.Errorf("%s.monitor.type: only a UDP pool is checked by udp", f)
	}
	if p.Monitor.Path != "" && !pathPattern.MatchString(p.Monitor.Path) {
		return fmt.Errorf("%s.monitor.path: %q has a character the gateway cannot take (spaces, quotes and # are not allowed)", f, p.Monitor.Path)
	}
	if p.Monitor.ExpectedCodes != "" && !codesInOrder(p.Monitor.ExpectedCodes) {
		return fmt.Errorf("%s.monitor.expectedCodes: %q is not a list of codes or ranges such as 200-299,301", f, p.Monitor.ExpectedCodes)
	}
	return nil
}

func validatePool(i int, p v1alpha1.LBPool, gateway bool, seen map[string]bool) error {
	f := fmt.Sprintf("pools[%d]", i)
	if seen[p.Name] {
		return fmt.Errorf("%s.name: pool %q is named twice", f, p.Name)
	}
	if gateway {
		if !namePattern.MatchString(p.Name) {
			return fmt.Errorf("%s.name: %q must be lower-case letters, digits and '-' (it names the pool in the router)", f, p.Name)
		}
		if err := validateGatewayPool(f, p); err != nil {
			return err
		}
	}
	if !gateway {
		if p.BackupPool != "" {
			return fmt.Errorf("%s.backupPool: only the gateway engine has a backup pool", f)
		}
		if p.Monitor.Type == "udp" {
			return fmt.Errorf("%s.monitor.type: only the gateway engine checks UDP", f)
		}
		if p.Monitor.ExpectedCodes != "" {
			return fmt.Errorf("%s.monitor.expectedCodes: a VPC health check cannot set expected codes", f)
		}
	}
	if _, err := metav1.LabelSelectorAsSelector(&p.Members.Selector); err != nil {
		return fmt.Errorf("%s.members.selector: %v", f, err)
	}
	for j, s := range p.Members.Static {
		if a, err := netip.ParseAddr(s.Address); err != nil || !a.Is4() {
			return fmt.Errorf("%s.members.static[%d].address: %q is not an IPv4 address", f, j, s.Address)
		}
	}
	return nil
}

func validateTLS(f string, l v1alpha1.LBListener, gateway bool) error {
	if gateway {
		if l.TLS != nil && l.TLS.SecretsManagerCRN != "" {
			return fmt.Errorf("%s.tls.secretsManagerCRN: the gateway engine reads its certificate from a Secret; use tls.secretRef", f)
		}
		if l.Protocol == "https" && (l.TLS == nil || l.TLS.SecretRef == "") {
			return fmt.Errorf("%s.tls.secretRef: https in a gateway needs a TLS Secret in this namespace", f)
		}
		if l.TLS != nil && l.TLS.SecretRef != "" && !secretNamePattern.MatchString(l.TLS.SecretRef) {
			return fmt.Errorf("%s.tls.secretRef: %q is not a Secret name", f, l.TLS.SecretRef)
		}
		return nil
	}
	if l.TLS != nil && l.TLS.SecretRef != "" && !gateway {
		return fmt.Errorf("%s.tls.secretRef: only the gateway engine reads a certificate from a Secret; use tls.secretsManagerCRN", f)
	}
	if l.Protocol == "https" && !gateway && (l.TLS == nil || l.TLS.SecretsManagerCRN == "") {
		return fmt.Errorf("%s.tls: https needs tls.secretsManagerCRN", f)
	}
	return nil
}

func validateRules(f string, l v1alpha1.LBListener, protocols map[string]string, gateway bool) error {
	if len(l.Rules) == 0 {
		return nil
	}
	if l.Protocol != "http" && l.Protocol != "https" {
		return fmt.Errorf("%s.rules: rules need an http or https listener", f)
	}
	if len(l.Rules) > maxRulesPerListener {
		return fmt.Errorf("%s.rules: at most %d rules, got %d", f, maxRulesPerListener, len(l.Rules))
	}
	for j, r := range l.Rules {
		rf := fmt.Sprintf("%s.rules[%d]", f, j)
		if r.Match.Host == "" && r.Match.Path == "" && r.Match.Header == "" {
			return fmt.Errorf("%s.match: set host, path or header", rf)
		}
		if gateway {
			if err := plainRule(rf, r); err != nil {
				return err
			}
		}
		switch r.Action {
		case "forward":
			proto, ok := protocols[r.Pool]
			if !ok {
				return fmt.Errorf("%s.pool: no pool is named %q", rf, r.Pool)
			}
			if gateway && kind(proto) != "http" {
				return fmt.Errorf("%s.pool: a rule forwards HTTP, but pool %q is %s", rf, r.Pool, proto)
			}
		case "redirect":
			if r.RedirectURL == "" {
				return fmt.Errorf("%s.redirectURL: a redirect needs a URL", rf)
			}
		}
	}
	return nil
}

// plainRule checks a rule's values against the plain patterns, because the
// gateway engine writes them into haproxy.cfg.
func plainRule(rf string, r v1alpha1.LBRule) error {
	checks := []struct {
		field, value string
		re           *regexp.Regexp
	}{
		{"match.host", r.Match.Host, hostPattern},
		{"match.path", r.Match.Path, pathPattern},
		{"match.header", r.Match.Header, headerPattern},
		{"match.headerValue", r.Match.HeaderValue, headerValuePattern},
		{"redirectURL", r.RedirectURL, redirectURLPattern},
	}
	for _, c := range checks {
		if c.value != "" && !c.re.MatchString(c.value) {
			return fmt.Errorf("%s.%s: %q has a character the gateway cannot take (spaces, quotes and # are not allowed)", rf, c.field, c.value)
		}
	}
	return nil
}

// kind is how the gateway engine carries a protocol: udp in nft, tcp and http
// in HAProxy, where a listener and its pool must use the same mode.
func kind(protocol string) string {
	if protocol == "https" {
		return "http"
	}
	return protocol
}

// codesInOrder says whether expected codes are codes or low-high ranges, each
// range in order.
func codesInOrder(codes string) bool {
	if !expectedCodesPattern.MatchString(codes) {
		return false
	}
	for _, part := range strings.Split(codes, ",") {
		if lo, hi, ok := strings.Cut(part, "-"); ok {
			l, _ := strconv.Atoi(lo)
			h, _ := strconv.Atoi(hi)
			if l > h {
				return false
			}
		}
	}
	return true
}
