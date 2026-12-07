package networkgateway

import (
	"encoding/json"
	"fmt"
	stdnet "net"
	"net/netip"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/gwlb"
)

const (
	// dnsmasqLeaseDir holds dnsmasq lease files (a PVC when persistence is on).
	dnsmasqLeaseDir = "/var/lib/dnsmasq"
	// gwConfigDir is where the gateway's dnsmasq ConfigMap is mounted.
	gwConfigDir = "/etc/gw"
)

// vngPodName returns the deterministic pod name for a VPCNetworkGateway.
// The name is "vng-<gateway-name>" truncated to 63 characters.
func vngPodName(gw *v1alpha1.VPCNetworkGateway) string {
	name := fmt.Sprintf("vng-%s", gw.Name)
	if len(name) > 63 {
		name = name[:63]
	}
	return name
}

// resetTables empties each of these tables right after the script adds it,
// for every table the script adds. The pod network namespace outlives a
// container restart, so the script can run again over rules an earlier run
// added; without the flush they repeat. The table and its base chains are
// kept, so the forward chain's drop policy holds while the rules are rebuilt.
// A delete here would leave the router forwarding with no firewall until the
// rules were added again. The gwroute and gwipsec tables reset themselves
// where they are built.
func resetTables(script string) string {
	for _, table := range []string{"ip filter", "ip nat", "inet gwagent"} {
		add := "nft add table " + table + "\n"
		script = strings.Replace(script, add, add+"nft flush table "+table+"\n", 1)
	}
	return script
}

// agentPort is where the router serves router/bin/gw-agent, next to the status port.
const agentPort = 9103

// multusAttachment represents a single entry in the Multus
// k8s.v1.cni.cncf.io/networks annotation.
type multusAttachment struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
	// IPs/MAC bind the interface to concrete addresses. OVN-Kubernetes
	// honours these for ipam-less (LocalNet/Layer2) networks; without them
	// the pod's interfaces come up unaddressed and, on the uplink, with a
	// MAC the VPC fabric will not deliver to.
	IPs []string `json:"ips,omitempty"`
	MAC string   `json:"mac,omitempty"`
}

// buildPod constructs the Pod spec for a VPCNetworkGateway.
//
// The pod attaches to all spec.networks and the spec.uplink.network (if set).
// The init script configures segment addresses, optional firewall rules, optional
// NAT rules, and optional dnsmasq DHCP servers before running sleep infinity.
//
// autoReservations is an optional map of network name → discovered MAC→IP pairs
// from VM annotations. Pass nil when auto-reservations are not in use.
// uplinkCIDR is the uplink network's VPC subnet CIDR (empty when no uplink);
// it supplies the uplink interface's prefix length and default-route gateway.
// buildPod builds the router pod with no operator-level DNS default. Callers
// that know the VPC resolvers should use buildPodWithDNS.
func buildPod(gw *v1alpha1.VPCNetworkGateway, image, clusterID, uplinkCIDR string) *corev1.Pod {
	return buildMemberPod(gw, image, clusterID, uplinkCIDR, 0, "active")
}

