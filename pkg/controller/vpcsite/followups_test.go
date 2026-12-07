package vpcsite

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/IBM/go-sdk-core/v5/core"
	dto "github.com/prometheus/client_model/go"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/cis"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/metrics"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/transitgateway"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// A gateway whose spec asks for no floating IP never gets one: the record
// blocks with what to change, instead of waiting for ever.
func TestDNS_GatewayWithoutFloatingIPBlocks(t *testing.T) {
	internal := gwWithFIP("app", "gw1", "Ready", "")
	noFIP := gwWithFIP("app", "gw1", "Ready", "")
	noFIP.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "up"}
	for name, gw := range map[string]*v1alpha1.VPCNetworkGateway{"internal router": internal, "uplink without a floating IP": noFIP} {
		h, m := dnsHarness(t, dnsSite("Active", 60), zone{}, gw)
		_, got := h.pass(t)
		want := "DNS record app.example.com points at gateway app/gw1, which never gets a floating IP; enable spec.uplink.floatingIP on it or give the record an address"
		if got.Status.Phase != "Blocked" || len(got.Status.Readiness) != 1 || got.Status.Readiness[0] != want || len(updates(m)) != 0 {
			t.Errorf("%s: phase %q readiness %v", name, got.Status.Phase, got.Status.Readiness)
		}
	}
}

func withFIP(g *v1alpha1.VPCNetworkGateway) *v1alpha1.VPCNetworkGateway {
	g.Spec.Uplink = &v1alpha1.UplinkSpec{Network: "up", FloatingIP: &v1alpha1.GatewayFloatingIP{Enabled: true}}
	return g
}

// A record on a live gateway moves even while another gateway is not ready;
// a record with a fixed address still waits for every gateway.
func TestDNS_RecordWaitsOnlyForItsOwnGateway(t *testing.T) {
	s := dnsSite("Active", 60)
	s.Spec.DNS.Records = append(s.Spec.DNS.Records,
		v1alpha1.SiteDNSRecord{Name: "lb.example.com", Type: "A", Address: "150.240.9.9", TTL: 60})
	z := zone{
		"app.example.com A": {{ID: "r1", Name: "app.example.com", Type: "A", Content: "10.0.0.1", TTL: 60}},
		"lb.example.com A":  {{ID: "r2", Name: "lb.example.com", Type: "A", Content: "10.0.0.2", TTL: 60}},
	}
	h, m := dnsHarness(t, s, z,
		withFIP(gwWithFIP("app", "gw1", "Ready", "150.240.1.7")),
		withFIP(gwWithFIP("app", "gw2", "Provisioning", "")))
	_, got := h.pass(t)
	if u := updates(m); len(u) != 1 || u[0] != "UpdateDNSRecord app.example.com A 150.240.1.7 60" {
		t.Fatalf("updates %v, want only the record on the live gateway", u)
	}
	if got.Status.Phase != "Activating" || got.Status.Readiness[0] != "waiting for the gateways to go live before DNS" {
		t.Fatalf("phase %q readiness %v", got.Status.Phase, got.Status.Readiness)
	}
	if !got.Status.PublicAddresses[0].Applied || got.Status.PublicAddresses[1].Applied {
		t.Fatalf("publicAddresses %+v", got.Status.PublicAddresses)
	}
}

// While DNS waits for a floating IP, the gateways are live: networksReady
// says so.
func TestDNS_NetworksReadyWhileDNSWaits(t *testing.T) {
	h, _ := dnsHarness(t, dnsSite("Active", 60), zone{}, withFIP(gwWithFIP("app", "gw1", "Ready", "")))
	_, got := h.pass(t)
	if got.Status.Phase != "Activating" || !got.Status.NetworksReady {
		t.Fatalf("phase %q networksReady %v readiness %v", got.Status.Phase, got.Status.NetworksReady, got.Status.Readiness)
	}
}

// A refusal reading the CIS instance tags will not pass by itself: block.
func TestDNS_TagReadRefusalBlocks(t *testing.T) {
	h, _ := dnsHarness(t, dnsSite("Active", 60), zone{}, withFIP(gwWithFIP("app", "gw1", "Ready", "150.240.1.7")))
	h.r.Tags.(*vpc.MockClient).ListAttachedTagsFn = func(context.Context, string) ([]string, error) {
		return nil, &core.HTTPProblem{IBMProblem: &core.IBMProblem{Summary: "forbidden"}, Response: &core.DetailedResponse{StatusCode: http.StatusForbidden}}
	}
	res, got := h.pass(t)
	if got.Status.Phase != "Blocked" || res.RequeueAfter != resync {
		t.Fatalf("phase %q requeue %v readiness %v", got.Status.Phase, res.RequeueAfter, got.Status.Readiness)
	}
}

