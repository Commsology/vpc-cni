package networkgateway

import (
	"fmt"
	"net"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// gwRunDir is where the supervisor places the files it copies out of the
// ConfigMap, one directory per segment: /run/gw/net<N>/hosts.d, opts.d and dns.d.
const gwRunDir = "/run/gw"

// binding is one static DHCP binding: a MAC fixed to an IP, optionally with a
// hostname that DNS also answers for.
type binding struct {
	MAC      string `json:"mac"`
	IP       string `json:"ip"`
	Hostname string `json:"hostname,omitempty"`
	// Per-client settings, sent only to this client.
	LeaseTime string   `json:"leaseTime,omitempty"`
	Gateway   string   `json:"gateway,omitempty"`
	DNS       []string `json:"dns,omitempty"`
	Options   []string `json:"options,omitempty"`
}

// tag names the dnsmasq tag that ties a binding's hosts-file entry to its
// options-file lines: "b" plus the MAC without colons.
func (b binding) tag() string {
	return "b" + strings.ToLower(strings.ReplaceAll(b.MAC, ":", ""))
}

// hasOptions reports whether the binding carries per-client DHCP options.
func (b binding) hasOptions() bool {
	return b.Gateway != "" || len(b.DNS) > 0 || len(b.Options) > 0
}

// segmentDNS is the DNS forwarder settings of one segment. A nil value in
// segmentConfig.DNS means the forwarder is off and dnsmasq runs DHCP only.
type segmentDNS struct {
	Upstream  []string
	Zones     []v1alpha1.DNSZone
	CacheSize int
	Domain    string
}

// segmentConfig is everything the dnsmasq config file of one segment needs.
type segmentConfig struct {
	DHCP          bool   // DHCP runs on this segment
	Iface         string // net2, net3, ...
	Network       string // kind/namespace/name of the network at Iface
	Address       string // router address on the segment, no prefix
	Range         string // "start,end"
	LeaseTime     string
	Nameservers   []string // DHCP option 6
	SearchDomains []string // DHCP option 119
	LocalDomain   string   // from spec.dhcp.dns.localDomain
	Options       *v1alpha1.DHCPOptions
	DNS           *segmentDNS
	Relay         []string // DHCP servers this segment relays to; no DHCP or DNS is served
}

// segmentConfigFor builds the config of one segment from the gateway spec, or
// returns nil when neither DHCP nor DNS runs on it. dnsServers are the
// operator's resolvers: option 6 for DHCP guests when nothing else names any,
// and the DNS forwarder's default upstream.
func segmentConfigFor(gw *v1alpha1.VPCNetworkGateway, net v1alpha1.NetworkAttachment, ifName string, dnsServers []string) *segmentConfig {
	// A relay segment forwards requests to other servers and serves nothing
	// else: no pool, no bindings, no DNS.
	if d := net.DHCP; d != nil && d.Mode == "Relay" && d.Relay != nil && (d.Enabled == nil || *d.Enabled) {
		return &segmentConfig{Iface: ifName, Network: networkKey(net), Address: routerAddress(net), Relay: d.Relay.Servers}
	}
	cfg := resolvedVNGDHCPConfig(gw.Spec.DHCP, net)
	dns := segmentDNSFor(gw, net, dnsServers)
	if cfg == nil && dns == nil {
		return nil
	}
	address := routerAddress(net)
	seg := &segmentConfig{Iface: ifName, Network: networkKey(net), Address: address, DNS: dns}
	if cfg == nil {
		return seg
	}

	start, end := vngDHCPPoolBounds(cfg, net.Address)
	seg.DHCP = true
	seg.Range = start + "," + end
	seg.LeaseTime = cfg.LeaseTime
	seg.Options = cfg.Options
	seg.Nameservers = dnsServers
	if cfg.DNS != nil {
		if len(cfg.DNS.Nameservers) > 0 {
			seg.Nameservers = cfg.DNS.Nameservers
		}
		seg.SearchDomains = cfg.DNS.SearchDomains
		seg.LocalDomain = cfg.DNS.LocalDomain
	}
	// With the forwarder on, guests ask the router, unless the spec names
	// nameservers. Otherwise they would skip the zones the forwarder holds.
	if dns != nil && (cfg.DNS == nil || len(cfg.DNS.Nameservers) == 0) {
		seg.Nameservers = []string{address}
	}
	return seg
}

// networkKey names a network attachment. Interfaces are positions in
// spec.networks, so stored per-interface state is only valid while the same
// network is at that interface.
func networkKey(net v1alpha1.NetworkAttachment) string {
	return net.Kind + "/" + net.Namespace + "/" + net.Name
}

// routerAddress is the router's address on a segment, without the prefix.
func routerAddress(net v1alpha1.NetworkAttachment) string {
	address := net.Address
	if i := strings.Index(address, "/"); i >= 0 {
		address = address[:i]
	}
	return address
}

// segmentDNSFor resolves the DNS forwarder settings of one segment: the
// gateway's block, overridden per segment. Nil means the forwarder is off.
func segmentDNSFor(gw *v1alpha1.VPCNetworkGateway, net v1alpha1.NetworkAttachment, operatorResolvers []string) *segmentDNS {
	g := gw.Spec.DNS
	if g == nil {
		return nil
	}
	enabled := g.Enabled
	if net.DNS != nil && net.DNS.Enabled != nil {
		enabled = *net.DNS.Enabled
	}
	if !enabled {
		return nil
	}

	d := &segmentDNS{Upstream: g.Upstream, Zones: g.Zones, CacheSize: 1000, Domain: g.Domain}
	if g.CacheSize != nil {
		d.CacheSize = int(*g.CacheSize)
	}
	if net.DNS != nil {
		if len(net.DNS.Upstream) > 0 {
			d.Upstream = net.DNS.Upstream
		}
		if len(net.DNS.Zones) > 0 {
			d.Zones = net.DNS.Zones
		}
	}
	if len(d.Upstream) == 0 {
		d.Upstream = operatorResolvers
	}
	return d
}

// oneLine removes carriage returns and newlines from string values. A newline
// would start a new dnsmasq directive, and validation is not the only guard:
// dhcp-script would run a program.
func oneLine(args []any) []any {
	out := make([]any, len(args))
	for i, a := range args {
		if str, ok := a.(string); ok {
			out[i] = stripNL(str)
			continue
		}
		out[i] = a
	}
	return out
}

// stripNL removes carriage returns and newlines from one string.
func stripNL(s string) string { return strings.NewReplacer("\n", "", "\r", "").Replace(s) }

// renderSegmentConf renders net<N>.conf. dnsmasq listens on the segment router
// address only, never on the uplink, so the gateway is not an open resolver.
func renderSegmentConf(seg segmentConfig) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", oneLine(args)...) }

	line("interface=%s", seg.Iface)
	line("listen-address=%s", seg.Address)
	line("bind-interfaces")
	line("user=root")
	line("no-resolv")
	line("log-dhcp")
	if len(seg.Relay) > 0 {
		for _, server := range seg.Relay {
			line("dhcp-relay=%s,%s", seg.Address, server)
		}
		line("port=0")
		return b.String()
	}
	if seg.DHCP {
		renderDHCP(line, seg)
	}

	if d := seg.DNS; d == nil {
		line("port=0")
	} else {
		for _, u := range d.Upstream {
			line("server=%s", u)
		}
		for _, z := range d.Zones {
			for _, s := range z.Servers {
				line("server=/%s/%s", z.Name, s)
			}
		}
		if d.Domain != "" {
			line("local=/%s/", d.Domain)
			line("domain=%s", d.Domain)
			line("expand-hosts")
		}
		// dnsmasq puts a binding's name into DNS only while that client holds a
		// lease, so a VM with a static address would never resolve. The bound
		// names are also served from a hosts-format file, which needs no lease.
		line("addn-hosts=%s/%s/dns.d", gwRunDir, seg.Iface)
		// Names that guests send in their DHCP requests must not reach DNS, or a
		// guest could answer for another VM's name or the gateway's. Only the
		// names the operator wrote resolve.
		line("dhcp-ignore-names")
		line("cache-size=%d", d.CacheSize)
	}
	return b.String()
}