// buildMemberPod builds the router pod of member `member`. role is the role it
// starts in ("active" or "standby"); it only matters on the first start, after
// which the member's run directory decides. Without high availability this is
// the one pod a gateway has always had.
func buildMemberPod(gw *v1alpha1.VPCNetworkGateway, image, clusterID, uplinkCIDR string, member int32, role string) *corev1.Pod {
	podName := memberPodName(gw, member)

	// Build Multus network attachments
	attachments := buildVNGMultusAttachments(gw, uplinkCIDR)
	multusJSON, _ := json.Marshal(attachments)

	// Build the init script
	script := buildVNGInitScript(gw, uplinkCIDR)

	isTrue := true
	isFalse := false
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      podName,
			Namespace: gw.Namespace,
			Labels: map[string]string{
				"app":                         fmt.Sprintf("vng-%s", gw.Name),
				"vpc.rovs.ibm.com/managed-by": "networkgateway",
			},
			Annotations: map[string]string{
				"k8s.v1.cni.cncf.io/networks": string(multusJSON),
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion:         "vpc.rovs.ibm.com/v1alpha1",
					Kind:               "VPCNetworkGateway",
					Name:               gw.Name,
					UID:                gw.UID,
					Controller:         &isTrue,
					BlockOwnerDeletion: &isTrue,
				},
			},
		},
		Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyAlways,
			// The platform refuses net.ipv4.ip_forward as a pod sysctl, so a
			// one-line privileged init container sets it. The router itself
			// then runs without privilege.
			InitContainers: []corev1.Container{
				{
					Name:    "enable-forwarding",
					Image:   image,
					Command: []string{"/bin/sh", "-c", enableForwardingCommand(gw)},
					SecurityContext: &corev1.SecurityContext{
						Privileged: &isTrue,
					},
				},
			},
			Containers: []corev1.Container{
				{
					Name:    "gateway",
					Image:   image,
					Command: []string{"/bin/bash", "-c", script},
					SecurityContext: &corev1.SecurityContext{
						AllowPrivilegeEscalation: &isFalse,
						Capabilities: &corev1.Capabilities{
							Drop: []corev1.Capability{"ALL"},
							Add:  []corev1.Capability{"NET_ADMIN", "NET_RAW", "NET_BIND_SERVICE"},
						},
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
				},
			},
		},
	}

	pod.Spec.Containers[0].Env = healthEnv(gw)
	if haEnabled(gw) {
		// Two members: the role label is for people and the topology page, the
		// anti-affinity keeps the pair on different workers.
		pod.Labels[roleLabel] = role
		pod.Spec.Affinity = &corev1.Affinity{PodAntiAffinity: &corev1.PodAntiAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{{
				TopologyKey:   "kubernetes.io/hostname",
				LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": fmt.Sprintf("vng-%s", gw.Name)}},
			}},
		}}
		for i := range pod.Spec.Containers[0].Env {
			if pod.Spec.Containers[0].Env[i].Name == "GW_ROLE" {
				pod.Spec.Containers[0].Env[i].Value = role
			}
		}
	}
	pod.Spec.Containers[0].ReadinessProbe = healthProbe("--ready", 5, 5, 2)
	pod.Spec.Containers[0].LivenessProbe = healthProbe("--live", 30, 15, 3)

	// Apply optional pod-level overrides
	if gw.Spec.Pod != nil {
		if gw.Spec.Pod.Resources != nil {
			pod.Spec.Containers[0].Resources = *gw.Spec.Pod.Resources
		}
		if len(gw.Spec.Pod.NodeSelector) > 0 {
			pod.Spec.NodeSelector = gw.Spec.Pod.NodeSelector
		}
		if len(gw.Spec.Pod.Tolerations) > 0 {
			pod.Spec.Tolerations = gw.Spec.Pod.Tolerations
		}
		if gw.Spec.Pod.RuntimeClassName != nil {
			pod.Spec.RuntimeClassName = gw.Spec.Pod.RuntimeClassName
		}
		if gw.Spec.Pod.PriorityClassName != "" {
			pod.Spec.PriorityClassName = gw.Spec.Pod.PriorityClassName
		}
	}

	// Inject metrics exporter sidecar if enabled
	if gw.Spec.Metrics != nil && gw.Spec.Metrics.Enabled {
		pod.Spec.Containers = append(pod.Spec.Containers, buildMetricsSidecar(gw.Spec.Metrics, image))
	}

	// dnsmasq keeps its leases on a volume: with every capability dropped, root
	// cannot write into a directory the package left owned by the dnsmasq user.
	// Leases go on the PVC when persistence is on, else an emptyDir. The
	// supervisor works in /run/gw and reads settings from the ConfigMap.
	// The supervisor works in /run/gw and reads settings from the ConfigMap.
	// The ConfigMap is optional: a gateway with no DHCP and no DNS has none.
	optional := true
	pod.Spec.Volumes = append(pod.Spec.Volumes,
		corev1.Volume{Name: "gw-run", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		corev1.Volume{Name: "gw-config", VolumeSource: corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: configMapName(gw)},
				Optional:             &optional,
			},
		}},
	)
	pod.Spec.Containers[0].VolumeMounts = append(pod.Spec.Containers[0].VolumeMounts,
		corev1.VolumeMount{Name: "gw-run", MountPath: gwRunDir},
		corev1.VolumeMount{Name: "gw-config", MountPath: gwConfigDir, ReadOnly: true},
	)
	// The load balancer config is always mounted, so adding the first load
	// balancer does not change the pod; gw-lbd polls it.
	pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{Name: "gw-lb", VolumeSource: corev1.VolumeSource{
		ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: lbConfigMapName(gw)},
			Optional:             &optional,
		},
	}})
	pod.Spec.Containers[0].VolumeMounts = append(pod.Spec.Containers[0].VolumeMounts,
		corev1.VolumeMount{Name: "gw-lb", MountPath: lbConfigDir, ReadOnly: true})

	// dnsmasq keeps its leases on a volume: with every capability dropped, root
	// cannot write into a directory the package left owned by the dnsmasq user.
	// Leases go on the PVC when persistence is on, else an emptyDir. The volume
	// is there whenever any DHCP block is set, enabled or not: switching DHCP
	// off must not change the pod.
	if needsLeaseVolume(gw) {
		leaseSource := corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}
		if leasePersistence(gw) != nil {
			leaseSource = corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: leaseClaimName(gw, member)},
			}
		}
		pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{Name: "dhcp-leases", VolumeSource: leaseSource})
		pod.Spec.Containers[0].VolumeMounts = append(pod.Spec.Containers[0].VolumeMounts,
			corev1.VolumeMount{Name: "dhcp-leases", MountPath: dnsmasqLeaseDir})
	}

	return pod
}

// needsLeaseVolume reports whether the router pod mounts the lease volume: when
// spec.dhcp or any segment's dhcp block is set. A segment can switch DHCP on by
// itself, and dnsmasq then writes its lease file into the volume.
func needsLeaseVolume(gw *v1alpha1.VPCNetworkGateway) bool {
	if gw.Spec.DHCP != nil {
		return true
	}
	for _, n := range gw.Spec.Networks {
		if n.DHCP != nil {
			return true
		}
	}
	return false
}

