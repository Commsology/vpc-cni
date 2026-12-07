package handler

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/traceflow"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/transitgateway"
)

func i64p(n int64) *int64 { return &n }

// fakeTGW is a gateway with an own and a peer connection.
func fakeTGW() *transitgateway.MockClient {
	return &transitgateway.MockClient{
		GetGatewayFn: func(_ context.Context, id string) (*transitgateway.Gateway, error) {
			return &transitgateway.Gateway{ID: id, Name: "tgw-de"}, nil
		},
		GetConnectionFn: func(_ context.Context, _, id string) (*transitgateway.Connection, error) {
			if id == "c-own" {
				return &transitgateway.Connection{ID: id, Name: "this-vpc", DefaultFilter: "permit"}, nil
			}
			return &transitgateway.Connection{ID: id, Name: "dr-vpc", DefaultFilter: "deny"}, nil
		},
		ListPrefixFiltersFn: func(_ context.Context, _, id string) ([]transitgateway.PrefixFilter, error) {
			if id == "c-peer" {
				return []transitgateway.PrefixFilter{
					{Action: "deny", Prefix: "192.168.9.0/24"},
					{Action: "permit", Prefix: "192.168.0.0/16", LE: i64p(32)},
				}, nil
			}
			return nil, nil
		},
		CreateRouteReportFn: func(_ context.Context, _ string) (*transitgateway.RouteReport, error) {
			return &transitgateway.RouteReport{ID: "rr-1", Status: "pending"}, nil
		},
		GetRouteReportFn: func(_ context.Context, _, _ string) (*transitgateway.RouteReport, error) {
			return &transitgateway.RouteReport{ID: "rr-1", Status: "complete", Routes: map[string][]string{
				"c-own": {"10.250.0.0/16"}, "c-peer": {"192.168.0.0/16"},
			}}, nil
		},
	}
}

func oneSite() func(context.Context) ([]TransitSite, error) {
	return func(context.Context) ([]TransitSite, error) {
		return []TransitSite{{GatewayID: "tgw-1", OwnConn: "c-own", PeerConn: "c-peer"}}, nil
	}
}

// newTestSource runs a refresh on the calling goroutine and never waits.
func newTestSource(tgw transitgateway.Client, sites func(context.Context) ([]TransitSite, error)) *TransitSource {
	s := NewTransitSource(tgw, sites)
	s.start = func(f func()) { f() }
	s.sleep = func(time.Duration) {}
	return s
}

func TestTransitSource_ReadsConnectionsFiltersAndAnnouncedPrefixes(t *testing.T) {
	s := newTestSource(fakeTGW(), oneSite())
	views, note := s.Read(context.Background())
	if note != "" || len(views) != 1 || len(views[0].Connections) != 2 {
		t.Fatalf("views %+v note %q", views, note)
	}
	own, peer := views[0].Connections[0], views[0].Connections[1]
	if !own.Own || own.Name != "this-vpc" || own.Default != "permit" || own.Announced[0] != "10.250.0.0/16" {
		t.Fatalf("own %+v", own)
	}
	if peer.Own || peer.Default != "deny" || len(peer.Filters) != 2 || peer.Filters[0].Action != "deny" || peer.Filters[1].LE == nil || peer.Announced[0] != "192.168.0.0/16" {
		t.Fatalf("peer %+v", peer)
	}
}

func TestTransitSource_WaitsForACompleteRouteReport(t *testing.T) {
	m := fakeTGW()
	calls := 0
	m.GetRouteReportFn = func(_ context.Context, _, _ string) (*transitgateway.RouteReport, error) {
		calls++
		if calls < 3 {
			return &transitgateway.RouteReport{ID: "rr-1", Status: "pending"}, nil
		}
		return &transitgateway.RouteReport{ID: "rr-1", Status: "complete", Routes: map[string][]string{"c-peer": {"192.168.0.0/16"}}}, nil
	}
	views, note := newTestSource(m, oneSite()).Read(context.Background())
	if note != "" || calls != 3 || views[0].Connections[1].Announced[0] != "192.168.0.0/16" {
		t.Fatalf("calls %d note %q views %+v", calls, note, views)
	}
}