// renderDHCP renders the DHCP part of a segment's config.
func renderDHCP(line func(string, ...any), seg segmentConfig) {
	line("dhcp-leasefile=%s/dnsmasq-%s.leases", dnsmasqLeaseDir, seg.Iface)
	line("dhcp-range=%s,%s", seg.Range, seg.LeaseTime)
	line("dhcp-hostsdir=%s/%s/hosts.d", gwRunDir, seg.Iface)
	line("dhcp-optsdir=%s/%s/opts.d", gwRunDir, seg.Iface)

	if len(seg.Nameservers) > 0 {
		line("dhcp-option=6,%s", strings.Join(seg.Nameservers, ","))
	}
	if len(seg.SearchDomains) > 0 {
		line("dhcp-option=119,%s", strings.Join(seg.SearchDomains, ","))
	}
	if seg.LocalDomain != "" {
		line("domain=%s", seg.LocalDomain)
		line("expand-hosts")
	}
	if o := seg.Options; o != nil {
		if o.Router != "" {
			line("dhcp-option=3,%s", o.Router)
		}
		if o.MTU != nil {
			line("dhcp-option=26,%d", *o.MTU)
		}
		if len(o.NTPServers) > 0 {
			line("dhcp-option=42,%s", strings.Join(o.NTPServers, ","))
		}
		if len(o.Routes) > 0 {
			parts := make([]string, 0, 2*len(o.Routes))
			for _, r := range o.Routes {
				parts = append(parts, r.Destination, r.Via)
			}
			line("dhcp-option=121,%s", strings.Join(parts, ","))
		}
		if o.DomainName != "" {
			line("dhcp-option=15,%s", o.DomainName)
		}
		if o.TFTPServer != "" {
			line("dhcp-option=66,%s", o.TFTPServer)
		}
		if o.BootFile != "" {
			line("dhcp-option=67,%s", o.BootFile)
		}
		for _, custom := range o.Custom {
			line("dhcp-option=%s", strings.TrimPrefix(custom, "dhcp-option="))
		}
	}
}

