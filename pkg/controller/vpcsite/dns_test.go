package vpcsite

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/cis"
)

const cisCRN = "crn:v1:bluemix:public:internet-svcs:global:a/acc:inst::"

// zone is a fake CIS zone: records by "name type".
type zone map[string][]cis.Record

func (z zone) client() *cis.MockClient {
	m := &cis.MockClient{}
	m.ListDNSRecordsFn = func(_ context.Context, _, _, name, typ string) ([]cis.Record, error) {
		return z[name+" "+typ], nil
	}
	m.UpdateDNSRecordFn = func(_ context.Context, _, _ string, r cis.Record) (*cis.Record, error) {
		z[r.Name+" "+r.Type] = []cis.Record{r}
		return &r, nil
	}
	return m
}

func gwWithFIP(ns, name, phase, fip string) *v1alpha1.VPCNetworkGateway {
	g := gwObj(ns, name, phase, "", "")
	g.Status.FloatingIP = fip
	return g
}

// dnsSite is a converged dr site (no link) with one A record on gateway app/gw1.
func dnsSite(state string, ttl int64) *v1alpha1.VPCSite {
	s := siteObj("dr", state, 1)
	s.Spec.Link = nil
	s.Spec.DNS = &v1alpha1.SiteDNS{CISInstanceCRN: cisCRN, ZoneID: "z1", Records: []v1alpha1.SiteDNSRecord{
		{Name: "app.example.com", Type: "A", Gateway: &v1alpha1.GatewayRef{Namespace: "app", Name: "gw1"}, TTL: ttl},
	}}
	s.Status = v1alpha1.VPCSiteStatus{Phase: "Ready", State: state, Epoch: 1}
	return s
}

func dnsHarness(t *testing.T, s *v1alpha1.VPCSite, z zone, gws ...client.Object) (*harness, *cis.MockClient) {
	t.Helper()
	h := withGateways(t, s, newWorld(), gws...)
	m := z.client()
	h.r.CIS = m
	return h, m
}

func updates(m *cis.MockClient) []string {
	var out []string
	for _, c := range m.Calls {
		if strings.HasPrefix(c, "UpdateDNSRecord") {
			out = append(out, c)
		}
	}
	return out
}

func TestDNS_ActiveUpdatesRecordToGatewayAddress(t *testing.T) {
	z := zone{"app.example.com A": {{ID: "r1", Name: "app.example.com", Type: "A", Content: "10.0.0.1", TTL: 60}}}
	h, m := dnsHarness(t, dnsSite("Active", 60), z, gwWithFIP("app", "gw1", "Ready", "150.240.1.7"))
	_, got := h.pass(t)
	if u := updates(m); len(u) != 1 || u[0] != "UpdateDNSRecord app.example.com A 150.240.1.7 60" {
		t.Fatalf("updates %v", u)
	}
	if len(got.Status.PublicAddresses) != 1 || got.Status.PublicAddresses[0] != (v1alpha1.SitePublicAddress{Name: "app.example.com", Type: "A", Address: "150.240.1.7", Applied: true}) {
		t.Fatalf("publicAddresses %+v", got.Status.PublicAddresses)
	}
	if got.Status.Phase != "Ready" {
		t.Fatalf("phase %q, readiness %v", got.Status.Phase, got.Status.Readiness)
	}
}

func TestDNS_NoUpdateWhenRecordAlreadyPoints(t *testing.T) {
	z := zone{"app.example.com A": {{ID: "r1", Name: "app.example.com", Type: "A", Content: "150.240.1.7", TTL: 60}}}
	h, m := dnsHarness(t, dnsSite("Active", 60), z, gwWithFIP("app", "gw1", "Ready", "150.240.1.7"))
	_, got := h.pass(t)
	if u := updates(m); len(u) != 0 || !got.Status.PublicAddresses[0].Applied {
		t.Fatalf("updates %v, publicAddresses %+v", u, got.Status.PublicAddresses)
	}
}