// buildVNGMultusAttachments constructs the Multus network-attachment list.
// The uplink interface (if present) is listed first, followed by workload
// networks, and the route VNI (when the gateway has one) last.
//
// No interface carries an IP in the Multus request. Passing an IP makes OVN
// bind port security to it, and OVN then drops any frame whose destination IP
// is not that address — which silently blackholes exactly the forwarded
// traffic a router exists to carry: VM → 1.1.1.1 on a workload network, and on
// the uplink every packet a VPC route (uplink.vpcRoutes) sends to the gateway.
// Instead the router configures its addresses inside the pod (see
// buildVNGInitScript), leaving OVN MAC-only port security, so it accepts
// frames for arbitrary destinations. The uplink keeps its MAC: the VPC fabric
// delivers only to the VNI's MAC.
func buildVNGMultusAttachments(gw *v1alpha1.VPCNetworkGateway, uplinkCIDR string) []multusAttachment {
	attachments := make([]multusAttachment, 0, len(gw.Spec.Networks)+1)

	// Uplink first (if configured)
	if gw.Spec.Uplink != nil {
		att := multusAttachment{
			Name:      gw.Spec.Uplink.Network,
			Namespace: gw.Spec.Uplink.Namespace,
		}
		if gw.Status.UplinkMAC != "" {
			att.MAC = gw.Status.UplinkMAC
		}
		attachments = append(attachments, att)
	}

	// Workload networks — MAC-only (IP configured in-pod, see comment above).
	for _, net := range gw.Spec.Networks {
		attachments = append(attachments, multusAttachment{
			Name:      net.Name,
			Namespace: net.Namespace,
		})
	}

	// The route VNI goes last, so the uplink and the workload networks keep
	// their interface names. It attaches through its own NAD, a copy of the
	// uplink's (see route_nad.go), MAC only: the router sets its address in the
	// pod, as on the uplink.
	if routeIface(gw) != "" {
		attachments = append(attachments, multusAttachment{
			Name:      routeNADName(gw),
			Namespace: gw.Spec.Uplink.Namespace,
			MAC:       gw.Status.RouteMAC,
		})
	}

	return attachments
}

// uplinkAddresses lists the addresses the router sets on the uplink: the VNI's
// own (uplinkCIDR supplies the prefix length) and the gateway's public
// addresses. The uplink VNI runs EnableInfrastructureNat=false, so public
// traffic (PAR, FIP) arrives un-NAT'd (dst = the public IP) and DNAT'd return
// traffic leaves with src = the public IP; the pod must own each address. A
// CIDR owns only its first address, so each public address mapped to a VM
// (nat.oneToOne) is listed on its own.
func uplinkAddresses(gw *v1alpha1.VPCNetworkGateway, uplinkCIDR string) []string {
	ip := gw.Status.UplinkIP
	if gw.Spec.Uplink == nil || ip == "" || ip == "0.0.0.0" {
		return nil
	}
	addrs := []string{ipWithPrefix(ip, uplinkCIDR)}
	if par := gw.Status.PublicAddressRangeCIDR; par != "" {
		addrs = append(addrs, par)
	}
	if fip := gw.Status.FloatingIP; fip != "" {
		addrs = append(addrs, fip+"/32")
	}
	if gw.Spec.NAT != nil {
		for _, m := range gw.Spec.NAT.OneToOne {
			addrs = append(addrs, m.ExternalAddress+"/32")
		}
	}
	return addrs
}

// ipWithPrefix joins a bare IP with its subnet's prefix length
// ("10.240.64.4" + "10.240.64.0/24" → "10.240.64.4/24"). Falls back to /24
// when the CIDR is unknown.
func ipWithPrefix(ip, cidr string) string {
	if idx := strings.LastIndex(cidr, "/"); idx >= 0 {
		return ip + cidr[idx:]
	}
	return ip + "/24"
}

// subnetGatewayIP returns the VPC subnet's implicit router address — the
// first host of the CIDR (e.g. "10.240.64.0/24" → "10.240.64.1"). Empty when
// the CIDR cannot be parsed.
func subnetGatewayIP(cidr string) string {
	_, ipnet, err := stdnet.ParseCIDR(cidr)
	if err != nil {
		return ""
	}
	ip := ipnet.IP.To4()
	if ip == nil {
		return ""
	}
	gw := make(stdnet.IP, len(ip))
	copy(gw, ip)
	gw[3]++
	return gw.String()
}

// buildVNGInitScript generates the bash init script for the gateway pod.
// autoReservations is a map of network name → auto-discovered DHCP reservations
// from VM annotations. May be nil.
func buildVNGInitScript(gw *v1alpha1.VPCNetworkGateway, uplinkCIDR string) string {
	return vngScript(gw, uplinkCIDR, false)
}

