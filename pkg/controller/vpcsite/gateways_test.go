package vpcsite

import (
	"context"
	"strconv"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func gwObj(ns, name, phase, msg, hold string) *v1alpha1.VPCNetworkGateway {
	return &v1alpha1.VPCNetworkGateway{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Status:     v1alpha1.VPCNetworkGatewayStatus{Phase: phase, Message: msg, SiteHold: hold},
	}
}

// withGateways is newHarness with gateways on the cluster as well.
func withGateways(t *testing.T, site *v1alpha1.VPCSite, w *world, gws ...client.Object) *harness {
	t.Helper()
	h := newHarness(t, site, w)
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	h.r.Client = fake.NewClientBuilder().WithScheme(scheme).WithObjects(append(gws, site)...).WithStatusSubresource(site).Build()
	return h
}

// standbyToActive is a dr site that is Standby (own denied, applied) and now
// set Active for epoch 2.
func standbyToActive(mode string) (*v1alpha1.VPCSite, *world) {
	w := newWorld()
	s := siteObj("dr", "Active", 2)
	s.Spec.StandbyMode = mode
	s.Status.State, s.Status.Epoch = "Standby", 1
	return s, w
}

const notReady = "Waiting for the gateway router pod to become ready"

func TestVPCSite_ActivationFailsClosedWithoutReadiness(t *testing.T) {
	s, w := standbyToActive("")
	h := withGateways(t, s, w, gwObj("ns1", "gw1", "Provisioning", notReady, "Warm"))
	blockedWith(t, h, "gateway ns1/gw1 is not ready: "+notReady)
}

func TestVPCSite_ForceDoesNotSkipGatewayCheck(t *testing.T) {
	s, w := standbyToActive("")
	s.Annotations = map[string]string{v1alpha1.ForceActivateAnnotation: strconv.FormatInt(s.Spec.Epoch, 10)}
	h := withGateways(t, s, w, gwObj("ns1", "gw1", "Provisioning", notReady, "Warm"))
	blockedWith(t, h, "gateway ns1/gw1 is not ready: "+notReady)
}

func TestVPCSite_PilotLightSkipsGatewayCheck(t *testing.T) {
	s, w := standbyToActive("PilotLight")
	h := withGateways(t, s, w, gwObj("ns1", "gw1", "Held", "site dr is becoming Active: no router pod or uplink", "PilotLight"))
	_, got := h.pass(t)
	if got.Status.Phase == "Blocked" || len(h.writes()) != 1 {
		t.Fatalf("phase %q, writes %v, want the peer deny", got.Status.Phase, h.writes())
	}
}

func TestVPCSite_GatewayCheckOnlyBeforePeerDeny(t *testing.T) {
	s, w := standbyToActive("")
	s.Status.Link.PeerDeniedEpoch = 2
	h := withGateways(t, s, w, gwObj("ns1", "gw1", "Provisioning", notReady, "Warm"))
	_, got := h.pass(t)
	if got.Status.Phase == "Blocked" {
		t.Fatalf("blocked after the peer was denied: %v", got.Status.Readiness)
	}
}

func TestVPCSite_NetworksReady(t *testing.T) {
	s := siteObj("dr", "Active", 1)
	s.Spec.Link = nil
	h := withGateways(t, s, newWorld(), gwObj("ns1", "gw1", "Ready", "", ""), gwObj("ns2", "gw2", "Ready", "", ""))
	_, got := h.pass(t)
	if !got.Status.NetworksReady || len(got.Status.Gateways) != 2 {
		t.Fatalf("networksReady %v, gateways %+v", got.Status.NetworksReady, got.Status.Gateways)
	}
	if g := got.Status.Gateways[0]; g.Namespace != "ns1" || g.Name != "gw1" || !g.Ready || g.Held != "" {
		t.Fatalf("gateway[0] = %+v", g)
	}

	h = withGateways(t, siteObj2(s), newWorld(), gwObj("ns1", "gw1", "Ready", "", ""), gwObj("ns2", "gw2", "Error", "boom", ""))
	if _, got = h.pass(t); got.Status.NetworksReady {
		t.Fatal("networksReady with a gateway in Error")
	}
}

func TestVPCSite_StandbyNetworksNotReady(t *testing.T) {
	s := siteObj("dr", "Standby", 1)
	s.Spec.Link = nil
	h := withGateways(t, s, newWorld(), gwObj("ns1", "gw1", "Ready", "", "Warm"))
	if _, got := h.pass(t); got.Status.NetworksReady || got.Status.Gateways[0].Held != "Warm" {
		t.Fatalf("networksReady %v, gateways %+v", got.Status.NetworksReady, got.Status.Gateways)
	}
}

func TestGatewaysToSites_EnqueuesEverySite(t *testing.T) {
	s, w := standbyToActive("")
	h := withGateways(t, s, w)
	if got := h.r.gatewaysToSites(context.Background(), gwObj("ns", "gw", "", "", "")); len(got) != 1 || got[0].Name != "dr" {
		t.Fatalf("requests = %v", got)
	}
}

// siteObj2 is a fresh copy of s without status, for a second harness.
func siteObj2(s *v1alpha1.VPCSite) *v1alpha1.VPCSite {
	c := s.DeepCopy()
	c.ResourceVersion = ""
	return c
}

func TestVPCSite_BlockedSiteIsNotNetworksReady(t *testing.T) {
	s := siteObj("dr", "Active", 1)
	s.Spec.Link = nil
	s.Status.State, s.Status.Epoch, s.Status.NetworksReady = "Active", 1, true
	s.Status.Gateways = []v1alpha1.SiteGateway{{Namespace: "ns1", Name: "gw1", Ready: true}}
	h := withGateways(t, s, newWorld(), gwObj("ns1", "gw1", "Ready", "", ""))
	h.r.SiteName = "prod" // the site is refused before the gateways are read
	if _, got := h.pass(t); got.Status.Phase != "Blocked" || got.Status.NetworksReady {
		t.Fatalf("phase %q, networksReady %v, want Blocked and false", got.Status.Phase, got.Status.NetworksReady)
	}
}

func TestGatewayReadinessChanged_OnlyReadinessFieldsWake(t *testing.T) {
	base := gwObj("ns", "gw", "Ready", "Gateway router pod is ready", "")
	same := base.DeepCopy()
	same.Status.Message = "something else"
	same.Status.PodName = "vng-gw"
	if gatewayReadinessChanged(base, same) {
		t.Error("a status write that cannot change readiness woke the site")
	}
	phase := base.DeepCopy()
	phase.Status.Phase = "Error"
	hold := base.DeepCopy()
	hold.Status.SiteHold = "Warm"
	if !gatewayReadinessChanged(base, phase) || !gatewayReadinessChanged(base, hold) {
		t.Error("a change of phase or siteHold did not wake the site")
	}
}

// Minor 6: a second VPCSite for the same site blocks both.
func TestReconcile_RefusesDuplicateSiteName(t *testing.T) {
	s, w := standbyToActive("")
	dup := siteObj("dr-copy", "Standby", 2)
	dup.Spec.Name = "dr"
	h := withGateways(t, s, w, dup)
	blockedWith(t, h, "more than one VPCSite names site dr: dr, dr-copy")
}