func TestTransitSource_FirstReadBeforeTheDataArrivesSaysLoading(t *testing.T) {
	s := NewTransitSource(fakeTGW(), oneSite())
	s.start = func(func()) {} // the refresh has not run yet
	views, note := s.Read(context.Background())
	if len(views) != 0 || !strings.Contains(note, "still loading") {
		t.Fatalf("views %+v note %q", views, note)
	}
}

func TestTransitSource_NoSiteMeansNoTransitGateway(t *testing.T) {
	s := newTestSource(fakeTGW(), func(context.Context) ([]TransitSite, error) { return nil, nil })
	views, note := s.Read(context.Background())
	if len(views) != 0 || !strings.Contains(note, "no Transit Gateway") {
		t.Fatalf("views %+v note %q", views, note)
	}
}

func TestTransitSource_ForbiddenSaysNoPermission(t *testing.T) {
	m := fakeTGW()
	m.GetGatewayFn = func(context.Context, string) (*transitgateway.Gateway, error) {
		return nil, &transitgateway.APIError{StatusCode: 403, Message: "forbidden"}
	}
	views, note := newTestSource(m, oneSite()).Read(context.Background())
	if len(views) != 0 || !strings.Contains(note, "no permission") {
		t.Fatalf("views %+v note %q", views, note)
	}
}

func TestTransitSource_OtherFailureSaysCouldNotRead(t *testing.T) {
	m := fakeTGW()
	m.ListPrefixFiltersFn = func(context.Context, string, string) ([]transitgateway.PrefixFilter, error) {
		return nil, errors.New("boom")
	}
	_, note := newTestSource(m, oneSite()).Read(context.Background())
	if !strings.Contains(note, "could not be read") {
		t.Fatalf("note %q", note)
	}
}

func TestTransitSource_ReadsOnceWithinTheTTL(t *testing.T) {
	m := fakeTGW()
	s := newTestSource(m, oneSite())
	s.Read(context.Background())
	n := len(m.Calls)
	s.Read(context.Background())
	if _, note := s.Read(context.Background()); note != "" {
		t.Fatalf("note %q", note)
	}
	created := 0
	for _, c := range m.Calls {
		if strings.HasPrefix(c, "CreateRouteReport") {
			created++
		}
	}
	if created != 1 || len(m.Calls) != n {
		t.Fatalf("route reports created %d, calls %v", created, m.Calls)
	}
}

func TestTransitSource_StaleDataIsServedWhileItRefreshes(t *testing.T) {
	m := fakeTGW()
	s := newTestSource(m, oneSite())
	now := time.Now()
	s.now = func() time.Time { return now }
	s.Read(context.Background())
	now = now.Add(s.ttl + time.Second)
	m.GetGatewayFn = func(context.Context, string) (*transitgateway.Gateway, error) { return nil, errors.New("down") }
	views, note := s.Read(context.Background())
	if note != "" || len(views) != 1 {
		t.Fatalf("a failed refresh keeps the last good data: views %+v note %q", views, note)
	}
}

func TestTransitSource_SitesThatShareAGatewayMakeOneView(t *testing.T) {
	sites := func(context.Context) ([]TransitSite, error) {
		return []TransitSite{
			{GatewayID: "tgw-1", OwnConn: "c-own", PeerConn: "c-peer"},
			{GatewayID: "tgw-1", OwnConn: "c-own", PeerConn: "c-peer"},
		}, nil
	}
	views, _ := newTestSource(fakeTGW(), sites).Read(context.Background())
	if len(views) != 1 || len(views[0].Connections) != 2 {
		t.Fatalf("views %+v", views)
	}
}