// vngScript is buildVNGInitScript; tunnels adds what the gateway's IPsec
// tunnels need (see addIPsec). Without tunnels the script is unchanged.
func vngScript(gw *v1alpha1.VPCNetworkGateway, uplinkCIDR string, tunnels bool) string {
	var sb strings.Builder
	sb.WriteString("set -e\n\n")

	// The member's role. /run/gw outlives a container restart, so a promoted
	// member that restarts keeps its role; GW_ROLE is only the first start.
	// A standby keeps the rules and routes below but takes no segment address
	// and runs no dnsmasq until the operator promotes it (router/bin/gw-agent).
	sb.WriteString("# Role: the run directory wins over the first-start environment\n")
	sb.WriteString("mkdir -p /run/gw\n")
	sb.WriteString(`ROLE=$(cat /run/gw/role 2>/dev/null || echo "${GW_ROLE:-active}")` + "\n")
	sb.WriteString("echo \"$ROLE\" > /run/gw/role\n\n")

	// Configure the router's address on each workload segment in-pod. The
	// Multus request omits these IPs on purpose (see buildVNGMultusAttachments)
	// so OVN keeps MAC-only port security and forwards arbitrary-destination
	// frames — so the interfaces come up unaddressed and we add the IPs here.
	// Multus names interfaces net1, net2, ... in attachment order; the uplink
	// (when present) is net1, so workload segments start at net2.
	{
		ifBase := 1
		if gw.Spec.Uplink != nil {
			ifBase = 2
		}
		sb.WriteString("# Configure router addresses on the workload segments (active member only)\n")
		sb.WriteString("if [ \"$ROLE\" = active ]; then\n")
		for i, net := range gw.Spec.Networks {
			fmt.Fprintf(&sb, "ip addr replace %s dev net%d\n", shq(net.Address), i+ifBase)
		}
		sb.WriteString("\nfi\n\n")
	}

	// Egress via the VPC uplink: net1 is the first Multus attachment (the
	// uplink), and the VPC subnet's implicit router is its first host.
	if gw.Spec.Uplink != nil {
		if addrs := uplinkAddresses(gw, uplinkCIDR); len(addrs) > 0 {
			sb.WriteString("# Uplink addresses (the Multus request carries none, see buildVNGMultusAttachments)\n")
			for _, a := range addrs {
				fmt.Fprintf(&sb, "ip addr replace %s dev net1\n", shq(a))
			}
			sb.WriteString("\n")
		}
		if gwIP := subnetGatewayIP(uplinkCIDR); gwIP != "" {
			sb.WriteString("# Route egress via the VPC uplink\n")
			if routeIface(gw) != "" {
				// The uplink subnet's route moves to the route VNI below, so the
				// next hop is not "on link" through net1 any more.
				fmt.Fprintf(&sb, "ip route replace default via %s dev net1 onlink\n\n", shq(gwIP))
			} else {
				fmt.Fprintf(&sb, "ip route replace default via %s dev net1\n\n", shq(gwIP))
			}
			sb.WriteString(buildRouteVNIScript(gw, uplinkCIDR, gwIP, tunnels))
		}
	}

	// Firewall rules
	if gw.Spec.Firewall != nil && gw.Spec.Firewall.Enabled && len(gw.Spec.Firewall.Rules) > 0 {
		sb.WriteString("# Configure nftables firewall\n")
		sb.WriteString(firewallScript(gw.Spec.Firewall, uplinkIfaces(uplinkIface(gw), tunnels)))
		sb.WriteString("\n")
	}

	// NAT rules (only when uplink is present)
	if gw.Spec.NAT != nil && gw.Spec.Uplink != nil {
		sb.WriteString("# Configure NAT rules\n")
		sb.WriteString(buildVNGNATScript(gw.Spec.NAT, egressSNATAddress(gw), snatInterface(gw)))
		sb.WriteString("\n")
	}
	if tunnels {
		sb.WriteString(ipsecScript(gw))
	}

	// One supervisor per workload segment (router/bin/gw-dhcpd). It runs
	// dnsmasq only while the segment has a config in the gateway's ConfigMap.
	// Settings, bindings and whether DHCP or DNS runs at all live in that
	// ConfigMap, not in this script, so switching a service on or off never
	// changes the pod. Multus names interfaces net1, net2, ... in attachment
	// order; the uplink (when present) occupies net1.
	sb.WriteString("# Start the dnsmasq supervisors and the load balancers (active member only)\n")
	sb.WriteString("if [ \"$ROLE\" = active ]; then\n")
	for _, ifName := range workloadIfaces(gw) {
		fmt.Fprintf(&sb, "gw-dhcpd %s &\n", ifName)
	}
	sb.WriteString("gw-lbd &\n")
	if tunnels {
		sb.WriteString("gw-ipsecd &\n")
	}
	sb.WriteString("\nfi\n\n")
	// The operator reads what the supervisors report from the pod IP.
	// It listens on the pod IP only: not on the VPC-facing uplink, and not on the
	// segments the guests use.
	fmt.Fprintf(&sb, "# Serve the supervisors' status on the pod IP only\nncat -lk \"$POD_IP\" %d --max-conns 4 --sh-exec /usr/local/bin/gw-status &\n\n", statusPort)

	// The member agent takes the operator's role orders and answers its health
	// probe (router/bin/gw-agent). Same rule as the status server: pod IP only.
	// Only high availability gateways run it: a single pod has nobody to take
	// its role, so an agent there would only be a way to switch it off.
	//
	// Binding to the pod IP is not enough: Linux accepts a packet for a local
	// address from any interface, and a NetworkPolicy only filters the primary
	// one. A guest on a segment could reach the agent through the router. So the
	// agent and state sync ports are dropped on every interface but the pod
	// network, before the agent starts.
	fmt.Fprintf(&sb, "# Serve the member agent on the pod IP only (high availability gateways)\nif [ \"${GW_AGENT:-}\" = on ]; then\n"+
		"nft add table inet gwagent\n"+
		"nft add chain inet gwagent in '{ type filter hook input priority -5; policy accept; }'\n"+
		"nft add rule inet gwagent in iif != \"eth0\" tcp dport %d drop\n"+
		"nft add rule inet gwagent in iif != \"eth0\" udp dport %d drop\n"+
		"ncat -lk \"$POD_IP\" %d --max-conns 4 --sh-exec /usr/local/bin/gw-agent &\nfi\n\n", agentPort, conntrackSyncPort, agentPort)

	sb.WriteString("# Keep the pod running\n")
	sb.WriteString("exec sleep infinity\n")

	return resetTables(sb.String())
}

// oifMatch is the nft output-interface match for a rule, with its leading
// space, or "" when the rule applies to every interface.
func oifMatch(oif string) string {
	if oif == "" {
		return ""
	}
	return fmt.Sprintf(" oifname %q", oif)
}

// snatInterface is the only interface the gateway's source NAT applies to: the
// uplink. Without the match, traffic from one segment to another through the
// gateway would have its source address rewritten too. "" for an internal
// router, which has no uplink and no source NAT to a public address.
func snatInterface(gw *v1alpha1.VPCNetworkGateway) string {
	return uplinkIface(gw)
}

