package networkgateway

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
)

// A high availability gateway has two members. Member 0 is the pod and uplink
// a gateway has always had; member 1 is the standby beside it.
//
// While HA is on, status.highAvailability.members[] is where each member's
// state lives, and the flat status fields (uplinkVNIID, uplinkIP, podName, …)
// mirror the active member. The single-member code paths read and write the
// flat fields, so they run with one member loaded into them (inMember) and the
// result is stored back. Without HA nothing here does anything.

type memberKey struct{}

// withMember marks the work in ctx as belonging to member i.
func withMember(ctx context.Context, i int32) context.Context {
	return context.WithValue(ctx, memberKey{}, i)
}

// memberOf is the member the work in ctx belongs to; 0 when none is marked.
func memberOf(ctx context.Context) int32 {
	i, _ := loadedMember(ctx)
	return i
}

// loadedMember says which member's state sits in the flat status fields, if any.
func loadedMember(ctx context.Context) (int32, bool) {
	i, ok := ctx.Value(memberKey{}).(int32)
	return i, ok
}

// memberPodName is the router pod of member i. Member 0 keeps the name a single
// pod always had, so turning HA on does not touch a running gateway.
//
// Member 1 is "vngb-<name>", not "vng-<name>-1": every gateway's pod starts
// "vng-", so no other gateway can be named into the standby's pod name.
func memberPodName(gw *v1alpha1.VPCNetworkGateway, i int32) string {
	if i == 0 {
		return vngPodName(gw)
	}
	name := fmt.Sprintf("vngb-%s", gw.Name)
	if len(name) > 63 {
		name = name[:63]
	}
	return name
}

// memberCount is how many router pods the gateway runs: two with HA, else one.
func memberCount(gw *v1alpha1.VPCNetworkGateway) int32 {
	if haEnabled(gw) {
		return 2
	}
	return 1
}

// memberRole is the role a member is meant to hold: "active" or "standby".
func memberRole(gw *v1alpha1.VPCNetworkGateway, i int32) string {
	if !haEnabled(gw) {
		return "active"
	}
	if ha := gw.Status.HighAvailability; ha != nil && ha.ActiveMember != i {
		return "standby"
	}
	if gw.Status.HighAvailability == nil && i != gw.Spec.HighAvailability.PreferredMember {
		return "standby"
	}
	return "active"
}

// ensureMembers makes status.highAvailability hold two member entries. A
// gateway that already runs as a single pod keeps running as member 0: its flat
// uplink and pod fields become member 0's, and it stays active. A new gateway
// starts with the preferred member active.
func ensureMembers(gw *v1alpha1.VPCNetworkGateway) {
	if !haEnabled(gw) {
		return
	}
	ha := gw.Status.HighAvailability
	if ha == nil {
		ha = &v1alpha1.GatewayHAStatus{}
		gw.Status.HighAvailability = ha
		if gw.Status.UplinkVNIID != "" || gw.Status.PodName != "" {
			ha.ActiveMember = 0
			ha.Members = []v1alpha1.HAMember{{Index: 0}}
			storeMember(gw, 0)
		} else {
			ha.ActiveMember = gw.Spec.HighAvailability.PreferredMember
		}
	}
	for int32(len(ha.Members)) < 2 {
		ha.Members = append(ha.Members, v1alpha1.HAMember{Index: int32(len(ha.Members))})
	}
	for i := range ha.Members {
		ha.Members[i].Index = int32(i)
		if int32(i) == ha.ActiveMember {
			ha.Members[i].Role = "Active"
		} else if ha.Members[i].Role != "Down" {
			ha.Members[i].Role = "Standby"
		}
	}
}

