package networkgateway

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	operatormetrics "github.com/IBM/rovs-vpc-cni-lite/pkg/metrics"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// bringBackMember0 stands in for the member loop: after a failover it makes
// member 0's pod again, healthy, as the new standby.
func (g *haFailoverRig) bringBackMember0(t *testing.T) {
	t.Helper()
	yes := true
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "vng-gw", Namespace: "ns",
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "vpc.rovs.ibm.com/v1alpha1", Kind: "VPCNetworkGateway", Name: "gw", UID: "uid-gw", Controller: &yes}}},
		Spec: corev1.PodSpec{NodeName: "node-a"}, Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: ipA}}
	if err := g.cl.Create(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	delete(g.members.health, ipA)
	g.members.roles[ipA] = roleCall{ipA, "standby", g.status(t).Status.HighAvailability.Epoch}
	gw := g.status(t)
	gw.Status.HighAvailability.Members[0].PodIP, gw.Status.HighAvailability.Members[0].Ready = ipA, true
	if err := g.cl.Status().Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
}

func (g *haFailoverRig) annotate(t *testing.T, key, val string) {
	t.Helper()
	gw := g.status(t)
	if gw.Annotations == nil {
		gw.Annotations = map[string]string{}
	}
	gw.Annotations[key] = val
	if err := g.cl.Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
}

func TestHA_SwitchoverAnnotationMovesActiveAndClearsIt(t *testing.T) {
	rig := newFailoverRig(t)
	rig.annotate(t, switchoverAnnotation, "1")
	rig.beat(t)
	gw := rig.status(t)
	ha := gw.Status.HighAvailability
	if ha.ActiveMember != 1 || ha.Epoch != 1 || ha.LastFailoverReason != "Manual" || ha.FailoverStage != "" {
		t.Errorf("a planned switch makes member 1 active at epoch 1 for Manual: %+v", ha)
	}
	if _, still := gw.Annotations[switchoverAnnotation]; still {
		t.Error("the request is cleared once taken")
	}
	if len(rig.deletes) != 0 {
		t.Errorf("a planned switch keeps both pods, deleted %v", rig.deletes)
	}
	if got := rig.members.roles[ipA]; got.Role != "standby" || got.Epoch != 1 {
		t.Errorf("the old active is demoted at the new epoch, got %+v", got)
	}
	if got := rig.members.roles[ipB]; got.Role != "active" || got.Epoch != 1 {
		t.Errorf("the standby is promoted, got %+v", got)
	}
	if len(rig.fipTo) != 1 || rig.fipTo[0] != "vni-b" {
		t.Errorf("the floating IP follows, got %v", rig.fipTo)
	}
	if ha.Members[0].Role != "Standby" {
		t.Errorf("the old active becomes the standby, not Down: %+v", ha.Members[0])
	}
}

func TestHA_SwitchoverWithoutAReadyStandbyIsRefusedAndCleared(t *testing.T) {
	rig := newFailoverRig(t)
	rig.members.health[ipB] = fmt.Errorf("down")
	rig.annotate(t, switchoverAnnotation, "1")
	rig.beat(t)
	gw := rig.status(t)
	if gw.Status.HighAvailability.ActiveMember != 0 || gw.Status.HighAvailability.Epoch != 0 {
		t.Errorf("nothing moves without a ready standby: %+v", gw.Status.HighAvailability)
	}
	if _, still := gw.Annotations[switchoverAnnotation]; still {
		t.Error("a refused request is cleared too, or it would fire later")
	}
	var msg string
	for _, c := range gw.Status.Conditions {
		if c.Type == degradedType {
			msg = c.Message
		}
	}
	if !strings.Contains(msg, "switchover refused") {
		t.Errorf("status says why, got %q", msg)
	}
}

func failedOver(t *testing.T, failback string) *haFailoverRig {
	t.Helper()
	rig := newFailoverRig(t)
	gw := rig.status(t)
	gw.Spec.HighAvailability.Failback = failback
	if err := rig.cl.Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	rig.members.health[ipA] = fmt.Errorf("down")
	rig.beats(t, 3) // member 1 active
	rig.bringBackMember0(t)
	return rig
}

