package networkgateway

import (
	"bytes"
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/gwipsec"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpnrules"
)

// IPsec in the router pod (router/bin/gw-ipsecd), for VPCSiteVPNs with
// provider gateway.
const (
	// ipsecConfigDir is where the gateway's IPsec Secret is mounted.
	ipsecConfigDir = "/etc/gw-ipsec"
	// ipsecPeerSet is the nft set gw-ipsecd fills with the enabled tunnels'
	// peer networks, in tables ip nat and ip gwroute. Peer networks may
	// overlap across connections, so the set merges them.
	ipsecPeerSet     = "ipsec_peers"
	ipsecPeerSetSpec = "'{ type ipv4_addr; flags interval; auto-merge; }'"
	// ipsecIfacePattern matches the tunnel interfaces gw-ipsecd makes (gwx<ifid>).
	ipsecIfacePattern = "gwx*"
	// modulesVolume is the worker's /lib/modules, for the init container only.
	modulesVolume = "lib-modules"
	ipsecVolume   = "gw-ipsec"
	// ipsecManagedBy marks the IPsec Secret; the admission policy lets the
	// operator write only Secrets that carry it (ipsec-secret-admission-policy.yaml).
	ipsecManagedBy = "vpc.rovs.ibm.com/managed-by"
)

// ipsecSecretName is the Secret that holds the gateway's IPsec config.
func ipsecSecretName(gw *v1alpha1.VPCNetworkGateway) string { return gw.Name + "-ipsec" }

// addIPsec changes the router pod for a gateway a provider gateway VPN names:
// the init container loads the kernel modules from the worker's own module
// files, the router mounts the IPsec Secret, and the script gets the tunnel
// rules and starts gw-ipsecd. The Secret stays mounted while any such VPN
// exists, so later VPN changes never touch the pod.
func addIPsec(pod *corev1.Pod, gw *v1alpha1.VPCNetworkGateway, uplinkCIDR string) {
	init := &pod.Spec.InitContainers[0]
	init.Command = []string{"/bin/sh", "-c", ipsecInitCommand(gw)}
	// A failed modprobe prints to stderr; the site VPN's status shows it from Terminated.Message.
	init.TerminationMessagePolicy = corev1.TerminationMessageFallbackToLogsOnError
	dir := corev1.HostPathDirectory
	optional := true
	pod.Spec.Volumes = append(pod.Spec.Volumes,
		corev1.Volume{Name: modulesVolume, VolumeSource: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{Path: "/lib/modules", Type: &dir},
		}},
		// Optional: the pod must start even if the Secret is not there yet.
		corev1.Volume{Name: ipsecVolume, VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{SecretName: ipsecSecretName(gw), Optional: &optional},
		}},
	)
	init.VolumeMounts = append(init.VolumeMounts,
		corev1.VolumeMount{Name: modulesVolume, MountPath: "/lib/modules", ReadOnly: true})
	pod.Spec.Containers[0].VolumeMounts = append(pod.Spec.Containers[0].VolumeMounts,
		corev1.VolumeMount{Name: ipsecVolume, MountPath: ipsecConfigDir, ReadOnly: true})
	pod.Spec.Containers[0].Command = []string{"/bin/bash", "-c", vngScript(gw, uplinkCIDR, true)}
}

// ipsecInitCommand is enableForwardingCommand plus what the tunnels need: new
// interfaces (the tunnels) get the strict source check, and the modules load
// last, so a failed load fails the init container and the pod does not start.
func ipsecInitCommand(gw *v1alpha1.VPCNetworkGateway) string {
	cmd := enableForwardingCommand(gw)
	if routeIface(gw) == "" {
		// A gateway with a route VNI sets it already.
		cmd += "; echo 1 > /proc/sys/net/ipv4/conf/default/rp_filter"
	}
	return cmd + "; modprobe esp4 && modprobe xfrm_interface"
}

