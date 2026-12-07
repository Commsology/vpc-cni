package networkgateway

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
)

func (g *haFailoverRig) nodeNotReady(t *testing.T, name string) {
	t.Helper()
	n := &corev1.Node{}
	if err := g.cl.Get(context.Background(), types.NamespacedName{Name: name}, n); err != nil {
		t.Fatal(err)
	}
	n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionUnknown}}
	if err := g.cl.Status().Update(context.Background(), n); err != nil {
		t.Fatal(err)
	}
}

func (g *haFailoverRig) podExists(t *testing.T, name string) bool {
	t.Helper()
	err := g.cl.Get(context.Background(), types.NamespacedName{Name: name, Namespace: "ns"}, &corev1.Pod{})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	return err == nil
}

func TestLostStandby_OnNotReadyNodeIsForceDeleted(t *testing.T) {
	rig := newFailoverRig(t)
	rig.nodeNotReady(t, "node-b")
	rig.beat(t)
	if rig.podExists(t, "vngb-gw") {
		t.Errorf("the standby pod on a lost node is deleted; deletes %v", rig.deletes)
	}
	if len(rig.deletes) != 1 || rig.deletes[0] != "vngb-gw!0" {
		t.Errorf("one delete of the standby with grace period 0, got %v", rig.deletes)
	}
	if !rig.podExists(t, "vng-gw") {
		t.Errorf("the active pod is untouched")
	}
}

func TestLostStandby_ActiveOnNotReadyNodeIsNotDeletedByThisPath(t *testing.T) {
	rig := newFailoverRig(t)
	rig.nodeNotReady(t, "node-a")
	rig.members.health[ipB] = errors.New("down") // no standby to fail over to, so no failover
	rig.beats(t, 2)
	if len(rig.deletes) != 0 || !rig.podExists(t, "vng-gw") {
		t.Errorf("the active is never force-deleted here: deletes %v", rig.deletes)
	}
}

func TestLostStandby_OnReadyNodeIsUntouched(t *testing.T) {
	rig := newFailoverRig(t)
	rig.beats(t, 3)
	if len(rig.deletes) != 0 {
		t.Errorf("no deletes, got %v", rig.deletes)
	}
}

func TestLostStandby_NotControlledByTheGatewayIsUntouched(t *testing.T) {
	rig := newFailoverRig(t)
	rig.nodeNotReady(t, "node-b")
	p := &corev1.Pod{}
	if err := rig.cl.Get(context.Background(), types.NamespacedName{Name: "vngb-gw", Namespace: "ns"}, p); err != nil {
		t.Fatal(err)
	}
	p.OwnerReferences = nil
	if err := rig.cl.Update(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	rig.beat(t)
	if len(rig.deletes) != 0 || !rig.podExists(t, "vngb-gw") {
		t.Errorf("a pod the gateway does not control is left alone: %v", rig.deletes)
	}
}

func TestLostStandby_DetectOnlyReplicaDoesNotDelete(t *testing.T) {
	rig := newFailoverRig(t)
	rig.r.DetectOnly = true
	rig.nodeNotReady(t, "node-b")
	rig.beats(t, 3)
	if len(rig.deletes) != 0 || !rig.podExists(t, "vngb-gw") {
		t.Errorf("a detect-only replica never writes: %v", rig.deletes)
	}
}