func TestHA_FailbackAutoSwitchesBackOnceAfterFiveHealthyMinutes(t *testing.T) {
	rig := failedOver(t, "Auto")
	clock := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	rig.r.Now = func() time.Time { return clock }
	rig.beat(t)
	clock = clock.Add(4*time.Minute + 50*time.Second)
	rig.beat(t)
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 1 {
		t.Fatalf("under five minutes of health nothing moves, active = %d", got)
	}
	clock = clock.Add(20 * time.Second)
	rig.beat(t)
	ha := rig.status(t).Status.HighAvailability
	if ha.ActiveMember != 0 || ha.Epoch != 2 || ha.LastFailoverReason != "Failback" {
		t.Errorf("after five healthy minutes it goes back once: %+v", ha)
	}
	rig.beats(t, 3)
	if rig.status(t).Status.HighAvailability.Epoch != 2 {
		t.Error("it goes back once, not again")
	}
}

func TestHA_FailbackAutoRestartsTheWindowWhenThePreferredMemberStumbles(t *testing.T) {
	rig := failedOver(t, "Auto")
	clock := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	rig.r.Now = func() time.Time { return clock }
	rig.beat(t)
	clock = clock.Add(4 * time.Minute)
	rig.members.health[ipA] = fmt.Errorf("blip")
	rig.beat(t)
	delete(rig.members.health, ipA)
	clock = clock.Add(2 * time.Minute) // six minutes since the first beat, but only two since the blip
	rig.beat(t)
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 1 {
		t.Errorf("a blip restarts the five minutes, active = %d", got)
	}
}

func TestHA_FailbackManualStaysOnNewActive(t *testing.T) {
	rig := failedOver(t, "Manual")
	clock := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	rig.r.Now = func() time.Time { return clock }
	for i := 0; i < 5; i++ {
		rig.beat(t)
		clock = clock.Add(10 * time.Minute)
	}
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 1 {
		t.Errorf("Manual failback never moves by itself, active = %d", got)
	}
}

func (g *haFailoverRig) clearSharedVPCState(t *testing.T) {
	t.Helper()
	gw := g.status(t)
	gw.Status.FloatingIPID, gw.Status.FloatingIP, gw.Status.VPCRouteIDs, gw.Status.IngressRoutingTableID = "", "", nil, ""
	if err := g.cl.Status().Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
}

func TestHA_RemovingHAKeepsActiveAndDeletesStandbyVNI(t *testing.T) {
	rig := newFailoverRig(t)
	rig.clearSharedVPCState(t)
	var deleted []string
	rig.vpc.DeleteVNIFn = func(_ context.Context, id string) error { deleted = append(deleted, id); return nil }
	gw := rig.status(t)
	gw.Spec.HighAvailability = nil
	done, err := rig.r.releaseHA(context.Background(), gw)
	if err != nil || !done {
		t.Fatalf("releaseHA: done %v err %v", done, err)
	}
	if len(deleted) != 1 || deleted[0] != "vni-b" {
		t.Errorf("only the standby's VNI goes, by its recorded ID: %v", deleted)
	}
	got := rig.status(t)
	if got.Status.HighAvailability != nil || got.Status.UplinkVNIID != "vni-a" {
		t.Errorf("the active member stays as the single pod: HA %+v flat vni %q", got.Status.HighAvailability, got.Status.UplinkVNIID)
	}
	var left corev1.Pod
	if err := rig.cl.Get(context.Background(), types.NamespacedName{Name: "vngb-gw", Namespace: "ns"}, &left); err == nil {
		t.Error("the standby's pod is deleted")
	}
	var active corev1.Pod
	if err := rig.cl.Get(context.Background(), types.NamespacedName{Name: "vng-gw", Namespace: "ns"}, &active); err != nil {
		t.Errorf("the active pod stays: %v", err)
	}
}

func TestHA_RemovingHAWhileStandbyIsActiveSwitchesFirst(t *testing.T) {
	rig := newFailoverRig(t)
	rig.members.health[ipA] = fmt.Errorf("down")
	rig.beats(t, 3) // member 1 active
	rig.bringBackMember0(t)
	rig.clearSharedVPCState(t)
	var deleted []string
	rig.vpc.DeleteVNIFn = func(_ context.Context, id string) error { deleted = append(deleted, id); return nil }
	gw := rig.status(t)
	gw.Spec.HighAvailability = nil
	done, err := rig.r.releaseHA(context.Background(), gw)
	if err != nil || !done {
		t.Fatalf("releaseHA: done %v err %v", done, err)
	}
	if got := rig.members.roles[ipA]; got.Role != "active" {
		t.Errorf("member 0 is made active before member 1 is removed: %+v", got)
	}
	if len(deleted) != 1 || deleted[0] != "vni-b" {
		t.Errorf("then the former active's VNI goes: %v", deleted)
	}
	if got := rig.status(t).Status.UplinkVNIID; got != "vni-a" {
		t.Errorf("the gateway ends as member 0, flat vni = %q", got)
	}
}

