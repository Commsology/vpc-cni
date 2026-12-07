package networkgateway

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

var gwKey = types.NamespacedName{Name: "gw", Namespace: "default"}

// warmState gives the rig's gateway a live uplink, a held floating IP and a
// router pod for each member named, as a Warm site leaves it.
func (h *holdRig) warmState(t *testing.T, ha bool) {
	t.Helper()
	ctx := context.Background()
	gw := &v1alpha1.VPCNetworkGateway{}
	if err := h.cl.Get(ctx, gwKey, gw); err != nil {
		t.Fatal(err)
	}
	if ha {
		gw.Spec.HighAvailability = &v1alpha1.GatewayHA{Mode: "ActiveStandby"}
		if err := h.cl.Update(ctx, gw); err != nil {
			t.Fatal(err)
		}
	}
	gw.Status.UplinkVNIID, gw.Status.UplinkIP = "vni-a", "10.240.2.5"
	gw.Status.UplinkAttachmentID, gw.Status.UplinkBMServerID = "att-a", "bm-1"
	gw.Status.FloatingIPID, gw.Status.FloatingIP = "fip-1", "52.116.1.100"
	gw.Status.SiteHold = "Warm"
	pods := []string{vngPodName(gw)}
	if ha {
		gw.Status.HighAvailability = &v1alpha1.GatewayHAStatus{
			ActiveMember: 0,
			Members: []v1alpha1.HAMember{
				{Index: 0, UplinkVNIID: "vni-a", UplinkIP: "10.240.2.5", UplinkAttachmentID: "att-a", UplinkBMServerID: "bm-1"},
				{Index: 1, UplinkVNIID: "vni-b", UplinkIP: "10.240.2.6", UplinkAttachmentID: "att-b", UplinkBMServerID: "bm-2"},
			},
		}
		pods = append(pods, memberPodName(gw, 1))
	}
	if err := h.cl.Status().Update(ctx, gw); err != nil {
		t.Fatal(err)
	}
	for _, name := range pods {
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: gw.Namespace}}
		if err := ctrl.SetControllerReference(gw, pod, h.r.Scheme); err != nil {
			t.Fatal(err)
		}
		if err := h.cl.Create(ctx, pod); err != nil {
			t.Fatal(err)
		}
	}
}

func (h *holdRig) podGone(t *testing.T, name string) bool {
	t.Helper()
	err := h.cl.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: name}, &corev1.Pod{})
	return apierrors.IsNotFound(err)
}

func (h *holdRig) deletedVNIs() *[]string {
	var ids []string
	h.vpc.DeleteVNIFn = func(ctx context.Context, id string) error {
		ids = append(ids, id)
		return nil
	}
	h.vpc.DeleteVLANAttachmentFn = func(ctx context.Context, bm, att string) error { return nil }
	return &ids
}

func TestVPCSite_StandbyPilotLight_CreatesNoVNIs(t *testing.T) {
	h := newHoldRig(t, drSite("Standby", "Standby", "PilotLight"))
	got := h.reconcile(t)
	if n := h.vpc.CallCount("CreateVNI"); n != 0 {
		t.Fatalf("CreateVNI called %d times on a PilotLight standby", n)
	}
	if !h.podGone(t, vngPodName(got)) {
		t.Fatal("a router pod exists on a PilotLight standby")
	}
	if got.Status.Phase != "Held" || got.Status.SiteHold != "PilotLight" {
		t.Fatalf("phase %q, siteHold %q", got.Status.Phase, got.Status.SiteHold)
	}
	if len(h.created) != 1 || h.created[0].VNIID != "" {
		t.Fatalf("CreateFloatingIP = %+v, want one unbound", h.created)
	}
}

func TestGateway_PilotLight_ReleasesUplinkAndPod(t *testing.T) {
	h := newHoldRig(t, drSite("Standby", "Standby", "PilotLight"))
	h.warmState(t, false)
	ids := h.deletedVNIs()
	got := h.reconcile(t)
	if len(*ids) != 1 || (*ids)[0] != "vni-a" {
		t.Fatalf("DeleteVNI = %v, want [vni-a]", *ids)
	}
	if !h.podGone(t, vngPodName(got)) {
		t.Fatal("router pod still exists")
	}
	if got.Status.UplinkVNIID != "" || got.Status.FloatingIPID != "fip-1" {
		t.Fatalf("uplinkVNIID %q, floatingIPID %q", got.Status.UplinkVNIID, got.Status.FloatingIPID)
	}
}

func TestGateway_PilotLight_HAReleasesBothMembers(t *testing.T) {
	h := newHoldRig(t, drSite("Standby", "Standby", "PilotLight"))
	h.warmState(t, true)
	ids := h.deletedVNIs()
	got := h.reconcile(t)
	if len(*ids) != 2 || (*ids)[0] != "vni-b" || (*ids)[1] != "vni-a" {
		t.Fatalf("DeleteVNI = %v, want [vni-b vni-a] (standby first)", *ids)
	}
	if !h.podGone(t, vngPodName(got)) || !h.podGone(t, memberPodName(got, 1)) {
		t.Fatal("a member pod still exists")
	}
	if got.Status.HighAvailability != nil {
		t.Fatalf("highAvailability status = %+v, want nil", got.Status.HighAvailability)
	}
}

func TestGateway_PilotLight_HalfAttachedKeepsWaiting(t *testing.T) {
	h := newHoldRig(t, drSite("Standby", "Standby", "PilotLight"))
	h.warmState(t, false)
	h.vpc.DeleteVLANAttachmentFn = func(ctx context.Context, bm, att string) error { return nil }
	h.vpc.DeleteVNIFn = func(ctx context.Context, id string) error { return errors.New("VNI is in use") }
	res, err := h.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: gwKey})
	if err != nil {
		t.Fatal(err)
	}
	got := &v1alpha1.VPCNetworkGateway{}
	_ = h.cl.Get(context.Background(), gwKey, got)
	if got.Status.Phase != "Error" || res.RequeueAfter != halfAttachedRequeue {
		t.Fatalf("phase %q, requeue %v", got.Status.Phase, res.RequeueAfter)
	}
	// Minor 3: the message says what waits, not "deletion".
	if want := "PilotLight: the uplink cannot be removed yet: "; !strings.HasPrefix(got.Status.Message, want) {
		t.Fatalf("message %q, want it to start with %q", got.Status.Message, want)
	}
}

func TestGateway_PilotLightToActive_RebuildsAndBinds(t *testing.T) {
	h := newHoldRig(t, drSite("Active", "Active", "PilotLight"))
	ctx := context.Background()
	gw := &v1alpha1.VPCNetworkGateway{}
	_ = h.cl.Get(ctx, gwKey, gw)
	gw.Status.FloatingIPID, gw.Status.FloatingIP, gw.Status.FloatingIPHeld = "fip-1", "52.116.1.100", true
	if err := h.cl.Status().Update(ctx, gw); err != nil {
		t.Fatal(err)
	}
	got := h.reconcile(t)
	// The uplink VNI and, because the gateway has vpcRoutes, the route VNI.
	if h.vpc.CallCount("CreateVNI") != 2 || h.podGone(t, vngPodName(got)) {
		t.Fatalf("CreateVNI %d, pod gone %v", h.vpc.CallCount("CreateVNI"), h.podGone(t, vngPodName(got)))
	}
	if len(h.bound) != 1 || h.bound[0] != "vni-1" {
		t.Fatalf("UpdateFloatingIP targets = %v, want [vni-1]", h.bound)
	}
}
