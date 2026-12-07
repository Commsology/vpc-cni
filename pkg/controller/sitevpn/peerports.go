package sitevpn

import (
	"context"
	"fmt"
	"net/netip"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	corev1 "k8s.io/api/core/v1"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const (
	peerPortsClosed = "PeerPortsClosed"
	noVPCRoute      = "NoVPCRoute"
)

// peerPortsOpen says whether the rules let the peer reach UDP 500 (IKE) and
// UDP 4500 (NAT traversal). An inbound rule for UDP, all protocols (the API
// says "all" or "any") or icmp_tcp_udp opens a port its range covers when its
// remote is anything, a CIDR holding the peer, or the peer's own address. A rule whose remote is another security group does
// not count: whether the peer is a member of it cannot be told.
func peerPortsOpen(rules []vpc.SecurityGroupRule, peer netip.Addr) (open500, open4500 bool) {
	for _, r := range rules {
		if r.Direction != "inbound" || !carriesUDP(r.Protocol) || !remoteHolds(r.Remote, peer) {
			continue
		}
		open500 = open500 || portCovered(r, 500)
		open4500 = open4500 || portCovered(r, 4500)
	}
	return open500, open4500
}

// carriesUDP says whether a rule's protocol includes UDP.
func carriesUDP(proto string) bool {
	switch proto {
	case "udp", "all", "any", "icmp_tcp_udp":
		return true
	}
	return false
}

// portCovered says whether the rule covers the port. An all-protocol rule, or
// a rule with no range, covers every port.
func portCovered(r vpc.SecurityGroupRule, port int64) bool {
	if r.Protocol == "all" || r.Protocol == "any" || r.PortMin == nil || r.PortMax == nil {
		return true
	}
	return *r.PortMin <= port && port <= *r.PortMax
}

func remoteHolds(remote vpc.SecurityGroupRuleRemote, peer netip.Addr) bool {
	switch {
	case remote.SecurityGroupID != "":
		return false
	case remote.CIDRBlock != "":
		p, err := netip.ParsePrefix(remote.CIDRBlock)
		return err == nil && p.Contains(peer)
	case remote.Address != "":
		a, err := netip.ParseAddr(remote.Address)
		return err == nil && a == peer
	}
	return true
}

// uplinkVNIID is the VNI the peer's packets arrive on: the active member's
// when the gateway has a standby, else the gateway's own.
func uplinkVNIID(gw *v1alpha1.VPCNetworkGateway) string {
	if gw.Spec.HighAvailability == nil || gw.Status.HighAvailability == nil {
		return gw.Status.UplinkVNIID
	}
	for _, m := range gw.Status.HighAvailability.Members {
		if m.Index == gw.Status.HighAvailability.ActiveMember {
			return m.UplinkVNIID
		}
	}
	return ""
}

// uplinkRules reads the rules of every security group on the gateway's active
// uplink VNI.
func (r *Reconciler) uplinkRules(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) ([]vpc.SecurityGroupRule, error) {
	id := uplinkVNIID(gw)
	if id == "" {
		return nil, fmt.Errorf("the uplink VNI is not known yet")
	}
	vni, err := r.VPC.GetVNI(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read uplink VNI %s: %w", id, err)
	}
	var rules []vpc.SecurityGroupRule
	for _, sg := range vni.SecurityGroupIDs {
		rs, err := r.VPC.ListSecurityGroupRules(ctx, sg)
		if err != nil {
			return nil, fmt.Errorf("read rules of security group %s: %w", sg, err)
		}
		rules = append(rules, rs...)
	}
	return rules, nil
}

// reportPeerPorts sets the PeerPortsClosed condition: True when the uplink's
// security groups keep an enabled connection's peer from UDP 500 or 4500. It
// is a warning only and never changes the phase. A peer given as a host name
// has no address to test and is skipped.
func (r *Reconciler) reportPeerPorts(ctx context.Context, vpn *v1alpha1.VPCSiteVPN, gw *v1alpha1.VPCNetworkGateway) {
	cond := metav1.Condition{Type: peerPortsClosed, ObservedGeneration: vpn.Generation}
	var peers []v1alpha1.VPNConnectionSpec
	for _, c := range vpn.Spec.Connections {
		if _, err := netip.ParseAddr(c.PeerAddress); err == nil && isEnabled(c) {
			peers = append(peers, c)
		}
	}
	var rules []vpc.SecurityGroupRule
	var err error
	if len(peers) > 0 {
		rules, err = r.uplinkRules(ctx, gw)
	}
	cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, "PortsOpen", "the uplink security groups allow UDP 500 and 4500 from every enabled peer"
	if err != nil {
		cond.Status, cond.Reason, cond.Message = metav1.ConditionUnknown, "ReadFailed", "cannot check the uplink security groups: "+err.Error()
	}
	for _, c := range peers {
		if err != nil {
			break
		}
		peer, _ := netip.ParseAddr(c.PeerAddress)
		open500, open4500 := peerPortsOpen(rules, peer)
		var closed []string
		if !open500 {
			closed = append(closed, "500")
		}
		if !open4500 {
			closed = append(closed, "4500")
		}
		if len(closed) > 0 {
			cond.Status, cond.Reason = metav1.ConditionTrue, "PortsClosed"
			cond.Message = fmt.Sprintf("uplink security groups do not allow UDP %s from %s (connection %q)", strings.Join(closed, " and "), peer, c.Name)
			break
		}
	}
	was := meta.FindStatusCondition(vpn.Status.Conditions, peerPortsClosed)
	if cond.Status == metav1.ConditionTrue && (was == nil || was.Status != metav1.ConditionTrue) {
		r.event(vpn, corev1.EventTypeWarning, peerPortsClosed, cond.Message)
	}
	meta.SetStatusCondition(&vpn.Status.Conditions, cond)
}

// reportVPCRoutes sets the NoVPCRoute condition: True with the peer networks of
// enabled connections that no VPC route of the gateway's uplink covers. Return
// traffic for those networks never reaches the gateway. It is a warning only.
func (r *Reconciler) reportVPCRoutes(vpn *v1alpha1.VPCSiteVPN, gw *v1alpha1.VPCNetworkGateway) {
	var routes []netip.Prefix
	if gw.Spec.Uplink != nil {
		for _, rt := range gw.Spec.Uplink.VPCRoutes {
			if p, err := netip.ParsePrefix(rt.Destination); err == nil {
				routes = append(routes, p.Masked())
			}
		}
	}
	var missing []string
	seen := map[string]bool{}
	for _, c := range vpn.Spec.Connections {
		if !isEnabled(c) {
			continue
		}
		for _, cidr := range c.PeerNetworks {
			p, err := netip.ParsePrefix(cidr)
			if err != nil || seen[cidr] || coveredBy(routes, p) {
				continue
			}
			seen[cidr] = true
			missing = append(missing, cidr)
		}
	}
	cond := metav1.Condition{Type: noVPCRoute, ObservedGeneration: vpn.Generation,
		Status: metav1.ConditionFalse, Reason: "RoutesPresent", Message: "a VPC route of the gateway covers every enabled peer network"}
	if len(missing) > 0 {
		cond.Status, cond.Reason, cond.Message = metav1.ConditionTrue, noVPCRoute, noVPCRoute+": "+strings.Join(missing, ", ")
	}
	was := meta.FindStatusCondition(vpn.Status.Conditions, noVPCRoute)
	if cond.Status == metav1.ConditionTrue && (was == nil || was.Status != metav1.ConditionTrue || was.Message != cond.Message) {
		r.event(vpn, corev1.EventTypeWarning, noVPCRoute, cond.Message)
	}
	meta.SetStatusCondition(&vpn.Status.Conditions, cond)
}

// coveredBy says whether one of the routes holds the whole network.
func coveredBy(routes []netip.Prefix, p netip.Prefix) bool {
	for _, rt := range routes {
		if rt.Bits() <= p.Bits() && rt.Contains(p.Addr()) {
			return true
		}
	}
	return false
}