func TestHA_RemovingHARefusesWhenMember0CannotTakeOver(t *testing.T) {
	rig := newFailoverRig(t)
	rig.members.health[ipA] = fmt.Errorf("down")
	rig.beats(t, 3) // member 1 active; member 0's pod is gone
	rig.clearSharedVPCState(t)
	rig.vpc.DeleteVNIFn = func(context.Context, string) error {
		t.Error("nothing is deleted while the only healthy member is the one to be removed")
		return nil
	}
	gw := rig.status(t)
	gw.Spec.HighAvailability = nil
	done, err := rig.r.releaseHA(context.Background(), gw)
	if err == nil || done {
		t.Errorf("want a refusal, done %v err %v", done, err)
	}
}

func TestHA_DeleteRemovesBothVNIsByID(t *testing.T) {
	rig := newFailoverRig(t)
	rig.clearSharedVPCState(t)
	var deleted []string
	rig.vpc.DeleteVNIFn = func(_ context.Context, id string) error { deleted = append(deleted, id); return nil }
	gw := rig.status(t)
	gw.Finalizers = []string{"vpc.rovs.ibm.com/networkgateway-cleanup"}
	if err := rig.cl.Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if err := rig.cl.Delete(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.r.Reconcile(context.Background(), reqOf("gw", "ns")); err != nil {
		t.Fatal(err)
	}
	sort.Strings(deleted)
	if len(deleted) != 2 || deleted[0] != "vni-a" || deleted[1] != "vni-b" {
		t.Errorf("both uplink VNIs are deleted by their recorded IDs: %v", deleted)
	}
	var after v1alpha1.VPCNetworkGateway
	if err := rig.cl.Get(context.Background(), types.NamespacedName{Name: "gw", Namespace: "ns"}, &after); err == nil && len(after.Finalizers) != 0 {
		t.Errorf("the finalizer goes once both VNIs are gone: %v", after.Finalizers)
	}
}

func TestHA_DeleteKeepsTheFinalizerWhileAMemberVNIRemains(t *testing.T) {
	rig := newFailoverRig(t)
	rig.clearSharedVPCState(t)
	rig.vpc.DeleteVNIFn = func(_ context.Context, id string) error {
		if id == "vni-b" {
			return fmt.Errorf("VPC API unavailable")
		}
		return nil
	}
	gw := rig.status(t)
	gw.Finalizers = []string{"vpc.rovs.ibm.com/networkgateway-cleanup"}
	if err := rig.cl.Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if err := rig.cl.Delete(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	_, _ = rig.r.Reconcile(context.Background(), reqOf("gw", "ns"))
	var after v1alpha1.VPCNetworkGateway
	if err := rig.cl.Get(context.Background(), types.NamespacedName{Name: "gw", Namespace: "ns"}, &after); err != nil || len(after.Finalizers) == 0 {
		t.Errorf("a VNI is still there, so the finalizer stays: %v %v", err, after.Finalizers)
	}
}

func eventsOf(r *record.FakeRecorder) []string {
	var out []string
	for {
		select {
		case e := <-r.Events:
			out = append(out, e)
		default:
			return out
		}
	}
}

func TestHA_FailoverEmitsWarningEventAndCountsReason(t *testing.T) {
	rig := newFailoverRig(t)
	rec := record.NewFakeRecorder(50)
	rig.r.Recorder = rec
	before := testutil.ToFloat64(operatormetrics.HAFailoverTotal.WithLabelValues("ProbeFailed"))
	rig.members.health[ipA] = fmt.Errorf("down")
	rig.beats(t, 3)
	events := strings.Join(eventsOf(rec), "\n")
	if !strings.Contains(events, "Warning Failover") {
		t.Errorf("an unplanned failover is a Warning event, got:\n%s", events)
	}
	if got := testutil.ToFloat64(operatormetrics.HAFailoverTotal.WithLabelValues("ProbeFailed")) - before; got != 1 {
		t.Errorf("vng_ha_failover_total{reason=ProbeFailed} rose by %v, want 1", got)
	}
}

func TestHA_PlannedSwitchEmitsANormalEvent(t *testing.T) {
	rig := newFailoverRig(t)
	rec := record.NewFakeRecorder(50)
	rig.r.Recorder = rec
	rig.annotate(t, switchoverAnnotation, "1")
	rig.beat(t)
	events := strings.Join(eventsOf(rec), "\n")
	if !strings.Contains(events, "Normal SwitchoverCompleted") || strings.Contains(events, "Warning Failover") {
		t.Errorf("a planned switch is a Normal SwitchoverCompleted event, got:\n%s", events)
	}
}

func TestHA_StandbyLostEventWhenTheStandbyGoesAndStandbyReadyWhenItReturns(t *testing.T) {
	rig := newFailoverRig(t)
	rec := record.NewFakeRecorder(50)
	rig.r.Recorder = rec
	rig.beat(t)
	if ev := strings.Join(eventsOf(rec), "\n"); strings.Contains(ev, "StandbyLost") {
		t.Errorf("a healthy pair says nothing: %s", ev)
	}
	rig.members.health[ipB] = fmt.Errorf("down")
	rig.beat(t)
	if ev := strings.Join(eventsOf(rec), "\n"); !strings.Contains(ev, "Warning StandbyLost") {
		t.Errorf("losing the standby is a Warning StandbyLost event, got: %s", ev)
	}
	gw := rig.status(t)
	if gw.Status.HighAvailability.StandbyReady || gw.Status.Phase != "Ready" {
		t.Errorf("the gateway stays Ready on the active member, standbyReady false: phase %q %+v", gw.Status.Phase, gw.Status.HighAvailability)
	}
	if got := testutil.ToFloat64(operatormetrics.HAStandbyReady.WithLabelValues("ns", "gw")); got != 0 {
		t.Errorf("vng_ha_standby_ready = %v, want 0", got)
	}
	delete(rig.members.health, ipB)
	rig.beat(t)
	if ev := strings.Join(eventsOf(rec), "\n"); !strings.Contains(ev, "Normal StandbyReady") {
		t.Errorf("the standby coming back is a Normal StandbyReady event, got: %s", ev)
	}
	if got := testutil.ToFloat64(operatormetrics.HAStandbyReady.WithLabelValues("ns", "gw")); got != 1 {
		t.Errorf("vng_ha_standby_ready = %v, want 1", got)
	}
}

// Removing spec.highAvailability while a failover's VPC half is unfinished used to
// delete the other member's VNI and clear the HA status, leaving the routes with a
// next hop that no longer exists and nothing left to repair them (review of the HA branch).
func TestHA_RemovingHAFinishesAnUnfinishedFailoverFirst(t *testing.T) {
	rig := newFailoverRig(t)
	// A failover back to member 0 whose route move has not happened yet: the route
	// still points at member 1's address.
	gw := rig.status(t)
	gw.Status.HighAvailability.FailoverStage = "VPC"
	gw.Status.HighAvailability.Epoch = 2
	if err := rig.cl.Status().Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	rig.vpc.ListRoutesFn = func(_ context.Context, _, rt string) ([]vpc.Route, error) {
		if rt == "rt-ingress" {
			return nil, nil
		}
		return []vpc.Route{{ID: "route-1", NextHop: "10.240.2.5"}}, nil // still member 1's address
	}
	routeErr := fmt.Errorf("vpc api unavailable")
	rig.vpc.UpdateRouteFn = func(context.Context, string, string, string, vpc.UpdateRouteOptions) (*vpc.Route, error) {
		return nil, routeErr
	}
	var deleted []string
	rig.vpc.DeleteVNIFn = func(_ context.Context, id string) error { deleted = append(deleted, id); return nil }

	gw = rig.status(t)
	gw.Spec.HighAvailability = nil
	done, _ := rig.r.releaseHA(context.Background(), gw)
	if done || len(deleted) != 0 {
		t.Fatalf("with the VPC half unfinished nothing may be released: done %v, deleted VNIs %v", done, deleted)
	}
	if rig.status(t).Status.HighAvailability == nil {
		t.Fatal("the HA status must stay until the failover is finished")
	}

	routeErr = nil
	rig.vpc.UpdateRouteFn = func(_ context.Context, _, _, id string, o vpc.UpdateRouteOptions) (*vpc.Route, error) {
		return &vpc.Route{ID: id, NextHop: o.NextHopIP}, nil
	}
	gw = rig.status(t)
	gw.Spec.HighAvailability = nil
	if done, err := rig.r.releaseHA(context.Background(), gw); err != nil || !done {
		t.Fatalf("once the route has moved the release completes: done %v err %v", done, err)
	}
	if len(deleted) != 1 || deleted[0] != "vni-b" {
		t.Errorf("then the standby's VNI goes: %v", deleted)
	}
}