func siteWithLink(t *testing.T, h *TraceflowHandler) {
	t.Helper()
	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1", "kind": "VPCSite",
		"metadata": map[string]interface{}{"name": "de"},
		"spec": map[string]interface{}{"link": map[string]interface{}{
			"transitGatewayID": "tgw-1", "connectionID": "c-own", "peerConnectionID": "c-peer",
			"sharedPrefixes": []interface{}{"10.250.0.0/24"},
		}},
	}}
	if _, err := h.dyn.Resource(vpcSiteGVR).Create(context.Background(), obj, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// beyondInputs gathers the inputs of a trace from b-vm to an address outside the VPC.
func beyondInputs(t *testing.T, h *TraceflowHandler, dst string) traceflow.Inputs {
	t.Helper()
	if h.transit != nil {
		h.transit.start = func(f func()) { f() }
		h.transit.sleep = func(time.Duration) {}
	}
	q, err := parseTraceQuery(url.Values{"src": {"vms/b-vm"}, "dst": {dst}, "proto": {"tcp"}, "port": {"443"}})
	if err != nil {
		t.Fatal(err)
	}
	snap, _ := h.vpc.Get(context.Background(), false)
	in, _, err := h.inputs(context.Background(), q, snap)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestTraceflow_InputsCarryTheLinkedTransitGateway(t *testing.T) {
	h := newTraceHandler(t).WithTransit(fakeTGW())
	siteWithLink(t, h)
	in := beyondInputs(t, h, "192.168.5.5")
	if in.TransitNote != "" || len(in.Transit) != 1 || in.Transit[0].Name != "tgw-de" || len(in.Transit[0].Connections) != 2 {
		t.Fatalf("transit %+v note %q", in.Transit, in.TransitNote)
	}
}

func TestTraceflow_NoPermissionOnTheGatewayGivesANoteNotAnError(t *testing.T) {
	m := fakeTGW()
	m.GetGatewayFn = func(context.Context, string) (*transitgateway.Gateway, error) {
		return nil, &transitgateway.APIError{StatusCode: 403}
	}
	h := newTraceHandler(t).WithTransit(m)
	siteWithLink(t, h)
	in := beyondInputs(t, h, "192.168.5.5")
	if len(in.Transit) != 0 || !strings.Contains(in.TransitNote, "no permission") {
		t.Fatalf("transit %+v note %q", in.Transit, in.TransitNote)
	}
}

func TestTraceflow_NoSiteGivesNoTransitGatewayNote(t *testing.T) {
	in := beyondInputs(t, newTraceHandler(t).WithTransit(fakeTGW()), "192.168.5.5")
	if !strings.Contains(in.TransitNote, "no Transit Gateway") {
		t.Fatalf("note %q", in.TransitNote)
	}
}

func TestTraceflow_TransitIsNotReadForAVMTargetOrWithoutTheFlag(t *testing.T) {
	m := fakeTGW()
	h := newTraceHandler(t).WithTransit(m)
	siteWithLink(t, h)
	if in := beyondInputs(t, h, "vms/a-vm"); in.Transit != nil || in.TransitNote != "" || len(m.Calls) != 0 {
		t.Fatalf("a VM target must not read the gateway: %+v %q", in.Transit, in.TransitNote)
	}
	in := beyondInputs(t, newTraceHandler(t), "192.168.5.5")
	if in.Transit != nil || in.TransitNote != "" {
		t.Fatalf("transit %+v note %q", in.Transit, in.TransitNote)
	}
}

// A route report lists nothing for a VPC connection whose routes the gateway
// has learned (seen live: connection to the prod VPC, DR 2026-11-06), and it
// leaves out any prefix a filter denies. So the VPC's own address prefixes are
// added to what the connection announces; the filters then judge them.

const (
	peerVPCCRN = "crn:v1:bluemix:public:is:eu-de:a/acc::vpc:r010-peer-vpc"
	ownVPCCRN  = "crn:v1:bluemix:public:is:eu-de:a/acc::vpc:r010-own-vpc"
)

// vpcTGW is fakeTGW with VPC connections and a route report that lists
// nothing for the peer.
func vpcTGW() *transitgateway.MockClient {
	m := fakeTGW()
	m.GetConnectionFn = func(_ context.Context, _, id string) (*transitgateway.Connection, error) {
		if id == "c-own" {
			return &transitgateway.Connection{ID: id, Name: "this-vpc", DefaultFilter: "permit", NetworkType: "vpc", NetworkID: ownVPCCRN}, nil
		}
		return &transitgateway.Connection{ID: id, Name: "dr-vpc", DefaultFilter: "permit", NetworkType: "vpc", NetworkID: peerVPCCRN}, nil
	}
	m.ListPrefixFiltersFn = func(context.Context, string, string) ([]transitgateway.PrefixFilter, error) { return nil, nil }
	m.GetRouteReportFn = func(context.Context, string, string) (*transitgateway.RouteReport, error) {
		return &transitgateway.RouteReport{ID: "rr-1", Status: "complete", Routes: map[string][]string{"c-own": {"10.251.0.0/22"}}}, nil
	}
	return m
}

func vpcPrefixes(calls *[]string) func(context.Context, string) ([]string, error) {
	return func(_ context.Context, id string) ([]string, error) {
		*calls = append(*calls, id)
		switch id {
		case "r010-peer-vpc":
			return []string{"10.250.0.0/22"}, nil
		case "r010-own-vpc":
			return []string{"10.251.0.0/22", "10.251.4.0/22"}, nil
		}
		return nil, errors.New("unknown vpc " + id)
	}
}

func TestTransitSource_AVPCConnectionAnnouncesItsAddressPrefixesWhenTheReportListsNone(t *testing.T) {
	var calls []string
	s := newTestSource(vpcTGW(), oneSite()).WithPrefixes(vpcPrefixes(&calls))
	views, note := s.Read(context.Background())
	if note != "" || len(views) != 1 {
		t.Fatalf("views %+v note %q", views, note)
	}
	own, peer := views[0].Connections[0], views[0].Connections[1]
	if len(peer.Announced) != 1 || peer.Announced[0] != "10.250.0.0/22" {
		t.Fatalf("peer announced %v", peer.Announced)
	}
	// the report's route and the VPC's prefixes are joined, once each
	if len(own.Announced) != 2 || own.Announced[0] != "10.251.0.0/22" || own.Announced[1] != "10.251.4.0/22" {
		t.Fatalf("own announced %v", own.Announced)
	}
	if len(calls) != 2 {
		t.Fatalf("prefix reads %v", calls)
	}
}

func TestTransitSource_AVPCPrefixReadFailureKeepsTheReport(t *testing.T) {
	s := newTestSource(vpcTGW(), oneSite()).WithPrefixes(func(context.Context, string) ([]string, error) {
		return nil, errors.New("boom")
	})
	views, note := s.Read(context.Background())
	if note != "" || len(views) != 1 || len(views[0].Connections[0].Announced) != 1 || len(views[0].Connections[1].Announced) != 0 {
		t.Fatalf("views %+v note %q", views, note)
	}
}

func TestTransitSource_OnlyVPCConnectionsReadAddressPrefixes(t *testing.T) {
	m := vpcTGW()
	inner := m.GetConnectionFn
	m.GetConnectionFn = func(ctx context.Context, gw, id string) (*transitgateway.Connection, error) {
		c, _ := inner(ctx, gw, id)
		if id == "c-peer" {
			c.NetworkType, c.NetworkID = "classic", ""
		}
		return c, nil
	}
	var calls []string
	newTestSource(m, oneSite()).WithPrefixes(vpcPrefixes(&calls)).Read(context.Background())
	if len(calls) != 1 || calls[0] != "r010-own-vpc" {
		t.Fatalf("prefix reads %v", calls)
	}
}

func TestTraceflow_InputsCarryAPeerVPCsAddressPrefixesAsWhatItAnnounces(t *testing.T) {
	var calls []string
	h := newTraceHandler(t).WithTransit(vpcTGW()).WithTransitPrefixes(vpcPrefixes(&calls))
	siteWithLink(t, h)
	in := beyondInputs(t, h, "10.250.0.7")
	if len(in.Transit) != 1 || len(in.Transit[0].Connections) != 2 || in.Transit[0].Connections[1].Announced[0] != "10.250.0.0/22" {
		t.Fatalf("transit %+v note %q", in.Transit, in.TransitNote)
	}
}

// A route report on a gateway with many connections takes 60 to 100 seconds
// (seen live on tgw-de, 14 connections, 2026-11-06); a read must outlast it.
func TestTransitReadTimeoutOutlastsASlowRouteReport(t *testing.T) {
	if transitReadTimeout < 3*time.Minute {
		t.Fatalf("transitReadTimeout %v is shorter than a slow route report", transitReadTimeout)
	}
}

func TestTransitSource_ASilentReportAndAnUnreadableVPCLeaveANoteOnTheConnection(t *testing.T) {
	s := newTestSource(vpcTGW(), oneSite()).WithPrefixes(func(context.Context, string) ([]string, error) {
		return nil, errors.New("not authorized")
	})
	views, _ := s.Read(context.Background())
	own, peer := views[0].Connections[0], views[0].Connections[1]
	if peer.AnnounceNote == "" || !strings.Contains(peer.AnnounceNote, "could not be read") {
		t.Fatalf("peer note %q", peer.AnnounceNote)
	}
	if own.AnnounceNote != "" {
		t.Fatalf("a connection with routes needs no note: %q", own.AnnounceNote)
	}
}