func TestDNS_ActiveRestoresChangedRecord(t *testing.T) {
	z := zone{"app.example.com A": {{ID: "r1", Name: "app.example.com", Type: "A", Content: "150.240.1.7", TTL: 60}}}
	h, m := dnsHarness(t, dnsSite("Active", 60), z, gwWithFIP("app", "gw1", "Ready", "150.240.1.7"))
	h.pass(t)
	z["app.example.com A"] = []cis.Record{{ID: "r1", Name: "app.example.com", Type: "A", Content: "9.9.9.9", TTL: 60}}
	h.pass(t)
	if u := updates(m); len(u) != 1 || !strings.HasSuffix(u[0], "150.240.1.7 60") {
		t.Fatalf("updates %v", u)
	}
}

func TestDNS_StandbyMakesNoCall(t *testing.T) {
	h, m := dnsHarness(t, dnsSite("Standby", 60), zone{}, gwWithFIP("app", "gw1", "Ready", "150.240.1.7"))
	_, got := h.pass(t)
	if len(m.Calls) != 0 {
		t.Fatalf("CIS calls on a Standby site: %v", m.Calls)
	}
	if len(got.Status.PublicAddresses) != 1 || got.Status.PublicAddresses[0].Applied || got.Status.PublicAddresses[0].Address != "150.240.1.7" {
		t.Fatalf("publicAddresses %+v", got.Status.PublicAddresses)
	}
}

func TestDNS_WaitsForGatewayAddress(t *testing.T) {
	h, m := dnsHarness(t, dnsSite("Active", 60), zone{}, withFIP(gwWithFIP("app", "gw1", "Ready", "")))
	_, got := h.pass(t)
	if got.Status.Phase != "Activating" || len(got.Status.Readiness) != 1 || got.Status.Readiness[0] != "gateway app/gw1 has no floating IP yet" {
		t.Fatalf("phase %q, readiness %v", got.Status.Phase, got.Status.Readiness)
	}
	if len(updates(m)) != 0 {
		t.Fatalf("updates %v", updates(m))
	}
}

func TestDNS_WaitsForNetworksReady(t *testing.T) {
	h, m := dnsHarness(t, dnsSite("Active", 60), zone{}, gwWithFIP("app", "gw1", "Provisioning", "150.240.1.7"))
	_, got := h.pass(t)
	if len(got.Status.Readiness) != 1 || got.Status.Readiness[0] != "waiting for the gateways to go live before DNS" || len(m.Calls) != 0 {
		t.Fatalf("readiness %v, calls %v", got.Status.Readiness, m.Calls)
	}
}

func TestDNS_MissingRecordBlocks(t *testing.T) {
	h, m := dnsHarness(t, dnsSite("Active", 60), zone{}, gwWithFIP("app", "gw1", "Ready", "150.240.1.7"))
	_, got := h.pass(t)
	want := "DNS record app.example.com (A) is not in zone z1; create it once by hand"
	if got.Status.Phase != "Blocked" || got.Status.Readiness[0] != want || len(updates(m)) != 0 {
		t.Fatalf("phase %q, readiness %v", got.Status.Phase, got.Status.Readiness)
	}
}

func TestDNS_DuplicateRecordBlocks(t *testing.T) {
	r := cis.Record{ID: "r1", Name: "app.example.com", Type: "A", Content: "1.1.1.1", TTL: 60}
	r2 := r
	r2.ID = "r2"
	h, _ := dnsHarness(t, dnsSite("Active", 60), zone{"app.example.com A": {r, r2}}, gwWithFIP("app", "gw1", "Ready", "150.240.1.7"))
	_, got := h.pass(t)
	if got.Status.Phase != "Blocked" || got.Status.Readiness[0] != "DNS record app.example.com (A) matches 2 records; keep one" {
		t.Fatalf("phase %q, readiness %v", got.Status.Phase, got.Status.Readiness)
	}
}

