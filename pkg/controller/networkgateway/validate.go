package networkgateway

import (
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// Item limits on DHCP lists, the same as the CRD markers. Each list renders as
// one dnsmasq line, and the router refuses lines over 900 characters, so the
// largest valid list must fit (TestSupervisorAllowList_AcceptsTheLargestValidSpec).
const (
	maxDHCPRoutes        = 16 // 16 x 35 characters
	maxDHCPNTPServers    = 3  // 3 x 254
	maxDHCPNameservers   = 8  // 8 x 16
	maxDHCPSearchDomains = 3  // 3 x 254
	maxDHCPCustomLength  = 128
)

var (
	// bootFileRe admits a plain file name or path for DHCP option 67.
	bootFileRe = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

	// leaseTimeRe matches the dnsmasq lease durations: seconds, or a number
	// with an m/h/d/w suffix, or "infinite".
	leaseTimeRe = regexp.MustCompile(`^([0-9]{1,9}[mhdw]?|infinite)$`)

	// customDHCPOptionRe admits only a plain DHCP option, by name
	// ("option:ntp-server") or number, with comma-separated simple values.
	// An optional "dhcp-option=" prefix is accepted and dropped when the
	// value is rendered. Anything else — dhcp-script, conf-file, conf-dir —
	// would let dnsmasq run programs or read files.
	customDHCPOptionRe = regexp.MustCompile(`^(?:dhcp-option=)?(?:option6?:[a-z][a-z0-9-]*|[0-9]{1,3})(?:,[A-Za-z0-9._:/-]+)*$`)
)

// validateGateway checks every spec value that is rendered into the router
// script, so a bad value is refused before any VPC resource or pod exists. The
// error reads "<field path>: <reason>".
func validateGateway(gw *v1alpha1.VPCNetworkGateway) error {
	spec := &gw.Spec

	if spec.Uplink != nil {
		for i, r := range spec.Uplink.VPCRoutes {
			if err := checkPrefix(fmt.Sprintf("spec.uplink.vpcRoutes[%d].destination", i), r.Destination); err != nil {
				return err
			}
		}
	}

	for i, n := range spec.Networks {
		base := fmt.Sprintf("spec.networks[%d]", i)
		if err := checkPrefixOrAddr(base+".address", n.Address); err != nil {
			return err
		}
		if n.DHCP != nil {
			if err := validateNetworkDHCP(base+".dhcp", n.DHCP); err != nil {
				return err
			}
		}
		if n.DNS != nil {
			if err := validateDNSServers(base+".dns", n.DNS.Upstream, n.DNS.Zones); err != nil {
				return err
			}
		}
	}

	if spec.DNS != nil {
		if err := validateGatewayDNS(spec); err != nil {
			return err
		}
	}

	if spec.HighAvailability != nil {
		if err := validateHA(spec.HighAvailability); err != nil {
			return err
		}
	}

	if spec.NAT != nil {
		if err := validateNAT(spec.NAT); err != nil {
			return err
		}
	}
	if spec.Firewall != nil {
		if err := validateFirewall(spec.Firewall); err != nil {
			return err
		}
	}
	if spec.DHCP != nil {
		if err := validateRouterDHCP(spec.DHCP); err != nil {
			return err
		}
	}
	if m := spec.Metrics; m != nil {
		if err := checkPortRange("spec.metrics.port", int64(m.Port), 0); err != nil {
			return err
		}
	}
	return nil
}

func validateNAT(nat *v1alpha1.GatewayNAT) error {
	for i, r := range nat.NoNAT {
		base := fmt.Sprintf("spec.nat.noNAT[%d]", i)
		if err := checkPrefixOrAddr(base+".source", r.Source); err != nil {
			return err
		}
		if err := checkPrefixOrAddr(base+".destination", r.Destination); err != nil {
			return err
		}
	}
	for i, r := range nat.SNAT {
		base := fmt.Sprintf("spec.nat.snat[%d]", i)
		if err := checkPrefixOrAddr(base+".source", r.Source); err != nil {
			return err
		}
		if r.TranslatedAddress != "" {
			if err := checkAddr(base+".translatedAddress", r.TranslatedAddress); err != nil {
				return err
			}
		}
	}
	for i, r := range nat.DNAT {
		base := fmt.Sprintf("spec.nat.dnat[%d]", i)
		if r.ExternalAddress != "" {
			if err := checkAddr(base+".externalAddress", r.ExternalAddress); err != nil {
				return err
			}
		}
		if err := checkPortRange(base+".externalPort", int64(r.ExternalPort), 1); err != nil {
			return err
		}
		if err := checkAddr(base+".internalAddress", r.InternalAddress); err != nil {
			return err
		}
		if err := checkPortRange(base+".internalPort", int64(r.InternalPort), 1); err != nil {
			return err
		}
		if err := checkOneOf(base+".protocol", r.Protocol, "tcp", "udp"); err != nil {
			return err
		}
	}
	return nil
}

func validateFirewall(fw *v1alpha1.GatewayFirewall) error {
	for i, r := range fw.Rules {
		base := fmt.Sprintf("spec.firewall.rules[%d]", i)
		if err := checkOneOf(base+".action", r.Action, "allow", "deny"); err != nil {
			return err
		}
		if err := checkOneOf(base+".direction", r.Direction, "ingress", "egress"); err != nil {
			return err
		}
		if err := checkOneOf(base+".protocol", r.Protocol, "tcp", "udp", "icmp", "any"); err != nil {
			return err
		}
		if r.Source != "" {
			if err := checkPrefixOrAddr(base+".source", r.Source); err != nil {
				return err
			}
		}
		if r.Destination != "" {
			if err := checkPrefixOrAddr(base+".destination", r.Destination); err != nil {
				return err
			}
		}
		if r.Port != nil {
			if err := checkPortRange(base+".port", int64(*r.Port), 1); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateRouterDHCP(d *v1alpha1.RouterDHCP) error {
	if d.LeaseTime != "" {
		if err := checkLeaseTime("spec.dhcp.leaseTime", d.LeaseTime); err != nil {
			return err
		}
	}
	if d.DNS != nil {
		if err := validateDHCPDNS("spec.dhcp.dns", d.DNS); err != nil {
			return err
		}
	}
	if d.Options != nil {
		return validateDHCPOptions("spec.dhcp.options", d.Options)
	}
	return nil
}

func validateNetworkDHCP(base string, d *v1alpha1.NetworkDHCP) error {
	if err := validateDHCPMode(base, d); err != nil {
		return err
	}
	if d.LeaseTime != "" {
		if err := checkLeaseTime(base+".leaseTime", d.LeaseTime); err != nil {
			return err
		}
	}
	if d.Range != nil {
		if err := checkAddr(base+".range.start", d.Range.Start); err != nil {
			return err
		}
		if err := checkAddr(base+".range.end", d.Range.End); err != nil {
			return err
		}
	}
	for i, r := range d.Reservations {
		rb := fmt.Sprintf("%s.reservations[%d]", base, i)
		if err := checkReservation(rb, r); err != nil {
			return err
		}
	}
	if d.DNS != nil {
		if err := validateDHCPDNS(base+".dns", d.DNS); err != nil {
			return err
		}
	}
	if d.Options != nil {
		return validateDHCPOptions(base+".options", d.Options)
	}
	return nil
}

// validateDHCPMode checks Server/Relay. A relay segment forwards to other
// servers, so it names them and holds no bindings of its own.
func validateDHCPMode(base string, d *v1alpha1.NetworkDHCP) error {
	if err := checkOneOf(base+".mode", d.Mode, "", "Server", "Relay"); err != nil {
		return err
	}
	if d.Mode != "Relay" {
		return nil
	}
	if d.Relay == nil || len(d.Relay.Servers) == 0 {
		return fmt.Errorf("%s.relay.servers: a Relay segment needs at least one DHCP server", base)
	}
	if len(d.Relay.Servers) > 3 {
		return fmt.Errorf("%s.relay.servers: %d servers; at most 3", base, len(d.Relay.Servers))
	}
	for i, s := range d.Relay.Servers {
		if err := checkAddr(fmt.Sprintf("%s.relay.servers[%d]", base, i), s); err != nil {
			return err
		}
	}
	if len(d.Reservations) > 0 {
		return fmt.Errorf("%s: a Relay segment cannot hold reservations", base)
	}
	return nil
}

// validateGatewayDNS checks spec.dns. With no uplink the gateway cannot reach
// the VPC resolvers, so it needs upstream servers or zone servers of its own.
func validateGatewayDNS(spec *v1alpha1.VPCNetworkGatewaySpec) error {
	d := spec.DNS
	if d.Domain != "" {
		if err := checkHostname("spec.dns.domain", d.Domain); err != nil {
			return err
		}
	}
	if err := validateDNSServers("spec.dns", d.Upstream, d.Zones); err != nil {
		return err
	}
	if d.Enabled && spec.Uplink == nil && len(d.Upstream) == 0 && len(d.Zones) == 0 {
		return fmt.Errorf("spec.dns.upstream: a gateway with no uplink cannot reach the VPC resolvers; name upstream servers or zone servers")
	}
	return nil
}

// validateDNSServers checks an upstream list (at most 3 IPv4 servers) and a
// zone list (DNS names, 1 to 3 IPv4 servers each).
func validateDNSServers(base string, upstream []string, zones []v1alpha1.DNSZone) error {
	if len(upstream) > 3 {
		return fmt.Errorf("%s.upstream: %d servers; at most 3", base, len(upstream))
	}
	for i, u := range upstream {
		if err := checkAddr(fmt.Sprintf("%s.upstream[%d]", base, i), u); err != nil {
			return err
		}
	}
	for i, z := range zones {
		zb := fmt.Sprintf("%s.zones[%d]", base, i)
		if err := checkHostname(zb+".name", z.Name); err != nil {
			return err
		}
		if len(z.Servers) < 1 || len(z.Servers) > 3 {
			return fmt.Errorf("%s.servers: %d servers; need 1 to 3", zb, len(z.Servers))
		}
		for j, s := range z.Servers {
			if err := checkAddr(fmt.Sprintf("%s.servers[%d]", zb, j), s); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkReservation validates one MAC→IP reservation. Auto-discovered
// reservations (from VM annotations) go through the same check.
func checkReservation(base string, r v1alpha1.DHCPStaticReservation) error {
	if err := checkMAC(base+".mac", r.MAC); err != nil {
		return err
	}
	if err := checkAddr(base+".ip", r.IP); err != nil {
		return err
	}
	if r.Hostname != "" {
		if err := checkHostname(base+".hostname", r.Hostname); err != nil {
			return err
		}
	}
	if r.Gateway != "" {
		if err := checkAddr(base+".gateway", r.Gateway); err != nil {
			return err
		}
	}
	if len(r.DNS) > 3 {
		return fmt.Errorf("%s.dns: %d servers; at most 3", base, len(r.DNS))
	}
	for i, d := range r.DNS {
		if err := checkAddr(fmt.Sprintf("%s.dns[%d]", base, i), d); err != nil {
			return err
		}
	}
	if r.LeaseTime != "" {
		if err := checkLeaseTime(base+".leaseTime", r.LeaseTime); err != nil {
			return err
		}
	}
	return checkDHCPOptionList(base+".options", r.Options)
}

// checkDHCPOptionList admits only plain DHCP options, by name or number.
func checkDHCPOptionList(path string, opts []string) error {
	for i, o := range opts {
		if !customDHCPOptionRe.MatchString(o) {
			return fmt.Errorf("%s[%d]: %q is not a plain DHCP option such as \"option:ntp-server,10.0.0.1\"", path, i, o)
		}
	}
	return nil
}

func validateDHCPDNS(base string, dns *v1alpha1.DHCPDNSConfig) error {
	if len(dns.Nameservers) > maxDHCPNameservers {
		return fmt.Errorf("%s.nameservers: %d servers; at most %d", base, len(dns.Nameservers), maxDHCPNameservers)
	}
	if len(dns.SearchDomains) > maxDHCPSearchDomains {
		return fmt.Errorf("%s.searchDomains: %d domains; at most %d", base, len(dns.SearchDomains), maxDHCPSearchDomains)
	}
	for i, ns := range dns.Nameservers {
		if err := checkAddr(fmt.Sprintf("%s.nameservers[%d]", base, i), ns); err != nil {
			return err
		}
	}
	for i, d := range dns.SearchDomains {
		if err := checkHostname(fmt.Sprintf("%s.searchDomains[%d]", base, i), d); err != nil {
			return err
		}
	}
	if dns.LocalDomain != "" {
		return checkHostname(base+".localDomain", dns.LocalDomain)
	}
	return nil
}

func validateDHCPOptions(base string, o *v1alpha1.DHCPOptions) error {
	if o.Router != "" {
		if err := checkAddr(base+".router", o.Router); err != nil {
			return err
		}
	}
	if o.MTU != nil && (*o.MTU < 68 || *o.MTU > 65535) {
		return fmt.Errorf("%s.mtu: must be between 68 and 65535", base)
	}
	if len(o.NTPServers) > maxDHCPNTPServers {
		return fmt.Errorf("%s.ntpServers: %d servers; at most %d", base, len(o.NTPServers), maxDHCPNTPServers)
	}
	if len(o.Routes) > maxDHCPRoutes {
		return fmt.Errorf("%s.routes: %d routes; at most %d", base, len(o.Routes), maxDHCPRoutes)
	}
	for i, s := range o.NTPServers {
		path := fmt.Sprintf("%s.ntpServers[%d]", base, i)
		if _, err := netip.ParseAddr(s); err == nil {
			if err := checkAddr(path, s); err != nil {
				return err
			}
			continue
		}
		if err := checkHostname(path, s); err != nil {
			return err
		}
	}
	for i, c := range o.Custom {
		if len(c) > maxDHCPCustomLength {
			return fmt.Errorf("%s.custom[%d]: %d characters; at most %d", base, i, len(c), maxDHCPCustomLength)
		}
		if !customDHCPOptionRe.MatchString(c) {
			return fmt.Errorf("%s.custom[%d]: must be a plain DHCP option such as \"option:ntp-server,10.0.0.2\" or \"121,10.1.0.0/16,10.0.0.1\"", base, i)
		}
	}
	for i, r := range o.Routes {
		if err := checkPrefix(fmt.Sprintf("%s.routes[%d].destination", base, i), r.Destination); err != nil {
			return err
		}
		if err := checkAddr(fmt.Sprintf("%s.routes[%d].via", base, i), r.Via); err != nil {
			return err
		}
	}
	if o.DomainName != "" {
		if err := checkHostname(base+".domainName", o.DomainName); err != nil {
			return err
		}
	}
	if o.TFTPServer != "" {
		if _, err := netip.ParseAddr(o.TFTPServer); err == nil {
			if err := checkAddr(base+".tftpServer", o.TFTPServer); err != nil {
				return err
			}
		} else if err := checkHostname(base+".tftpServer", o.TFTPServer); err != nil {
			return err
		}
	}
	if o.BootFile != "" && !bootFileRe.MatchString(o.BootFile) {
		return fmt.Errorf("%s.bootFile: %q must be a plain file name or path", base, o.BootFile)
	}
	return nil
}

// checkAddr requires a bare IPv4 address.
func checkAddr(path, v string) error {
	a, err := netip.ParseAddr(v)
	if err != nil || !a.Is4() {
		return fmt.Errorf("%s: %q is not an IPv4 address", path, v)
	}
	return nil
}

// checkPrefix requires an IPv4 CIDR.
func checkPrefix(path, v string) error {
	p, err := netip.ParsePrefix(v)
	if err != nil || !p.Addr().Is4() {
		return fmt.Errorf("%s: %q is not an IPv4 CIDR", path, v)
	}
	return nil
}

// checkPrefixOrAddr requires an IPv4 CIDR or a bare IPv4 address.
func checkPrefixOrAddr(path, v string) error {
	if strings.Contains(v, "/") {
		return checkPrefix(path, v)
	}
	return checkAddr(path, v)
}

func checkMAC(path, v string) error {
	hw, err := net.ParseMAC(v)
	if err != nil || len(hw) != 6 {
		return fmt.Errorf("%s: %q is not a 6-byte MAC address", path, v)
	}
	return nil
}

func checkHostname(path, v string) error {
	if errs := validation.IsDNS1123Subdomain(v); len(errs) > 0 {
		return fmt.Errorf("%s: %q is not a valid DNS name: %s", path, v, errs[0])
	}
	return nil
}

func checkLeaseTime(path, v string) error {
	if !leaseTimeRe.MatchString(v) {
		return fmt.Errorf("%s: %q is not a lease time such as \"12h\", \"30m\" or \"infinite\"", path, v)
	}
	return nil
}

func checkPortRange(path string, v, min int64) error {
	if v < min || v > 65535 {
		return fmt.Errorf("%s: %d is outside %d-65535", path, v, min)
	}
	return nil
}

func checkOneOf(path, v string, allowed ...string) error {
	for _, a := range allowed {
		if v == a {
			return nil
		}
	}
	return fmt.Errorf("%s: %q must be one of %s", path, v, strings.Join(allowed, ", "))
}

// minHeartbeat and minFailureThreshold keep the detector from flapping: below
// them a single slow probe would mark a healthy member Down.
const (
	minHeartbeat        = 500 * time.Millisecond
	minFailureThreshold = 2
)

// validateHA checks spec.highAvailability. The CRD markers already restrict
// the enums; this repeats them so a gateway written through a client that
// skips schema validation is refused the same way.
func validateHA(ha *v1alpha1.GatewayHA) error {
	if ha.Mode != "ActiveStandby" {
		return fmt.Errorf("spec.highAvailability.mode: %q is not supported, use ActiveStandby", ha.Mode)
	}
	if ha.PreferredMember != 0 && ha.PreferredMember != 1 {
		return fmt.Errorf("spec.highAvailability.preferredMember: must be 0 or 1, got %d", ha.PreferredMember)
	}
	if ha.Failback != "" && ha.Failback != "Manual" && ha.Failback != "Auto" {
		return fmt.Errorf("spec.highAvailability.failback: must be Manual or Auto, got %q", ha.Failback)
	}
	if t := ha.Timing; t != nil {
		if d := t.HeartbeatInterval.Duration; d != 0 && d < minHeartbeat {
			return fmt.Errorf("spec.highAvailability.timing.heartbeatInterval: must be at least %s, got %s", minHeartbeat, d)
		}
		if t.FailureThreshold != 0 && t.FailureThreshold < minFailureThreshold {
			return fmt.Errorf("spec.highAvailability.timing.failureThreshold: must be at least %d, got %d", minFailureThreshold, t.FailureThreshold)
		}
	}
	return nil
}