// storeMember copies the flat uplink fields into member i.
func storeMember(gw *v1alpha1.VPCNetworkGateway, i int32) {
	ha := gw.Status.HighAvailability
	if ha == nil || int(i) >= len(ha.Members) {
		return
	}
	m := &ha.Members[i]
	m.UplinkVNIID, m.UplinkIP, m.UplinkMAC = gw.Status.UplinkVNIID, gw.Status.UplinkIP, gw.Status.UplinkMAC
	m.UplinkAttached, m.UplinkAttachmentID, m.UplinkBMServerID = gw.Status.UplinkAttached, gw.Status.UplinkAttachmentID, gw.Status.UplinkBMServerID
	m.UplinkWorkerID = gw.Status.UplinkWorkerID
	m.RouteVNIID, m.RouteIP, m.RouteMAC = gw.Status.RouteVNIID, gw.Status.RouteIP, gw.Status.RouteMAC
	m.RouteAttached, m.RouteAttachmentID, m.RouteBMServerID = gw.Status.RouteAttached, gw.Status.RouteAttachmentID, gw.Status.RouteBMServerID
	m.RouteWorkerID = gw.Status.RouteWorkerID
	m.PodName, m.PodIP, m.Ready = gw.Status.PodName, gw.Status.PodIP, gw.Status.PodReady
}

// loadMember copies member i's uplink fields into the flat fields.
func loadMember(gw *v1alpha1.VPCNetworkGateway, i int32) {
	ha := gw.Status.HighAvailability
	if ha == nil || int(i) >= len(ha.Members) {
		return
	}
	m := ha.Members[i]
	gw.Status.UplinkVNIID, gw.Status.UplinkIP, gw.Status.UplinkMAC = m.UplinkVNIID, m.UplinkIP, m.UplinkMAC
	gw.Status.UplinkAttached, gw.Status.UplinkAttachmentID, gw.Status.UplinkBMServerID = m.UplinkAttached, m.UplinkAttachmentID, m.UplinkBMServerID
	gw.Status.UplinkWorkerID = m.UplinkWorkerID
	gw.Status.RouteVNIID, gw.Status.RouteIP, gw.Status.RouteMAC = m.RouteVNIID, m.RouteIP, m.RouteMAC
	gw.Status.RouteAttached, gw.Status.RouteAttachmentID, gw.Status.RouteBMServerID = m.RouteAttached, m.RouteAttachmentID, m.RouteBMServerID
	gw.Status.RouteWorkerID = m.RouteWorkerID
	gw.Status.PodName, gw.Status.PodIP, gw.Status.PodReady = m.PodName, m.PodIP, m.Ready
}

// mirrorActive makes the flat status fields describe the active member.
func mirrorActive(gw *v1alpha1.VPCNetworkGateway) {
	ha := gw.Status.HighAvailability
	if ha == nil || int(ha.ActiveMember) >= len(ha.Members) {
		return
	}
	loadMember(gw, ha.ActiveMember)
}

// inMember runs fn with member i's state in the flat status fields and member
// i marked in the context, then stores the result back into member i and puts
// the flat fields back to the active member's. Without member state it just runs fn.
func (r *Reconciler) inMember(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, i int32, fn func(ctx context.Context) error) error {
	if gw.Status.HighAvailability == nil {
		return fn(ctx)
	}
	loadMember(gw, i)
	err := fn(withMember(ctx, i))
	storeMember(gw, i)
	mirrorActive(gw)
	return err
}

// updateStatus writes the gateway's status. With HA on and a member's state
// sitting in the flat fields, it stores that state into the member first and
// writes the active member's mirror, so no half-loaded view ever reaches the API.
func (r *Reconciler) updateStatus(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) error {
	i, loaded := loadedMember(ctx)
	if gw.Status.HighAvailability == nil || !loaded {
		return r.Status().Update(ctx, gw) // the flat fields already mirror the active member
	}
	storeMember(gw, i)
	mirrorActive(gw)
	err := r.Status().Update(ctx, gw)
	loadMember(gw, i)
	return err
}

// memberResourceName is the name a member's VPC and attachment resources are
// derived from: the gateway name for member 0 (so a running gateway keeps its
// names), and the gateway name plus "-m<i>" for the others.
func memberResourceName(gw *v1alpha1.VPCNetworkGateway, i int32) string {
	if i == 0 {
		return gw.Name
	}
	// A slash cannot be in a gateway name, so no gateway is named into this.
	return fmt.Sprintf("%s/m%d", gw.Name, i)
}

