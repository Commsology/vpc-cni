package vpcsite

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/metrics"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/transitgateway"
)

func TestRegionOf(t *testing.T) {
	for crn, want := range map[string]string{
		"crn:v1:bluemix:public:is:eu-de:a/acc::vpc:r010-x": "eu-de",
		"":          "",
		"not-a-crn": "",
	} {
		if got := regionOf(crn); got != want {
			t.Errorf("regionOf(%q) = %q, want %q", crn, got, want)
		}
	}
}

func TestZonal_SameRegionWarns(t *testing.T) {
	want := "Zonal DR: both sites are in eu-de; a region loss takes out both sites"
	if got := zonalWarning("eu-de", "crn:v1:bluemix:public:is:eu-de:a/acc::vpc:r010-x"); got != want {
		t.Fatalf("got %q", got)
	}
}

func TestZonal_OtherRegionNoWarning(t *testing.T) {
	if got := zonalWarning("eu-de", "crn:v1:bluemix:public:is:eu-gb:a/acc::vpc:r018-x"); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestZonal_UnknownPeerRegionNoWarning(t *testing.T) {
	for _, c := range [][2]string{{"eu-de", ""}, {"eu-de", "crn:v1:bluemix:public:classic-infrastructure::a/acc::"}, {"", "crn:v1:bluemix:public:is:eu-de:a/acc::vpc:x"}} {
		if got := zonalWarning(c[0], c[1]); got != "" {
			t.Errorf("zonalWarning(%q, %q) = %q, want none", c[0], c[1], got)
		}
	}
}

// events drains the fake recorder.
func events(h *harness) []string {
	var out []string
	for {
		select {
		case e := <-h.rec.Events:
			out = append(out, e)
		default:
			return out
		}
	}
}

func countPrefix(list []string, prefix string) int {
	n := 0
	for _, e := range list {
		if strings.HasPrefix(e, prefix) {
			n++
		}
	}
	return n
}

func TestVPCSite_SiteDeactivatedEvent(t *testing.T) {
	s := siteObj("dr", "Standby", 2)
	s.Spec.Link = nil
	s.Status = v1alpha1.VPCSiteStatus{Phase: "Ready", State: "Active", Epoch: 1}
	h := newHarness(t, s, newWorld())
	h.pass(t)
	if n := countPrefix(events(h), "Normal SiteDeactivated"); n != 1 {
		t.Fatalf("SiteDeactivated events = %d, want 1", n)
	}
}

func TestVPCSite_SiteReadinessLostEvent(t *testing.T) {
	s := siteObj("dr", "Active", 1)
	s.Spec.Link = nil
	s.Status = v1alpha1.VPCSiteStatus{Phase: "Ready", State: "Active", Epoch: 1,
		Gateways: []v1alpha1.SiteGateway{{Namespace: "ns1", Name: "gw1", Ready: true}}}
	h := withGateways(t, s, newWorld(), gwObj("ns1", "gw1", "Error", "boom", ""))
	h.pass(t)
	ev := events(h)
	if n := countPrefix(ev, "Warning SiteReadinessLost"); n != 1 || !strings.Contains(strings.Join(ev, "\n"), "ns1/gw1") {
		t.Fatalf("events %v, want one SiteReadinessLost naming ns1/gw1", ev)
	}
}

func TestVPCSite_BothSitesActiveEvent(t *testing.T) {
	w := newWorld()
	w.filters["c-own"] = []transitgateway.PrefixFilter{deny("a-standby", t0.Add(-time.Hour))}
	a := newHarness(t, siteObj("a", "Active", 2), w)
	bw := *w
	bw.peerConn = "c-own"
	bs := siteObj("b", "Active", 2)
	bs.Spec.Link.ConnectionID, bs.Spec.Link.PeerConnectionID = "c-peer", "c-own"
	b := newHarness(t, bs, &bw)
	b.tgw = bw.client()
	b.r.TGW = b.tgw
	var ea, eb []string
	for i := 0; i < 30; i++ {
		a.pass(t)
		b.pass(t)
		ea, eb = append(ea, events(a)...), append(eb, events(b)...)
		w.now = w.now.Add(20 * time.Second)
		bw.now = w.now
	}
	na, nb := countPrefix(ea, "Warning BothSitesActive"), countPrefix(eb, "Warning BothSitesActive")
	if na+nb < 1 || na > 1 || nb > 1 {
		t.Fatalf("BothSitesActive events: a %d, b %d; want at least one, at most one per site", na, nb)
	}
}

func TestVPCSite_Metrics(t *testing.T) {
	s := siteObj("dr", "Active", 1)
	s.Spec.Link = nil
	h := newHarness(t, s, newWorld())
	h.pass(t)
	if v := testutil.ToFloat64(metrics.SiteState.WithLabelValues("dr")); v != 1 {
		t.Errorf("site_state = %v, want 1", v)
	}
	if v := testutil.ToFloat64(metrics.SiteLinkHealthy.WithLabelValues("dr")); v != 0 {
		t.Errorf("site_link_healthy = %v, want 0 with no link", v)
	}
}

// A PilotLight stand-down holds its gateways on purpose: no SiteReadinessLost.
func TestVPCSite_HeldGatewayIsNotReadinessLost(t *testing.T) {
	s := siteObj("dr", "Standby", 2)
	s.Spec.Link = nil
	s.Spec.StandbyMode = "PilotLight"
	s.Status = v1alpha1.VPCSiteStatus{Phase: "Ready", State: "Active", Epoch: 1,
		Gateways: []v1alpha1.SiteGateway{{Namespace: "ns1", Name: "gw1", Ready: true}}}
	h := withGateways(t, s, newWorld(), gwObj("ns1", "gw1", "Held", "site dr is Standby (PilotLight): no router pod or uplink", "PilotLight"))
	h.pass(t)
	if n := countPrefix(events(h), "Warning SiteReadinessLost"); n != 0 {
		t.Fatalf("SiteReadinessLost events = %d on a planned PilotLight stand-down", n)
	}
}

// Only the object for this cluster's site sets the gauges; a deleted site
// leaves no series behind.
func TestVPCSite_MetricsOnlyForThisSiteAndClearedOnDelete(t *testing.T) {
	metrics.SiteState.Reset()
	metrics.SiteLinkHealthy.Reset()
	s := siteObj("other", "Active", 1)
	s.Spec.Link = nil
	h := newHarness(t, s, newWorld())
	h.r.SiteName = "dr"
	h.pass(t)
	if n := testutil.CollectAndCount(metrics.SiteState, "site_state"); n != 0 {
		t.Fatalf("site_state series = %d for an object that is not this site", n)
	}
	d := siteObj("dr", "Active", 1)
	d.Spec.Link = nil
	h = newHarness(t, d, newWorld())
	h.pass(t)
	if n := testutil.CollectAndCount(metrics.SiteState, "site_state"); n != 1 {
		t.Fatalf("site_state series = %d, want 1", n)
	}
	if err := h.r.Delete(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if _, err := h.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "dr"}}); err != nil {
		t.Fatal(err)
	}
	if n := testutil.CollectAndCount(metrics.SiteState, "site_state"); n != 0 {
		t.Fatalf("site_state series = %d after the site was deleted", n)
	}
}