// ipsecScript is the tunnels' part of the router script, after the NAT rules:
//   - traffic to a peer network is never source-translated (the peer sees the
//     VMs' real addresses); the nat table is made when NAT is off;
//   - IKE to the gateway's public address is accepted ahead of any port
//     forward, so no DNAT rule can take it (the pod has no input filter);
//     other addresses (one-to-one NAT, a public address range) still forward
//     UDP 500 and 4500;
//   - the chains gw-ipsecd fills with address translations are jumped to
//     first in prerouting and postrouting;
//   - the MSS is clamped on the tunnels, both ways.
//
// The inserts put each rule first in its chain, ahead of the NAT rules above.
func ipsecScript(gw *v1alpha1.VPCNetworkGateway) string {
	var sb strings.Builder
	sb.WriteString("# IPsec tunnels: no source NAT to peer networks, IKE accepted, MSS clamp\n")
	if gw.Spec.NAT == nil || gw.Spec.Uplink == nil {
		sb.WriteString("nft add table ip nat\n")
		sb.WriteString("nft add chain ip nat postrouting '{ type nat hook postrouting priority 100; }'\n")
		sb.WriteString("nft add chain ip nat prerouting '{ type nat hook prerouting priority -100; }'\n")
	}
	fmt.Fprintf(&sb, "nft add set ip nat %s %s\n", ipsecPeerSet, ipsecPeerSetSpec)
	fmt.Fprintf(&sb, "nft insert rule ip nat postrouting ip daddr @%s accept\n", ipsecPeerSet)
	if local := egressSNATAddress(gw); local != "" {
		fmt.Fprintf(&sb, "nft insert rule ip nat prerouting iifname %q ip daddr %s udp dport { 500, 4500 } accept\n", uplinkIface(gw), shq(local))
	}
	// gw-ipsecd fills these chains with the address translations; the jumps go
	// in last, so they sit first, ahead of the no-NAT accept and the NAT rules.
	sb.WriteString("nft add chain ip nat ipsec_xlate_pre\n")
	sb.WriteString("nft add chain ip nat ipsec_xlate_post\n")
	sb.WriteString("nft insert rule ip nat prerouting jump ipsec_xlate_pre\n")
	sb.WriteString("nft insert rule ip nat postrouting jump ipsec_xlate_post\n")
	sb.WriteString("nft delete table ip gwipsec 2>/dev/null || true\n")
	sb.WriteString("nft add table ip gwipsec\n")
	sb.WriteString("nft add chain ip gwipsec forward '{ type filter hook forward priority -150; policy accept; }'\n")
	for _, dir := range []string{"oifname", "iifname"} {
		fmt.Fprintf(&sb, "nft add rule ip gwipsec forward %s %q tcp flags syn tcp option maxseg size set rt mtu\n", dir, ipsecIfacePattern)
	}
	sb.WriteString("\n")
	return sb.String()
}

// errIPsecConfigNotOurs marks a Secret of the IPsec config's name that the
// gateway does not control: the router must not mount what it holds.
var errIPsecConfigNotOurs = stderrors.New("the IPsec config is not the gateway's")

// errIPsecUnknown marks a pass that could not tell whether a VPN names the
// gateway, so it cannot tell which pod the gateway needs.
var errIPsecUnknown = stderrors.New("cannot tell whether a site VPN names the gateway")