// memberAttachmentName is the name of member i's uplink VLAN attachment (RYO).
// Member 1 starts "vngb-", which no gateway's attachment does.
func memberAttachmentName(clusterID, namespace, name string, vlanID int64, i int32) string {
	if i == 0 {
		return uplinkAttachmentName(clusterID, namespace, name, vlanID)
	}
	return network.TruncateVPCName(fmt.Sprintf("vngb-%s-%s-%s-vlan%d", clusterID, namespace, name, vlanID))
}

// memberVNIName is the generated VPC name of member i's uplink VNI.
func (r *Reconciler) memberVNIName(gw *v1alpha1.VPCNetworkGateway, i int32) string {
	return r.vpcName(gw, "ng", memberResourceName(gw, i))
}

// routeVNIName is the generated VPC name of member i's route VNI.
func (r *Reconciler) routeVNIName(gw *v1alpha1.VPCNetworkGateway, i int32) string {
	return r.vpcName(gw, "ng-rvni", memberResourceName(gw, i))
}

// activePodName is the pod that carries traffic: the active member's.
func (r *Reconciler) activePodName(gw *v1alpha1.VPCNetworkGateway) string {
	return activeRouterPodName(gw)
}

// activeRouterPodName is the pod of the active member, or the one pod.
func activeRouterPodName(gw *v1alpha1.VPCNetworkGateway) string {
	if ha := gw.Status.HighAvailability; haEnabled(gw) && ha != nil {
		return memberPodName(gw, ha.ActiveMember)
	}
	return vngPodName(gw)
}

// maxHAGatewayNameLength keeps "vngb-<name>" within the 63 characters of a pod
// name, so the names of two gateways can never be cut to the same member pod.
const maxHAGatewayNameLength = 58

// admitHA refuses high availability while the standby could not be placed: it
// needs a second schedulable worker. A pair that already exists is never
// refused; a lost worker is a failover, not a spec problem.
func (r *Reconciler) admitHA(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) error {
	if ha := gw.Status.HighAvailability; ha != nil && len(ha.Members) == 2 && ha.Members[1].UplinkVNIID != "" {
		return nil
	}
	if len(gw.Name) > maxHAGatewayNameLength {
		return fmt.Errorf("high availability needs a gateway name of at most %d characters (the standby pod is named \"vngb-<name>\" and pod names stop at 63); this name has %d", maxHAGatewayNameLength, len(gw.Name))
	}
	var nodes corev1.NodeList
	if err := r.List(ctx, &nodes); err != nil {
		return fmt.Errorf("list nodes: %w", err)
	}
	workers := 0
	for _, n := range nodes.Items {
		if _, isWorker := n.Labels["node-role.kubernetes.io/worker"]; !isWorker || n.Spec.Unschedulable {
			continue
		}
		for _, c := range n.Status.Conditions {
			if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
				workers++
			}
		}
	}
	if workers < 2 {
		return fmt.Errorf("high availability needs two schedulable workers for the active and the standby; this cluster has %d", workers)
	}
	return nil
}

// reconcileHAUplinks gives each member its own uplink VNI, then manages what the
// gateway has once (floating IP, public range, VPC routes) on the active one.
func (r *Reconciler) reconcileHAUplinks(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) error {
	for i := int32(0); i < memberCount(gw); i++ {
		if err := r.inMember(ctx, gw, i, func(ctx context.Context) error { return r.reconcileUplinkVNI(ctx, gw) }); err != nil {
			return fmt.Errorf("member %d: %w", i, err)
		}
	}
	return r.inMember(ctx, gw, gw.Status.HighAvailability.ActiveMember, func(ctx context.Context) error {
		return r.reconcileUplinkShared(ctx, gw)
	})
}

