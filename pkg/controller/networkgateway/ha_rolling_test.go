package networkgateway

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// readyPods makes every pod of the rig run with a ready gateway container, as
// the kubelet would.
func (g *haRig) readyPods(t *testing.T, ns string) {
	t.Helper()
	var list corev1.PodList
	if err := g.cl.List(context.Background(), &list); err != nil {
		t.Fatal(err)
	}
	for i := range list.Items {
		p := &list.Items[i]
		if p.Namespace != ns {
			continue
		}
		p.Status.Phase = corev1.PodRunning
		p.Status.PodIP = "10.0.0." + string(rune('1'+i))
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "gateway", Ready: true}}
		if err := g.cl.Status().Update(context.Background(), p); err != nil {
			t.Fatal(err)
		}
	}
}

func (g *haRig) hasPod(t *testing.T, ns, name string) bool {
	t.Helper()
	err := g.cl.Get(context.Background(), types.NamespacedName{Name: name, Namespace: ns}, &corev1.Pod{})
	return err == nil
}

// rolledRig is a two-member gateway, both pods running and ready, member 0 active,
// whose router image then changes: both pods now differ from the desired spec.
func rolledRig(t *testing.T) *haRig {
	t.Helper()
	rig := newHARig(t, uplinkGateway("gw", "ns", &v1alpha1.GatewayHA{Mode: "ActiveStandby"}), "node-a", "node-b")
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	rig.schedule(t, "ns", map[string]string{"vng-gw": "node-a", "vngb-gw": "node-b"})
	rig.readyPods(t, "ns")
	rig.reconcile(t, "gw", "ns")
	ha := rig.gateway(t, "gw", "ns").Status.HighAvailability
	if !ha.Members[0].Ready || !ha.Members[1].Ready {
		t.Fatalf("both members must be ready before the change: %+v", ha.Members)
	}
	rig.r.GatewayImage = testRouterImage + "-new"
	return rig
}

func TestRolling_ASpecChangeRecreatesTheStandbyFirstAndLeavesTheActive(t *testing.T) {
	rig := rolledRig(t)
	rig.reconcile(t, "gw", "ns")
	if rig.hasPod(t, "ns", "vngb-gw") {
		t.Error("the standby (vngb-gw) is recreated first")
	}
	if !rig.hasPod(t, "ns", "vng-gw") {
		t.Error("the active (vng-gw) must keep serving while the standby is rebuilt")
	}
}

func TestRolling_TheActiveWaitsWhileTheNewStandbyIsNotReady(t *testing.T) {
	rig := rolledRig(t)
	rig.reconcile(t, "gw", "ns") // standby deleted
	rig.reconcile(t, "gw", "ns") // standby created, not ready yet
	rig.reconcile(t, "gw", "ns")
	if !rig.hasPod(t, "ns", "vng-gw") {
		t.Fatal("the active must not be recreated while the standby is still starting")
	}
	if _, asked := rig.gateway(t, "gw", "ns").Annotations[switchoverAnnotation]; asked {
		t.Error("no switch is requested before the new standby is ready")
	}
}

func TestRolling_ARebuiltReadyStandbyTakesOverBeforeTheActiveIsRecreated(t *testing.T) {
	rig := rolledRig(t)
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	rig.schedule(t, "ns", map[string]string{"vngb-gw": "node-b"})
	rig.readyPods(t, "ns")
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	if !rig.hasPod(t, "ns", "vng-gw") {
		t.Fatal("the old active keeps its pod until the role has moved")
	}
	if got := rig.gateway(t, "gw", "ns").Annotations[switchoverAnnotation]; got != rollingUpdateRequest {
		t.Errorf("a switch to the rebuilt member is requested with %q, got %q", rollingUpdateRequest, got)
	}
}

func TestRolling_ARollingUpdateSwitchIsReportedAsUpdateNotManual(t *testing.T) {
	rig := newFailoverRig(t)
	rig.annotate(t, switchoverAnnotation, rollingUpdateRequest)
	rig.beat(t)
	ha := rig.status(t).Status.HighAvailability
	if ha.ActiveMember != 1 || ha.LastFailoverReason != "Update" {
		t.Errorf("active %d reason %q, want member 1 and Update", ha.ActiveMember, ha.LastFailoverReason)
	}
}