// enableForwardingCommand is what the privileged init container runs: it turns
// on forwarding, and for a gateway with a route VNI also the settings that two
// interfaces in one subnet need.
//
// Reverse-path filter is loose (2) for all interfaces and new ones. The kernel
// uses the larger of the "all" value and the interface's own, so setting "all"
// is enough; no per-interface value can make it stricter than 2. Traffic from
// the VPC can arrive on either VNI and replies leave by the other.
//
// ARP: by default Linux answers a request for any of its addresses on any
// interface. With two VNIs in one subnet that would tell the fabric the wrong
// MAC for an address. arp_ignore=1 answers only for an address on the receiving
// interface, and arp_announce=2 sends requests from the sending interface's own
// address. They are set on these two interfaces only, not on the workload ones.
func enableForwardingCommand(gw *v1alpha1.VPCNetworkGateway) string {
	cmd := "echo 1 > /proc/sys/net/ipv4/ip_forward"
	ri := routeIface(gw)
	if ri == "" {
		return cmd
	}
	// The kernel uses the larger of conf/all and conf/<iface>, so all is 0 and
	// each interface carries its own value: loose (2) on the two VPC-facing
	// interfaces, where VPC traffic can arrive on either, and strict (1) on the
	// gateway's own networks, so a VM cannot fake a source the route VNI would
	// carry into the VPC.
	cmd += "; echo 0 > /proc/sys/net/ipv4/conf/all/rp_filter; echo 1 > /proc/sys/net/ipv4/conf/default/rp_filter"
	for _, i := range []string{uplinkIface(gw), ri} {
		cmd += fmt.Sprintf("; echo 2 > /proc/sys/net/ipv4/conf/%s/rp_filter", i)
	}
	for _, i := range workloadIfaces(gw) {
		cmd += fmt.Sprintf("; echo 1 > /proc/sys/net/ipv4/conf/%s/rp_filter", i)
	}
	for _, i := range []string{uplinkIface(gw), ri} {
		cmd += fmt.Sprintf("; echo 1 > /proc/sys/net/ipv4/conf/%s/arp_ignore; echo 2 > /proc/sys/net/ipv4/conf/%s/arp_announce", i, i)
	}
	return cmd
}