// reconcileHAMembers makes each member's pod and binds each uplink to its pod's
// node. It returns whether the active member is ready. stop is true when a
// member failed; the status is already written and res says when to retry.
func (r *Reconciler) reconcileHAMembers(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, seen haView) (activeReady bool, res ctrl.Result, stop bool) {
	logger := log.FromContext(ctx)
	for _, i := range memberOrder(gw) {
		if r.rolesMoved(ctx, gw, seen) {
			return false, ctrl.Result{Requeue: true}, true
		}
		var ready bool
		err := r.inMember(ctx, gw, i, func(ctx context.Context) error {
			var perr error
			ready, perr = r.ensurePod(ctx, gw)
			if perr != nil {
				return fmt.Errorf("ensure pod: %w", perr)
			}
			gw.Status.PodName, gw.Status.PodReady = memberPodName(gw, i), ready
			return r.attachUplinkROVS(ctx, gw)
		})
		if err != nil {
			logger.Error(err, "Failed to reconcile gateway member", "member", i)
			reason := "PodFailed"
			after := 30 * time.Second
			if isHalfAttached(err) {
				reason, after = "UplinkHalfAttached", halfAttachedRequeue
			}
			_ = r.setFailedStatus(ctx, gw, reason, fmt.Sprintf("member %d: %v", i, err))
			return false, ctrl.Result{RequeueAfter: after}, true
		}
	}
	ha := gw.Status.HighAvailability
	ha.StandbyReady = ha.Members[1-ha.ActiveMember].Ready
	return ha.Members[ha.ActiveMember].Ready, ctrl.Result{}, false
}

// releaseHA undoes high availability for a gateway whose spec no longer asks
// for it: member 0 stays as the single pod and member 1's pod and uplink VNI go.
// If member 1 is the active one, the role goes back to member 0 first, and only
// when member 0 is healthy. done is false while the work is unfinished.
func (r *Reconciler) releaseHA(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) (done bool, err error) {
	ha := gw.Status.HighAvailability
	if ha == nil {
		return true, nil
	}
	// A failover whose VPC half is unfinished comes first: the floating IP and the
	// routes still point at the other member, whose VNI is about to be deleted.
	if ha.FailoverStage != "" {
		if _, err := r.finishFailover(ctx, gw); err != nil {
			return false, err
		}
		if ha = gw.Status.HighAvailability; ha == nil || ha.FailoverStage != "" {
			return false, nil
		}
	}
	if ha.ActiveMember != 0 {
		if ob := r.observe(ctx, gw, 0); !ob.ok || ob.gone {
			return false, fmt.Errorf("cannot remove high availability: member 1 is active and member 0 is not healthy enough to take over")
		}
		if _, err := r.beginRoleChange(ctx, gw, "Manual", time.Time{}, true); err != nil {
			return false, err
		}
		if ha = gw.Status.HighAvailability; ha.FailoverStage != "" {
			return false, nil // the VPC half is unfinished; the next pass completes it
		}
	}

	standby := int32(1)
	err = r.inMember(ctx, gw, standby, func(ctx context.Context) error {
		pod := &corev1.Pod{}
		if gerr := r.Get(ctx, types.NamespacedName{Namespace: gw.Namespace, Name: memberPodName(gw, standby)}, pod); gerr == nil && metav1.IsControlledBy(pod, gw) {
			if derr := r.Delete(ctx, pod); derr != nil && !apierrors.IsNotFound(derr) {
				return fmt.Errorf("delete the standby pod: %w", derr)
			}
		}
		return r.deleteLoadedUplink(ctx, gw)
	})
	if err != nil {
		return false, err
	}
	gw.Status.HighAvailability = nil
	if err := r.Status().Update(ctx, gw); err != nil {
		return false, fmt.Errorf("record that high availability is off: %w", err)
	}
	r.forgetGateway(gw)
	return true, nil
}

// deleteLoadedUplink detaches and deletes the member's route VNI and then its
// uplink VNI, those in the flat status fields, by their recorded IDs, and
// clears those fields.
func (r *Reconciler) deleteLoadedUplink(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) error {
	if err := r.deleteLoadedRouteVNI(ctx, gw); err != nil {
		return err
	}
	return r.deleteLoadedVNI(ctx, gw, r.uplinkSlot(gw))
}

// deleteLoadedVNI detaches and deletes the VNI in slot s by its recorded ID and
// clears the slot's status fields.
func (r *Reconciler) deleteLoadedVNI(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, s vniSlot) error {
	id := *s.id
	if id == "" {
		return nil
	}
	worker := *s.workerID
	if err := r.detachVNI(ctx, gw, s); err != nil {
		return err
	}
	if err := r.VPC.DeleteVNI(ctx, id); err != nil && !isVPCNotFound(err) {
		if isVNIInUseError(err) {
			if derr := r.clearStrayBinding(ctx, id, worker); derr != nil {
				return derr
			}
			return &halfAttachedError{vniID: id, err: err}
		}
		return fmt.Errorf("DeleteVNI(%s): %w", id, err)
	}
	clearSlot(s)
	return nil
}