// ensureIPsecSecret writes the router's IPsec config into the Secret
// <gateway>-ipsec from the provider gateway VPNs that name the gateway, and
// deletes it when none is left. on is true while at least one such VPN, not
// being deleted, names a gateway with an uplink; it decides the router pod
// (addIPsec) and is kept for the desired pod as soon as it is known.
//
// A VPN that fails the gateway checks, conflicts with an older VPN on the
// gateway (vpnrules.ConflictsWith), or does not render with the VPNs before it
// (oldest first), or has a peer network inside the VPC's own address space
// (vpnrules.CheckPeerNetworksAgainstVPC), contributes nothing; a connection
// whose key or certificate is missing or unlabelled is left out. Neither fails the gateway: the VPN's own status
// says why. When a read fails (the uplink network, the VPC's subnets or address prefixes,
// a key Secret), the Secret
// stays as it was and the pass goes on. Only two errors stop the gateway:
// errIPsecUnknown and errIPsecConfigNotOurs. Interface ids are carried over
// from the Secret, so a running tunnel keeps its interface and a removed one's
// id is not given to another peer.
func (r *Reconciler) ensureIPsecSecret(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) (bool, error) {
	logger := ctrl.LoggerFrom(ctx)
	vpns := &v1alpha1.VPCSiteVPNList{}
	if err := r.List(ctx, vpns, client.InNamespace(gw.Namespace)); err != nil {
		return false, fmt.Errorf("%w: list site VPNs: %v", errIPsecUnknown, err)
	}
	var named []v1alpha1.VPCSiteVPN
	for _, v := range vpns.Items {
		if v.Spec.Provider == "gateway" && v.Spec.GatewayRef == gw.Name && v.DeletionTimestamp.IsZero() {
			named = append(named, v)
		}
	}
	sort.Slice(named, func(i, j int) bool { return vpnrules.Older(&named[i], &named[j]) })
	on := gw.Spec.Uplink != nil && len(named) > 0
	r.setIPsec(gw, on)

	key := types.NamespacedName{Namespace: gw.Namespace, Name: ipsecSecretName(gw)}
	existing := &corev1.Secret{}
	err := r.secretReader().Get(ctx, key, existing)
	if err != nil && !errors.IsNotFound(err) {
		return on, fmt.Errorf("get Secret %s: %w", key.Name, err)
	}
	found := err == nil
	ours := found && metav1.IsControlledBy(existing, gw)

	if !on {
		if ours {
			if err := r.Delete(ctx, existing); err != nil && !errors.IsNotFound(err) {
				return false, fmt.Errorf("delete Secret %s: %w", key.Name, err)
			}
		}
		return false, nil
	}
	if found && !ours {
		return true, fmt.Errorf("%w: Secret %s exists and is not controlled by this gateway; delete or rename it", errIPsecConfigNotOurs, key.Name)
	}

	if r.NetworkResolver == nil {
		return true, fmt.Errorf("network resolver not configured")
	}
	rn, err := r.NetworkResolver(ctx, gw.Spec.Uplink.Network, gw.Spec.Uplink.Namespace)
	if err != nil {
		logger.Error(err, "Cannot resolve the uplink network; the IPsec config stays as it was", "network", gw.Spec.Uplink.Network)
		return true, nil
	}
	in := gwipsec.Input{LocalAddress: egressSNATAddress(gw), UplinkGateway: subnetGatewayIP(rn.CIDR), ConfigDir: ipsecConfigDir}
	if ours {
		var prev struct {
			IDs  map[string]int `json:"ids"`
			Next int            `json:"next"`
		}
		if err := json.Unmarshal(existing.Data["ids.json"], &prev); err != nil {
			logger.Error(err, "The IPsec Secret's ids.json does not parse; interface ids start again", "secret", key.Name)
		}
		in.IDs, in.NextID = prev.IDs, prev.Next
	}

	subnets, prefixes, err := r.readVPCRanges(ctx)
	if err != nil {
		logger.Error(err, "Cannot read the VPC's address ranges; the IPsec config stays as it was")
		return true, nil
	}

	var accepted []gwipsec.Conn
	var acceptedVPNs []*v1alpha1.VPCSiteVPN
	for i := range named {
		vpn := &named[i]
		if err := vpnrules.ValidateGateway(vpn, gw, rn.CIDR); err != nil {
			logger.Info("Leaving a site VPN out of the gateway's IPsec config", "vpn", vpn.Name, "reason", err.Error())
			continue
		}
		if err := vpnrules.ConflictsWith(vpn, acceptedVPNs); err != nil {
			logger.Info("Leaving a site VPN out of the gateway's IPsec config", "vpn", vpn.Name, "reason", err.Error())
			continue
		}
		if err := vpnrules.CheckPeerNetworksAgainstVPC(vpn.Spec.Connections, subnets, prefixes); err != nil {
			logger.Info("Leaving a site VPN out of the gateway's IPsec config", "vpn", vpn.Name, "reason", err.Error())
			continue
		}
		conns, err := r.vpnConns(ctx, vpn)
		if err != nil {
			logger.Error(err, "Cannot read a key; the IPsec config stays as it was", "vpn", vpn.Name)
			return true, nil
		}
		trial := in
		trial.Conns = append(append([]gwipsec.Conn(nil), accepted...), conns...)
		if _, err := gwipsec.Render(trial); err != nil {
			logger.Info("Leaving a site VPN out of the gateway's IPsec config", "vpn", vpn.Name, "reason", err.Error())
			continue
		}
		accepted = trial.Conns
		acceptedVPNs = append(acceptedVPNs, vpn)
	}
	in.Conns = accepted
	out, err := gwipsec.Render(in)
	if err != nil {
		return true, fmt.Errorf("render IPsec config: %w", err)
	}
	return true, r.writeIPsecSecret(ctx, gw, key, existing, found, out.Files)
}

