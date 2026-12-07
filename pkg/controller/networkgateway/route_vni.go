package networkgateway

import (
	"context"
	"fmt"
	"strings"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
)

// A member with spec.uplink.vpcRoutes has two VNIs in the uplink subnet: the
// uplink VNI (infrastructure NAT off, holds the floating IP and the public
// range) and the route VNI (NAT on, IP spoofing on, carries the traffic the VPC
// routes to the gateway). Both follow the same lifecycle, so the code that
// creates, attaches and removes a VNI works on a vniSlot: pointers to the
// status fields that hold one of the two.

// vniSlot points at the flat status fields of one VNI of the loaded member.
type vniSlot struct {
	kind                                            string // "uplink" or "route", for logs and errors
	id, mac, ip, attachmentID, bmServerID, workerID *string
	attached                                        *bool
	// attachmentName is the name of the RYO VLAN attachment for the VNI.
	attachmentName func(clusterID, namespace, name string, vlanID int64) string
	// ownsAttachment reports whether an attachment name is the VNI's own, for
	// the teardown scan used when its attachment identity was not recorded.
	ownsAttachment func(attName string) bool
}

// uplinkSlot is the uplink VNI of the member loaded in the flat status fields.
func (r *Reconciler) uplinkSlot(gw *v1alpha1.VPCNetworkGateway) vniSlot {
	st := &gw.Status
	return vniSlot{
		kind: "uplink", id: &st.UplinkVNIID, mac: &st.UplinkMAC, ip: &st.UplinkIP,
		attachmentID: &st.UplinkAttachmentID, bmServerID: &st.UplinkBMServerID, workerID: &st.UplinkWorkerID,
		attached: &st.UplinkAttached,
		attachmentName: func(clusterID, namespace, name string, vlanID int64) string {
			return uplinkAttachmentName(clusterID, namespace, name, vlanID)
		},
		ownsAttachment: func(attName string) bool {
			return matchesUplinkAttachmentName(attName, r.ClusterID, gw.Namespace, gw.Name)
		},
	}
}

// routeSlot is the route VNI of member i, loaded in the flat status fields.
func (r *Reconciler) routeSlot(gw *v1alpha1.VPCNetworkGateway, i int32) vniSlot {
	st := &gw.Status
	return vniSlot{
		kind: "route", id: &st.RouteVNIID, mac: &st.RouteMAC, ip: &st.RouteIP,
		attachmentID: &st.RouteAttachmentID, bmServerID: &st.RouteBMServerID, workerID: &st.RouteWorkerID,
		attached: &st.RouteAttached,
		attachmentName: func(clusterID, namespace, name string, vlanID int64) string {
			return routeAttachmentName(clusterID, namespace, name, vlanID, i)
		},
		ownsAttachment: func(attName string) bool {
			return matchesRouteAttachmentName(attName, r.ClusterID, gw.Namespace, gw.Name, i)
		},
	}
}

// routeAttachmentName is the name of member i's route VLAN attachment (RYO). It
// starts "vngr-" (member 0) or "vngbr-" (member 1), which no uplink attachment
// name does.
func routeAttachmentName(clusterID, namespace, name string, vlanID int64, i int32) string {
	prefix := "vngr"
	if i != 0 {
		prefix = "vngbr"
	}
	return network.TruncateVPCName(fmt.Sprintf("%s-%s-%s-%s-vlan%d", prefix, clusterID, namespace, name, vlanID))
}

// matchesRouteAttachmentName reports whether attName is member i's route
// attachment name for any VLAN. The VLAN suffix must be all digits, so another
// gateway whose name merely starts with this one's is never matched.
func matchesRouteAttachmentName(attName, clusterID, namespace, name string, i int32) bool {
	prefix := "vngr"
	if i != 0 {
		prefix = "vngbr"
	}
	rest, ok := strings.CutPrefix(attName, fmt.Sprintf("%s-%s-%s-%s-vlan", prefix, clusterID, namespace, name))
	return ok && rest != "" && isAllDigits(rest)
}

// reconcileRouteVNI gives the loaded member its route VNI when the gateway has
// VPC routes, and removes it when it has none. A route VNI that no longer exists
// in the VPC is dropped from status and built again.
func (r *Reconciler) reconcileRouteVNI(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	if len(vng.Spec.Uplink.VPCRoutes) == 0 {
		// The routes deliver to this VNI, so they go first: the VPC could hold
		// the VNI back while a route still names its address.
		if err := r.releaseStaleRoutes(ctx, vng, nil); err != nil {
			return err
		}
		vng.Status.VPCRouteIDs = nil
		return r.deleteLoadedRouteVNI(ctx, vng)
	}
	i := memberOf(ctx)
	s := r.routeSlot(vng, i)
	if *s.id != "" {
		// Only a VNI the VPC says is gone is rebuilt. Any other read error
		// keeps the recorded one, as for the uplink VNI: a VPC API hiccup must
		// not stop a working gateway.
		if _, err := r.VPC.GetVNI(ctx, *s.id); err != nil && isVPCNotFound(err) {
			if err := r.detachVNI(ctx, vng, s); err != nil {
				return err
			}
			clearSlot(s)
		}
	}
	// NAT and spoofing both on: the VPC then accepts the VM addresses the
	// router forwards, which it drops on the uplink VNI.
	return r.provisionVNI(ctx, vng, s, r.routeVNIName(vng, i), true, true)
}

// deleteLoadedRouteVNI detaches and deletes the route VNI in the flat status
// fields, if there is one.
func (r *Reconciler) deleteLoadedRouteVNI(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	return r.deleteLoadedVNI(ctx, vng, r.routeSlot(vng, memberOf(ctx)))
}

// clearSlot forgets the VNI in slot s.
func clearSlot(s vniSlot) {
	*s.id, *s.mac, *s.ip = "", "", ""
	*s.attached, *s.attachmentID, *s.bmServerID, *s.workerID = false, "", "", ""
}

// privateRanges are the destinations the route VNI carries: traffic from the
// gateway's networks to private addresses leaves with the VM's own address.
var privateRanges = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"}

// hasRouteVNI reports whether the loaded member's route VNI is ready for the
// pod: the gateway has VPC routes and the VNI has its MAC and a real address.
// Until then the pod is built, and behaves, as it does without one.
func hasRouteVNI(gw *v1alpha1.VPCNetworkGateway) bool {
	st := gw.Status
	return gw.Spec.Uplink != nil && len(gw.Spec.Uplink.VPCRoutes) > 0 &&
		st.RouteMAC != "" && st.RouteIP != "" && st.RouteIP != "0.0.0.0"
}

// routeIface is the pod's route VNI interface, or "" without one. Multus names
// attachments net1, net2, ... in order: the uplink, the workload networks, and
// the route VNI last, so no other interface changes its name.
func routeIface(gw *v1alpha1.VPCNetworkGateway) string {
	if !hasRouteVNI(gw) {
		return ""
	}
	return fmt.Sprintf("net%d", len(gw.Spec.Networks)+2)
}

// vpcRouteNextHop is the address the gateway's VPC routes (uplink.vpcRoutes)
// deliver to: the active member's route VNI, or its uplink address for a
// gateway with no route VNI. Empty means the route VNI's address is not known
// yet and the routes must wait. The public address range route is not one of
// these: it stays on the uplink VNI (activeUplink).
func vpcRouteNextHop(gw *v1alpha1.VPCNetworkGateway) string {
	if gw.Spec.Uplink == nil || len(gw.Spec.Uplink.VPCRoutes) == 0 || gw.Status.RouteVNIID == "" {
		return activeUplink(gw)
	}
	return activeRouteIP(gw)
}