// buildRouteVNIScript addresses the route VNI and routes the private ranges
// through it; the default route stays on the uplink. The gateway's own networks
// are connected routes, more specific than these ranges, so they still win.
// Empty without a route VNI.
//
// The route VNI is in the uplink subnet, so both VNIs get a connected route for
// that subnet. The first one (the uplink's) would carry traffic to hosts in the
// subnet, and the VPC drops a VM's source address on the uplink VNI (no IP
// spoofing there). So the subnet route is replaced by one on the route VNI. It
// runs last so that a restart, which re-adds addresses, still ends with the
// subnet on the route VNI. The uplink keeps its gateway through "onlink".
//
// With tunnels, traffic from a peer network to a LocalNet VM leaves this way
// with the peer's address, so the peer networks (the set ipsec_peers, filled
// by router/bin/gw-ipsecd) may leave too, but only a packet that came out of
// IPsec (route or policy mode): a VM cannot use a peer address as a way out.
func buildRouteVNIScript(gw *v1alpha1.VPCNetworkGateway, uplinkCIDR, gwIP string, tunnels bool) string {
	ri := routeIface(gw)
	if ri == "" {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("# Route VNI: address, private ranges, and the uplink subnet (see buildRouteVNIScript)\n")
	fmt.Fprintf(&sb, "ip addr replace %s dev %s\n", shq(ipWithPrefix(gw.Status.RouteIP, uplinkCIDR)), ri)
	for _, cidr := range privateRanges {
		fmt.Fprintf(&sb, "ip route replace %s via %s dev %s onlink\n", cidr, shq(gwIP), ri)
	}
	if _, subnet, err := stdnet.ParseCIDR(uplinkCIDR); err == nil {
		fmt.Fprintf(&sb, "ip route replace %s dev %s\n", subnet.String(), ri)
	}
	// The route VNI may send any source into the VPC (IP spoofing on), so
	// only the gateway's own networks may leave through it. The table is
	// rebuilt on a container restart.
	var nets []string
	for _, n := range gw.Spec.Networks {
		if p, err := netip.ParsePrefix(n.Address); err == nil {
			nets = append(nets, p.Masked().String())
		}
	}
	sb.WriteString("nft delete table ip gwroute 2>/dev/null || true\n")
	sb.WriteString("nft add table ip gwroute\n")
	sb.WriteString("nft add chain ip gwroute forward '{ type filter hook forward priority -10; policy accept; }'\n")
	if tunnels {
		fmt.Fprintf(&sb, "nft add set ip gwroute %s %s\n", ipsecPeerSet, ipsecPeerSetSpec)
		fmt.Fprintf(&sb, "nft add rule ip gwroute forward oifname %q meta secpath exists ip saddr @%s accept\n", ri, ipsecPeerSet)
	}
	if len(nets) > 0 {
		fmt.Fprintf(&sb, "nft add rule ip gwroute forward oifname %q ip saddr != { %s } drop\n", ri, strings.Join(nets, ", "))
	} else {
		fmt.Fprintf(&sb, "nft add rule ip gwroute forward oifname %q drop\n", ri)
	}
	sb.WriteString("\n")
	return sb.String()
}

// uplinkIface returns the router pod's uplink interface name, or "" when the
// gateway has no uplink. Multus names attachments net1, net2, … in order and
// the uplink is always the first, matching the rest of the init script.
func uplinkIface(gw *v1alpha1.VPCNetworkGateway) string {
	if gw.Spec.Uplink == nil {
		return ""
	}
	return "net1"
}

// hasEgressRule reports whether the operator wrote any egress policy of their
// own, which suppresses the default egress accept.
func hasEgressRule(rules []v1alpha1.FirewallRule) bool {
	for _, r := range rules {
		if r.Direction == "egress" {
			return true
		}
	}
	return false
}

// uplinkIfaces are the interface names a rule about the uplink matches: the
// uplink, and with tunnels every tunnel interface, since tunnel traffic counts
// as uplink traffic. None when there is no uplink. Each gets a rule of its
// own: older nftables refuse a wildcard inside a set.
func uplinkIfaces(iface string, tunnels bool) []string {
	switch {
	case iface == "":
		return nil
	case tunnels:
		return []string{iface, ipsecIfacePattern}
	default:
		return []string{iface}
	}
}

// buildVNGFirewallScript generates nftables commands from the firewall spec.
// The chain runs with policy drop, so a rule that names a non-existent
// interface silently blackholes every forwarded packet — iface must be a real
// interface name, or empty to omit the match entirely.
func buildVNGFirewallScript(fw *v1alpha1.GatewayFirewall, iface string) string {
	return firewallScript(fw, uplinkIfaces(iface, false))
}

// firewallScript is buildVNGFirewallScript for the uplink's interface names
// (uplinkIfaces): a rule about the uplink is written once for each, in order.
func firewallScript(fw *v1alpha1.GatewayFirewall, ifaces []string) string {
	var sb strings.Builder

	sb.WriteString("nft add table ip filter\n")
	sb.WriteString("nft add chain ip filter forward '{ type filter hook forward priority 0; policy drop; }'\n")
	sb.WriteString("nft add rule ip filter forward ct state established,related accept\n")
	// Load balancer flows (marked by gw-lbd) pass: a load balancer is an
	// explicit opt-in, and its members' own firewall still applies.
	fmt.Fprintf(&sb, "nft add rule ip filter forward ct mark %s accept\n", lbMark)

	// The chain is policy drop, and the established/related rule above only
	// covers replies — a *new* outbound connection from a workload segment
	// matches nothing and is dropped. So a rule list containing only ingress
	// entries silently kills egress, which is not what "I filtered inbound"
	// should mean on a gateway. Measured 2026-07-27: 29 packets from an L2 VM
	// fell through to the drop policy.
	//
	// Accept new flows leaving via the uplink unless the operator has written
	// egress policy of their own, in which case a blanket accept would defeat
	// it. Needs an uplink to anchor on; with none, direction is meaningless
	// here and the rule loop already ignores it.
	if len(ifaces) > 0 && !hasEgressRule(fw.Rules) {
		for _, i := range ifaces {
			fmt.Fprintf(&sb, "nft add rule ip filter forward oifname %q counter accept\n", i)
		}
	}

	for _, rule := range fw.OrderedRules() {
		var parts []string

		// Source / destination
		if rule.Source != "" {
			parts = append(parts, "ip saddr "+shq(rule.Source))
		}
		if rule.Destination != "" {
			parts = append(parts, "ip daddr "+shq(rule.Destination))
		}

		// Protocol + port
		if rule.Protocol != "" && rule.Protocol != "any" {
			parts = append(parts, "meta l4proto "+shq(rule.Protocol))
			if rule.Port != nil {
				parts = append(parts, fmt.Sprintf("th dport %d", *rule.Port))
			}
		}

		// Action
		var action string
		switch rule.Action {
		case "deny":
			action = "drop"
		case "allow":
			action = "accept"
		default:
			action = rule.Action
		}
		parts = append(parts, "counter", shq(action))
		rest := strings.Join(parts, " ")

		// Direction, relative to the uplink. With no uplink there is no
		// interface to anchor on, so the rule applies regardless of interface.
		if len(ifaces) == 0 {
			fmt.Fprintf(&sb, "nft add rule ip filter forward %s\n", rest)
			continue
		}
		dir := "oifname"
		if rule.Direction == "ingress" {
			dir = "iifname"
		}
		for _, i := range ifaces {
			fmt.Fprintf(&sb, "nft add rule ip filter forward %s %q %s\n", dir, i, rest)
		}
	}

	return sb.String()
}

// egressSNATAddress returns the public address an SNAT rule should translate
// to when the rule does not name one itself.
//
// The uplink VNI runs with infrastructure NAT disabled, so the VPC fabric does
// not translate the uplink's private address on the way out — traffic must
// leave already sourced from an address the VNI owns publicly. The floating IP
// is preferred over the public address range because it is a stable 1:1
// mapping; the PAR's base address is the fallback, being the one PAR address
// actually configured on the uplink interface.
//
// Returns "" when neither exists, which leaves the masquerade fallback in
// place for gateways whose public addressing has not been allocated yet.
func egressSNATAddress(gw *v1alpha1.VPCNetworkGateway) string {
	if gw.Status.FloatingIP != "" {
		return gw.Status.FloatingIP
	}
	if cidr := gw.Status.PublicAddressRangeCIDR; cidr != "" {
		if addr, _, err := stdnet.ParseCIDR(cidr); err == nil {
			return addr.String()
		}
	}
	return ""
}

// buildVNGNATScript generates nftables NAT commands from the NAT spec.
// defaultSNATAddress is used for SNAT rules that name no TranslatedAddress;
// when it is empty those rules fall back to masquerade. snatOif, when set, is
// the only interface the source-translating rules (one-to-one outbound, SNAT,
// masquerade) apply to: a gateway with a route VNI translates traffic leaving
// through the uplink and leaves the rest, which goes out the route VNI, alone.
func buildVNGNATScript(nat *v1alpha1.GatewayNAT, defaultSNATAddress, snatOif string) string {
	var sb strings.Builder

	sb.WriteString("nft add table ip nat\n")
	sb.WriteString("nft add chain ip nat postrouting '{ type nat hook postrouting priority 100; }'\n")
	sb.WriteString("nft add chain ip nat prerouting '{ type nat hook prerouting priority -100; }'\n")

	// NoNAT rules first (higher precedence — accept before masquerade)
	for _, rule := range nat.NoNAT {
		fmt.Fprintf(&sb,
			"nft add rule ip nat postrouting ip saddr %s ip daddr %s accept\n",
			shq(rule.Source), shq(rule.Destination),
		)
	}

	// One-to-one outbound: before the shared SNAT rules, which would take the VM first.
	sb.WriteString(oneToOneOutbound(nat.OneToOne, snatOif))

	// SNAT rules
	for _, rule := range nat.SNAT {
		translated := rule.TranslatedAddress
		if translated == "" {
			translated = defaultSNATAddress
		}
		if translated != "" {
			fmt.Fprintf(&sb,
				"nft add rule ip nat postrouting ip saddr %s%s snat to %s\n",
				shq(rule.Source), oifMatch(snatOif), shq(translated),
			)
		} else {
			fmt.Fprintf(&sb,
				"nft add rule ip nat postrouting ip saddr %s%s masquerade\n",
				shq(rule.Source), oifMatch(snatOif),
			)
		}
	}

	// One-to-one inbound: before the port-forward rules.
	sb.WriteString(oneToOneInbound(nat.OneToOne))

	// DNAT rules.
	//
	// The destination address must be matched, not just the port: a PAR binds a
	// /28 or /29 to one uplink, so several public addresses share the interface
	// and each must be able to reach a different backend. Without the match, the
	// first rule for a port captures that port on every address the uplink owns,
	// the floating IP included.
	for _, rule := range nat.DNAT {
		var parts []string
		external := rule.ExternalAddress
		if external == "" {
			// Documented default for an empty externalAddress. When the gateway
			// has no public address yet there is nothing to match on, so the
			// rule stays port-only rather than emitting an empty address.
			external = defaultSNATAddress
		}
		if external != "" {
			parts = append(parts, "ip daddr "+shq(external))
		}
		parts = append(parts, fmt.Sprintf("%s dport %d dnat to %s",
			shq(rule.Protocol), rule.ExternalPort, shq(fmt.Sprintf("%s:%d", rule.InternalAddress, rule.InternalPort))))

		fmt.Fprintf(&sb,
			"nft add rule ip nat prerouting %s\n",
			strings.Join(parts, " "),
		)
	}

	return sb.String()
}

// resolvedVNGDHCPConfig merges the global DHCP config with per-network overrides.
// Returns nil if DHCP is disabled for this network.
func resolvedVNGDHCPConfig(global *v1alpha1.RouterDHCP, net v1alpha1.NetworkAttachment) *resolvedDHCPCfg {
	// Per-network enabled flag overrides global
	if net.DHCP != nil && net.DHCP.Enabled != nil {
		if !*net.DHCP.Enabled {
			return nil
		}
	} else if global == nil || !global.Enabled {
		return nil
	}

	cfg := &resolvedDHCPCfg{
		LeaseTime: "12h",
	}

	if global != nil {
		if global.LeaseTime != "" {
			cfg.LeaseTime = global.LeaseTime
		}
		cfg.DNS = global.DNS
		cfg.Options = global.Options
	}

	if net.DHCP != nil {
		if net.DHCP.LeaseTime != "" {
			cfg.LeaseTime = net.DHCP.LeaseTime
		}
		if net.DHCP.Range != nil {
			cfg.Range = net.DHCP.Range
		}
		if len(net.DHCP.Reservations) > 0 {
			cfg.Reservations = net.DHCP.Reservations
		}
		if net.DHCP.DNS != nil {
			cfg.DNS = net.DHCP.DNS
		}
		if net.DHCP.Options != nil {
			cfg.Options = net.DHCP.Options
		}
	}

	return cfg
}

// resolvedDHCPCfg holds the merged DHCP configuration for a single network.
type resolvedDHCPCfg struct {
	LeaseTime    string
	Range        *v1alpha1.NetworkDHCPRange
	Reservations []v1alpha1.DHCPStaticReservation
	DNS          *v1alpha1.DHCPDNSConfig
	Options      *v1alpha1.DHCPOptions
}

// computeVNGDHCPRange derives a DHCP range from a network address.
// For example: "10.100.0.1/24" → "10.100.0.10,10.100.0.254,12h"
// vngDHCPPoolBounds returns the first and last address of the pool dnsmasq will
// actually serve for a network — the explicit range when the spec names one,
// else the derived default. Used to report status.networks[].dhcp so the
// reported pool cannot drift from the rendered dnsmasq config.
func vngDHCPPoolBounds(cfg *resolvedDHCPCfg, address string) (start, end string) {
	if cfg == nil {
		return "", ""
	}
	if cfg.Range != nil {
		return cfg.Range.Start, cfg.Range.End
	}
	// computeVNGDHCPRange renders "start,end,leaseTime" for the dnsmasq flag.
	parts := strings.Split(computeVNGDHCPRange(address, cfg.LeaseTime), ",")
	if len(parts) < 2 {
		return "", ""
	}
	return parts[0], parts[1]
}

func computeVNGDHCPRange(address, leaseTime string) string {
	if !strings.Contains(address, "/") {
		address += "/24"
	}

	// Parse CIDR to get start/end
	parts := strings.SplitN(address, "/", 2)
	if len(parts) != 2 {
		return ""
	}
	ip := parts[0]
	octets := strings.Split(ip, ".")
	if len(octets) != 4 {
		return ""
	}

	// Start = network base + 10 (simplified for /24 subnets)
	// Use the network address — zero out last octet and add 10
	startOctets := make([]string, 4)
	copy(startOctets, octets)
	startOctets[3] = "10"

	endOctets := make([]string, 4)
	copy(endOctets, octets)
	endOctets[3] = "254"

	start := strings.Join(startOctets, ".")
	end := strings.Join(endOctets, ".")

	return fmt.Sprintf("%s,%s,%s", start, end, leaseTime)
}

// healthProbe is an exec probe on router/bin/gw-health.
func healthProbe(mode string, initialDelay, period, failures int32) *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{
			Command: []string{"/usr/local/bin/gw-health", mode},
		}},
		InitialDelaySeconds: initialDelay,
		PeriodSeconds:       period,
		TimeoutSeconds:      3,
		FailureThreshold:    failures,
	}
}