// readVPCRanges reads the VPC's subnets and address prefixes, which peer
// networks must stay out of.
func (r *Reconciler) readVPCRanges(ctx context.Context) ([]vpc.Subnet, []vpc.AddressPrefix, error) {
	if r.VPC == nil {
		return nil, nil, fmt.Errorf("VPC client not configured")
	}
	subnets, err := r.VPC.ListSubnets(ctx, r.VPCID)
	if err != nil {
		return nil, nil, fmt.Errorf("list subnets: %w", err)
	}
	prefixes, err := r.VPC.ListVPCAddressPrefixes(ctx, r.VPCID)
	if err != nil {
		return nil, nil, fmt.Errorf("list address prefixes: %w", err)
	}
	return subnets, prefixes, nil
}

// vpnConns are the connections of a VPN as gwipsec renders them. An enabled
// connection whose key or certificate is missing or unlabelled is left out; a
// disabled one needs none. An error means a Secret could not be read.
func (r *Reconciler) vpnConns(ctx context.Context, vpn *v1alpha1.VPCSiteVPN) ([]gwipsec.Conn, error) {
	var out []gwipsec.Conn
	for _, c := range vpn.Spec.Connections {
		enabled := c.Enabled == nil || *c.Enabled
		var cred gwipsec.Credentials
		if c.PSKRef != nil {
			var err error
			if cred.PSK, err = r.readGatewayPSK(ctx, vpn.Namespace, *c.PSKRef); err != nil {
				return nil, err
			}
		}
		if c.CertRef != "" {
			var err error
			if cred.Cert, cred.Key, err = r.readGatewayCert(ctx, vpn.Namespace, c.CertRef); err != nil {
				return nil, err
			}
		}
		if c.PeerCARef != "" {
			var err error
			if cred.CA, err = r.readGatewayCA(ctx, vpn.Namespace, c.PeerCARef); err != nil {
				return nil, err
			}
		}
		isCert := c.PeerID != "" || c.CertRef != "" || c.PeerCARef != ""
		if enabled && ((isCert && (len(cred.Cert) == 0 || len(cred.Key) == 0 || len(cred.CA) == 0)) || (!isCert && cred.PSK == "")) {
			continue
		}
		out = append(out, vpnrules.GatewayConn(vpn, c, enabled, cred))
	}
	return out, nil
}

// readGatewayPSK reads a pre-shared key, or "" when the Secret or key is not
// there or the Secret lacks the opt-in label: the spec names the Secret, and
// without the label it could name any Secret in the namespace.
func (r *Reconciler) readGatewayPSK(ctx context.Context, namespace string, ref v1alpha1.SecretKeyRef) (string, error) {
	s := &corev1.Secret{}
	err := r.secretReader().Get(ctx, types.NamespacedName{Namespace: namespace, Name: ref.Name}, s)
	if errors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get Secret %s: %w", ref.Name, err)
	}
	if s.Labels[annotations.PSKSecretLabel] != "true" {
		return "", nil
	}
	return string(s.Data[ref.Key]), nil
}

// readGatewayCert reads a certificate and its private key (tls.crt, tls.key),
// or nil when the Secret or a key is not there or the Secret lacks the opt-in
// label, for the same reason as readGatewayPSK.
func (r *Reconciler) readGatewayCert(ctx context.Context, namespace, name string) (cert, key []byte, err error) {
	s, err := r.readLabelledSecret(ctx, namespace, name)
	if err != nil || s == nil {
		return nil, nil, err
	}
	return s.Data["tls.crt"], s.Data["tls.key"], nil
}

// readGatewayCA reads the CA that signed the peer's certificate (ca.crt), or
// nil when the Secret or key is not there or the Secret lacks the opt-in label.
func (r *Reconciler) readGatewayCA(ctx context.Context, namespace, name string) ([]byte, error) {
	s, err := r.readLabelledSecret(ctx, namespace, name)
	if err != nil || s == nil {
		return nil, err
	}
	return s.Data["ca.crt"], nil
}