// deleteMemberUplinks removes every member's uplink VNI by its recorded ID, the
// standby first. The finalizer stays until all of them are gone.
func (r *Reconciler) deleteMemberUplinks(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) error {
	ha := gw.Status.HighAvailability
	if ha == nil {
		return nil
	}
	for _, i := range []int32{1 - ha.ActiveMember, ha.ActiveMember} {
		if err := r.inMember(ctx, gw, i, func(ctx context.Context) error { return r.deleteLoadedUplink(ctx, gw) }); err != nil {
			return fmt.Errorf("member %d: %w", i, err)
		}
	}
	return nil
}

// memberOrder is the order the members are reconciled in: the standby before
// the active, so a pod that must be rebuilt is rebuilt while the active serves.
func memberOrder(gw *v1alpha1.VPCNetworkGateway) []int32 {
	ha := gw.Status.HighAvailability
	if memberCount(gw) != 2 || ha == nil || len(ha.Members) != 2 {
		order := make([]int32, memberCount(gw))
		for i := range order {
			order[i] = int32(i)
		}
		return order
	}
	return []int32{1 - ha.ActiveMember, ha.ActiveMember}
}

// mayRecreate says whether member's pod, which differs from the desired spec,
// may be deleted now. A single pod always may. A high availability member may
// only while the other member is ready, never during a failover, and the active
// one not at all: the role is first moved to the standby, which is by then
// current, and the old active is rebuilt as the standby.
func (r *Reconciler) mayRecreate(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, member int32) bool {
	ha := gw.Status.HighAvailability
	if !haEnabled(gw) || ha == nil || len(ha.Members) != 2 {
		return true
	}
	if ha.FailoverStage != "" || !ha.Members[1-member].Ready {
		return false
	}
	if member == ha.ActiveMember {
		r.requestRollingSwitch(ctx, gw)
		return false
	}
	return true
}

// haView is which member was active, and at which epoch, when a pass read the
// gateway.
type haView struct {
	active int32
	epoch  int64
}

// viewOf is the view of the gateway a pass is working from.
func viewOf(gw *v1alpha1.VPCNetworkGateway) haView {
	if ha := gw.Status.HighAvailability; ha != nil {
		return haView{active: ha.ActiveMember, epoch: ha.Epoch}
	}
	return haView{}
}

// rolesMoved says whether the heartbeat has changed the active member since the
// pass took seen. A pass that decides what to create or delete from a view whose
// roles have moved would build the wrong pod, so it must stop, write nothing and
// run again. The read is from the cache; if it cannot be made, the pass goes on.
func (r *Reconciler) rolesMoved(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, seen haView) bool {
	fresh := &v1alpha1.VPCNetworkGateway{}
	if err := r.Get(ctx, client.ObjectKeyFromObject(gw), fresh); err != nil || fresh.Status.HighAvailability == nil {
		return false
	}
	if now := viewOf(fresh); now != seen {
		log.FromContext(ctx).Info("The active member changed during this pass; stopping to run again",
			"seenActive", seen.active, "seenEpoch", seen.epoch, "active", now.active, "epoch", now.epoch)
		return true
	}
	return false
}

// requestRollingSwitch asks the heartbeat for a planned switch to the standby.
func (r *Reconciler) requestRollingSwitch(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) {
	if _, asked := gw.Annotations[switchoverAnnotation]; asked {
		return
	}
	patch := client.MergeFrom(gw.DeepCopy())
	if gw.Annotations == nil {
		gw.Annotations = map[string]string{}
	}
	gw.Annotations[switchoverAnnotation] = rollingUpdateRequest
	if err := r.Patch(ctx, gw, patch); err != nil {
		log.FromContext(ctx).Info("Could not ask for the switch that precedes a rebuild", "error", err.Error())
	}
}