// renderHostsFile renders the --dhcp-hostsdir file of one segment: one line per
// binding, "mac[,set:tag],ip[,hostname][,lease]". The tag appears only when the
// binding has per-client options, which renderOptsFile writes under that tag.
func renderHostsFile(bindings []binding) string {
	var b strings.Builder
	for _, bd := range bindings {
		fields := []any{bd.MAC}
		if bd.hasOptions() {
			fields = append(fields, "set:"+bd.tag())
		}
		fields = append(fields, bd.IP)
		if bd.Hostname != "" {
			fields = append(fields, bd.Hostname)
		}
		if bd.LeaseTime != "" {
			fields = append(fields, bd.LeaseTime)
		}
		fmt.Fprintf(&b, strings.TrimSuffix(strings.Repeat("%s,", len(fields)), ",")+"\n", oneLine(fields)...)
	}
	return b.String()
}

// renderDNSHostsFile renders the bound names file of one segment, in hosts
// format: "ip name" for each binding with a name. dnsmasq adds the segment
// domain (expand-hosts). Only an IPv4 address and a single DNS label are
// written; the supervisor refuses any other line, and a name with dots would
// not get the domain.
func renderDNSHostsFile(bindings []binding) string {
	var b strings.Builder
	seen := map[string]bool{}
	for _, bd := range bindings {
		ip := net.ParseIP(bd.IP)
		if bd.Hostname == "" || seen[bd.Hostname] || ip == nil || ip.To4() == nil || ip.String() != bd.IP || len(validation.IsDNS1123Label(bd.Hostname)) > 0 {
			continue
		}
		seen[bd.Hostname] = true
		fmt.Fprintf(&b, "%s %s\n", bd.IP, bd.Hostname)
	}
	return b.String()
}

// renderOptsFile renders the --dhcp-optsdir file of one segment: the per-client
// DHCP options of the bindings that have any, each under the binding's tag.
func renderOptsFile(bindings []binding) string {
	var b strings.Builder
	for _, bd := range bindings {
		if !bd.hasOptions() {
			continue
		}
		tag := bd.tag()
		if bd.Gateway != "" {
			fmt.Fprintf(&b, "tag:%s,option:router,%s\n", tag, stripNL(bd.Gateway))
		}
		if len(bd.DNS) > 0 {
			fmt.Fprintf(&b, "tag:%s,option:dns-server,%s\n", tag, stripNL(strings.Join(bd.DNS, ",")))
		}
		for _, o := range bd.Options {
			fmt.Fprintf(&b, "tag:%s,%s\n", tag, stripNL(strings.TrimPrefix(o, "dhcp-option=")))
		}
	}
	return b.String()
}

// configMapName is the name of the gateway's dnsmasq ConfigMap.
func configMapName(gw *v1alpha1.VPCNetworkGateway) string { return gw.Name + "-dnsmasq" }

// renderConfigMap builds the ConfigMap the router pod mounts. Keys are flat,
// because a ConfigMap key cannot hold a slash: net<N>.conf and net<N>.hosts
// per segment (plus net<N>.opts for per-client options and net<N>.dns for the
// bound names DNS answers). The supervisor copies them into per-segment
// directories.
func renderConfigMap(gw *v1alpha1.VPCNetworkGateway, segs []segmentConfig, bindings map[string][]binding) *corev1.ConfigMap {
	data := make(map[string]string, 2*len(segs))
	for _, seg := range segs {
		data[seg.Iface+".conf"] = renderSegmentConf(seg)
		data[seg.Iface+".hosts"] = renderHostsFile(bindings[seg.Iface])
		data[seg.Iface+".opts"] = renderOptsFile(bindings[seg.Iface])
		data[seg.Iface+".dns"] = renderDNSHostsFile(bindings[seg.Iface])
	}
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configMapName(gw),
			Namespace: gw.Namespace,
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(gw, v1alpha1.GroupVersion.WithKind("VPCNetworkGateway")),
			},
		},
		Data: data,
	}
}