// A record this site set this epoch and someone changed: it is set back, and
// a warning says another site may be Active too.
func TestDNS_OverwrittenRecordWarns(t *testing.T) {
	z := zone{"app.example.com A": {{ID: "r1", Name: "app.example.com", Type: "A", Content: "150.240.1.7", TTL: 60}}}
	h, m := dnsHarness(t, dnsSite("Active", 60), z, withFIP(gwWithFIP("app", "gw1", "Ready", "150.240.1.7")))
	h.pass(t)
	events(h)
	z["app.example.com A"] = []cis.Record{{ID: "r1", Name: "app.example.com", Type: "A", Content: "9.9.9.9", TTL: 60}}
	h.pass(t)
	ev := events(h)
	if n := countPrefix(ev, "Warning PublicNameOverwritten"); n != 1 || !strings.Contains(strings.Join(ev, "\n"), "9.9.9.9") {
		t.Fatalf("events %v, want one PublicNameOverwritten naming 9.9.9.9", ev)
	}
	if u := updates(m); len(u) != 1 {
		t.Fatalf("updates %v, want the record set back once", u)
	}
}

func activations() uint64 {
	m := &dto.Metric{}
	_ = metrics.SiteActivationSeconds.Write(m)
	return m.GetHistogram().GetSampleCount()
}

// A status save that fails is not news: SiteActivated and the activation time
// are recorded once, after the save that holds them.
func TestVPCSite_FailedSaveSendsActivationOnce(t *testing.T) {
	w := newWorld()
	w.filters["c-own"] = []transitgateway.PrefixFilter{deny("old", t0.Add(-time.Hour))}
	site := siteObj("dr", "Active", 2)
	site.Status = v1alpha1.VPCSiteStatus{Phase: "Ready", State: "Standby", Epoch: 1}
	h := newHarness(t, site, w)
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	failed := false
	h.r.Client = fake.NewClientBuilder().WithScheme(scheme).WithObjects(site).WithStatusSubresource(site).
		WithInterceptorFuncs(interceptor.Funcs{SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			if s := obj.(*v1alpha1.VPCSite); s.Status.LastActivation != nil && !failed {
				failed = true
				return errors.New("conflict")
			}
			return c.SubResource(sub).Update(ctx, obj, opts...)
		}}).Build()
	before := activations()
	var ev []string
	for i := 0; i < 25; i++ {
		_, _ = h.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "dr"}})
		ev = append(ev, events(h)...)
		w.now = w.now.Add(20 * time.Second)
	}
	if !failed {
		t.Fatal("the activation never reached a save")
	}
	if n := countPrefix(ev, "Normal SiteActivated"); n != 1 {
		t.Errorf("SiteActivated events = %d, want 1", n)
	}
	if n := activations() - before; n != 1 {
		t.Errorf("activation times recorded = %d, want 1", n)
	}
}

// BothSitesActive is sent once an epoch, even when a block comes between two
// waits.
func TestVPCSite_BothSitesActiveOncePerEpoch(t *testing.T) {
	h := newHarness(t, siteObj("dr", "Active", 2), newWorld())
	msg := bothActivePrefix + "; waiting"
	afterBlock := v1alpha1.VPCSiteStatus{Readiness: []string{"read Transit Gateway gw: busy"}}
	for _, p := range []*pass{
		{site: siteObj("dr", "Active", 2)},
		{site: siteObj("dr", "Active", 2), old: afterBlock},
		{site: siteObj("dr", "Active", 3), old: afterBlock},
	} {
		h.r.bothActiveEvent(p, msg)
		h.r.flush(p)
	}
	if n := countPrefix(events(h), "Warning BothSitesActive"); n != 2 {
		t.Fatalf("BothSitesActive events = %d, want 2 (one per epoch)", n)
	}
}

// Removing the link removes the zonal warning.
func TestVPCSite_ZonalWarningGoesWithTheLink(t *testing.T) {
	s := siteObj("dr", "Standby", 1)
	s.Spec.Link = nil
	s.Status = v1alpha1.VPCSiteStatus{Phase: "Ready", State: "Standby", Epoch: 1,
		Warnings: []string{"Zonal DR: both sites are in eu-de; a region loss takes out both sites"}}
	h := newHarness(t, s, newWorld())
	_, got := h.pass(t)
	if len(got.Status.Warnings) != 0 {
		t.Fatalf("warnings %v, want none with no link", got.Status.Warnings)
	}
}

// Only a VPC network has a region to compare.
func TestZonal_OnlyVPCNetworks(t *testing.T) {
	for _, crn := range []string{
		"crn:v1:bluemix:public:power-iaas:eu-de:a/acc:ws::",
		"crn:v1:bluemix:public:is:eu-de:a/acc::subnet:x",
	} {
		if got := zonalWarning("eu-de", crn); got != "" {
			t.Errorf("zonalWarning(eu-de, %q) = %q, want none", crn, got)
		}
	}
}