// workloadIfaces returns the Multus interface name of each workload segment,
// in spec order. The uplink, when present, is net1, so segments start at net2.
func workloadIfaces(gw *v1alpha1.VPCNetworkGateway) []string {
	return gwlb.Ifaces(gw)
}

// healthEnv tells gw-health which interfaces to expect and which nft tables the
// spec asks for. Whether a segment serves DHCP or DNS is not here: gw-health
// reads that from the segment's config, so it can change without a new pod.
func healthEnv(gw *v1alpha1.VPCNetworkGateway) []corev1.EnvVar {
	var segs []string
	for i, ifName := range workloadIfaces(gw) {
		addr := gw.Spec.Networks[i].Address
		if j := strings.Index(addr, "/"); j >= 0 {
			addr = addr[:j]
		}
		segs = append(segs, ifName+"="+addr)
	}
	var tables []string
	if gw.Spec.Firewall != nil && gw.Spec.Firewall.Enabled && len(gw.Spec.Firewall.Rules) > 0 {
		tables = append(tables, "filter")
	}
	if gw.Spec.NAT != nil && gw.Spec.Uplink != nil {
		tables = append(tables, "nat")
	}
	var addrs []string
	for i, ifName := range workloadIfaces(gw) {
		addrs = append(addrs, ifName+"="+gw.Spec.Networks[i].Address)
	}
	env := []corev1.EnvVar{
		{Name: "GW_IFACES", Value: strings.Join(segs, " ")},
		{Name: "GW_SEGMENT_ADDRS", Value: strings.Join(addrs, " ")},
		{Name: "GW_ROLE", Value: "active"},
		{Name: "GW_NFT_TABLES", Value: strings.Join(tables, " ")},
		{Name: "POD_IP", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "status.podIP"}}},
	}
	if haEnabled(gw) {
		env = append(env, corev1.EnvVar{Name: "GW_AGENT", Value: "on"})
	}
	if stateSyncOn(gw) {
		env = append(env, corev1.EnvVar{Name: "GW_STATESYNC", Value: "on"})
	}
	return env
}