// readLabelledSecret returns the Secret, or nil when it is not there or lacks
// annotations.VPNCertSecretLabel.
func (r *Reconciler) readLabelledSecret(ctx context.Context, namespace, name string) (*corev1.Secret, error) {
	s := &corev1.Secret{}
	err := r.secretReader().Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, s)
	if errors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get Secret %s: %w", name, err)
	}
	if s.Labels[annotations.VPNCertSecretLabel] != "true" {
		return nil, nil
	}
	return s, nil
}

// writeIPsecSecret creates the Secret or updates it when its data changed.
func (r *Reconciler) writeIPsecSecret(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, key types.NamespacedName, existing *corev1.Secret, found bool, files map[string]string) error {
	want := map[string][]byte{}
	for k, v := range files {
		want[k] = []byte(v)
	}
	if !found {
		s := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace,
				Labels: map[string]string{ipsecManagedBy: "networkgateway"}},
			Type: corev1.SecretTypeOpaque,
			Data: want,
		}
		if err := ctrl.SetControllerReference(gw, s, r.Scheme); err != nil {
			return err
		}
		if err := r.Create(ctx, s); err != nil {
			return fmt.Errorf("create Secret %s: %w", key.Name, err)
		}
		return nil
	}
	if bytesMapsEqual(existing.Data, want) && existing.Labels[ipsecManagedBy] == "networkgateway" {
		return nil
	}
	existing.Data = want
	if existing.Labels == nil {
		existing.Labels = map[string]string{}
	}
	existing.Labels[ipsecManagedBy] = "networkgateway"
	if err := r.Update(ctx, existing); err != nil {
		return fmt.Errorf("update Secret %s: %w", key.Name, err)
	}
	return nil
}

func bytesMapsEqual(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		w, ok := b[k]
		if !ok || !bytes.Equal(v, w) {
			return false
		}
	}
	return true
}

// ipsecState holds, per gateway, whether the last pass found a provider
// gateway VPN, so the desired pod carries the IPsec changes.
var ipsecState sync.Map // types.UID → bool

func (r *Reconciler) setIPsec(gw *v1alpha1.VPCNetworkGateway, on bool) {
	ipsecState.Store(gw.UID, on)
}

func (r *Reconciler) ipsecOn(gw *v1alpha1.VPCNetworkGateway) bool {
	v, ok := ipsecState.Load(gw.UID)
	return ok && v.(bool)
}

// gatewayOfVPN wakes the gateway a provider gateway VPN names.
func (r *Reconciler) gatewayOfVPN(_ context.Context, obj client.Object) []reconcile.Request {
	vpn, ok := obj.(*v1alpha1.VPCSiteVPN)
	if !ok || vpn.Spec.Provider != "gateway" || vpn.Spec.GatewayRef == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: vpn.Namespace, Name: vpn.Spec.GatewayRef}}}
}

// ActiveRouterPod returns the gateway's active router pod, or nil when there
// is none that the gateway controls.
func ActiveRouterPod(ctx context.Context, c client.Reader, gw *v1alpha1.VPCNetworkGateway) (*corev1.Pod, error) {
	pod := &corev1.Pod{}
	if err := c.Get(ctx, types.NamespacedName{Name: activeRouterPodName(gw), Namespace: gw.Namespace}, pod); err != nil {
		if errors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	if !metav1.IsControlledBy(pod, gw) {
		return nil, nil
	}
	return pod, nil
}

// PodHasIPsec reports whether a router pod was built with IPsec support (it
// mounts the IPsec Secret). A pod without it is rebuilt once a provider
// gateway VPN names its gateway.
func PodHasIPsec(pod *corev1.Pod) bool {
	for _, v := range pod.Spec.Volumes {
		if v.Name == ipsecVolume {
			return true
		}
	}
	return false
}

// GatewayOfPod names the gateway that controls a router pod, or "".
func GatewayOfPod(pod client.Object) string {
	if ref := metav1.GetControllerOf(pod); ref != nil && ref.Kind == "VPCNetworkGateway" {
		return ref.Name
	}
	return ""
}