func TestDNS_UntaggedInstanceBlocks(t *testing.T) {
	h, m := dnsHarness(t, dnsSite("Active", 60), zone{}, gwWithFIP("app", "gw1", "Ready", "150.240.1.7"))
	h.w.tags = nil
	_, got := h.pass(t)
	want := fmt.Sprintf("CIS instance %s does not carry the tag rovs-cluster:c-1", cisCRN)
	if got.Status.Phase != "Blocked" || got.Status.Readiness[0] != want || len(m.Calls) != 0 {
		t.Fatalf("phase %q, readiness %v, calls %v", got.Status.Phase, got.Status.Readiness, m.Calls)
	}
}

func TestDNS_TransientErrorRetriesSoon(t *testing.T) {
	z := zone{"app.example.com A": {{ID: "r1", Name: "app.example.com", Type: "A", Content: "10.0.0.1", TTL: 60}}}
	h, m := dnsHarness(t, dnsSite("Active", 60), z, gwWithFIP("app", "gw1", "Ready", "150.240.1.7"))
	m.UpdateDNSRecordFn = func(context.Context, string, string, cis.Record) (*cis.Record, error) {
		return nil, &cis.APIError{StatusCode: 503, Message: "busy"}
	}
	res, got := h.pass(t)
	if got.Status.Phase != "Activating" || res.RequeueAfter != waitRequeue {
		t.Fatalf("phase %q, requeue %v", got.Status.Phase, res.RequeueAfter)
	}
}

func TestDNS_LongTTLWarns(t *testing.T) {
	z := zone{"app.example.com A": {{ID: "r1", Name: "app.example.com", Type: "A", Content: "150.240.1.7", TTL: 600}}}
	h, _ := dnsHarness(t, dnsSite("Active", 600), z, gwWithFIP("app", "gw1", "Ready", "150.240.1.7"))
	_, got := h.pass(t)
	want := "DNS record app.example.com has a TTL of 600 s; clients may keep the old address that long"
	if len(got.Status.Warnings) != 1 || got.Status.Warnings[0] != want {
		t.Fatalf("warnings %v", got.Status.Warnings)
	}
}

// A CNAME target or record name that CIS returns normalised (lower case, no
// trailing dot) is the same record: no write, no event.
func TestDNS_NormalisedNamesMatch(t *testing.T) {
	s := dnsSite("Active", 60)
	s.Spec.DNS.Records = []v1alpha1.SiteDNSRecord{{Name: "API.example.com.", Type: "CNAME", Address: "LB-dr.example.net.", TTL: 60}}
	z := zone{"api.example.com CNAME": {{ID: "r1", Name: "api.example.com", Type: "CNAME", Content: "lb-dr.example.net", TTL: 60}}}
	h, m := dnsHarness(t, s, z)
	m.ListDNSRecordsFn = func(_ context.Context, _, _, name, typ string) ([]cis.Record, error) {
		return z[name+" "+typ], nil
	}
	_, got := h.pass(t)
	if u := updates(m); len(u) != 0 || !got.Status.PublicAddresses[0].Applied {
		t.Fatalf("updates %v, publicAddresses %+v, readiness %v", u, got.Status.PublicAddresses, got.Status.Readiness)
	}
}

// A record CIS proxies keeps its proxy, and its automatic TTL is not a change.
func TestDNS_ProxiedRecordKeepsProxy(t *testing.T) {
	z := zone{"app.example.com A": {{ID: "r1", Name: "app.example.com", Type: "A", Content: "10.0.0.1", TTL: 1, Proxied: true}}}
	h, m := dnsHarness(t, dnsSite("Active", 60), z, gwWithFIP("app", "gw1", "Ready", "150.240.1.7"))
	var sent cis.Record
	m.UpdateDNSRecordFn = func(_ context.Context, _, _ string, r cis.Record) (*cis.Record, error) {
		sent = r
		z[r.Name+" "+r.Type] = []cis.Record{r}
		return &r, nil
	}
	h.pass(t)
	if !sent.Proxied || sent.Content != "150.240.1.7" {
		t.Fatalf("update %+v, want the proxy kept", sent)
	}
	h.pass(t)
	if u := updates(m); len(u) != 1 {
		t.Fatalf("updates %v, want one: an automatic TTL on a proxied record is not a change", u)
	}
}