// gatewayReady reports whether the router container is Ready. A Running pod
// whose probes fail is not Ready: that is how a dead dnsmasq shows in status.
func gatewayReady(pod *corev1.Pod) bool {
	if pod.Status.Phase != corev1.PodRunning {
		return false
	}
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.Name == "gateway" {
			return cs.Ready
		}
	}
	return false
}

// leaseClaimName is the DHCP lease claim of member i. Each member keeps its own:
// a ReadWriteOnce claim cannot follow a pod to another worker, and the standby
// copies the active member's leases instead (router/bin/gw-dhcpd).
func leaseClaimName(gw *v1alpha1.VPCNetworkGateway, i int32) string {
	if i == 0 {
		return gw.Name + "-dhcp-leases"
	}
	return fmt.Sprintf("%s-dhcp-leases-m%d", gw.Name, i) // every other claim ends "-dhcp-leases"
}

// Load balancer config in the router pod (router/bin/gw-lbd).
const (
	lbConfigDir = "/etc/gw-lb"
	lbTLSDir    = "/etc/gw-lb-tls"
	// lbMark is the connection mark gw-lbd sets on load balancer flows.
	lbMark = "0x4c42"
)

// lbConfigMapName is the ConfigMap that holds the router's load balancer config.
func lbConfigMapName(gw *v1alpha1.VPCNetworkGateway) string { return gw.Name + "-lb" }

// addLBCerts projects each certificate Secret into the router: tls.crt at the
// file HAProxy reads and tls.key next to it. A change in the list changes the
// pod (a new pod is needed to mount a new Secret); a renewed certificate in the
// same Secret reaches the router without one.
func addLBCerts(pod *corev1.Pod, certs []gwlb.Cert) {
	if len(certs) == 0 {
		return
	}
	// Optional: a Secret deleted later must not stop the router pod from
	// starting. HAProxy then refuses the config and the last good one stays.
	optional := true
	var sources []corev1.VolumeProjection
	for _, c := range certs {
		sources = append(sources, corev1.VolumeProjection{Secret: &corev1.SecretProjection{
			Optional:             &optional,
			LocalObjectReference: corev1.LocalObjectReference{Name: c.Secret},
			Items: []corev1.KeyToPath{
				{Key: "tls.crt", Path: c.File},
				{Key: "tls.key", Path: c.File + ".key"},
			},
		}})
	}
	pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{Name: "gw-lb-tls",
		VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: sources}}})
	pod.Spec.Containers[0].VolumeMounts = append(pod.Spec.Containers[0].VolumeMounts,
		corev1.VolumeMount{Name: "gw-lb-tls", MountPath: lbTLSDir, ReadOnly: true})
}
