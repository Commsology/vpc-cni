package vpcsite

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/transitgateway"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// world is a fake Transit Gateway with two connections that keeps the
// filters, and a clock the test moves.
type world struct {
	filters   map[string][]transitgateway.PrefixFilter
	announced map[string]bool // connection -> announces the shared prefix
	now       time.Time
	nextID    int
	reports   map[string]*transitgateway.RouteReport
	failPeer  error
	failOwn   error
	peerConn  string
	tags      []string
	failList  map[string]error // connection -> error from ListPrefixFilters
	peerDown  bool             // the peer's connection is not attached
}

func newWorld() *world {
	return &world{
		filters:   map[string][]transitgateway.PrefixFilter{"c-own": nil, "c-peer": nil},
		announced: map[string]bool{"c-own": true, "c-peer": true},
		now:       t0,
		reports:   map[string]*transitgateway.RouteReport{},
		peerConn:  "c-peer",
		tags:      []string{vpc.ClusterTag("c-1")},
	}
}

func (w *world) denied(conn string) bool { return denyFor(w.filters[conn], shared) != nil }

func (w *world) client() *transitgateway.MockClient {
	m := &transitgateway.MockClient{}
	m.GetGatewayFn = func(context.Context, string) (*transitgateway.Gateway, error) {
		return &transitgateway.Gateway{ID: "gw", CRN: "crn:gw"}, nil
	}
	m.GetConnectionFn = func(_ context.Context, _, conn string) (*transitgateway.Connection, error) {
		status := "attached"
		if w.peerDown && conn == w.peerConn {
			status = "detached"
		}
		return &transitgateway.Connection{ID: conn, Status: status, DefaultFilter: "permit"}, nil
	}
	m.ListPrefixFiltersFn = func(_ context.Context, _, conn string) ([]transitgateway.PrefixFilter, error) {
		if err := w.failList[conn]; err != nil {
			return nil, err
		}
		return append([]transitgateway.PrefixFilter(nil), w.filters[conn]...), nil
	}
	m.CreatePrefixFilterFn = func(_ context.Context, _, conn string, f transitgateway.PrefixFilter, before string) (*transitgateway.PrefixFilter, error) {
		if conn == w.peerConn && w.failPeer != nil {
			return nil, w.failPeer
		}
		if conn != w.peerConn && w.failOwn != nil {
			return nil, w.failOwn
		}
		w.nextID++
		f.ID, f.CreatedAt = fmt.Sprintf("f%d", w.nextID), w.now
		list := w.filters[conn]
		if before == "" {
			w.filters[conn] = append(list, f)
		} else {
			w.filters[conn] = append([]transitgateway.PrefixFilter{f}, list...)
		}
		return &f, nil
	}
	m.DeletePrefixFilterFn = func(_ context.Context, _, conn, id string) error {
		var keep []transitgateway.PrefixFilter
		for _, f := range w.filters[conn] {
			if f.ID != id {
				keep = append(keep, f)
			}
		}
		w.filters[conn] = keep
		return nil
	}
	m.CreateRouteReportFn = func(context.Context, string) (*transitgateway.RouteReport, error) {
		w.nextID++
		r := &transitgateway.RouteReport{ID: fmt.Sprintf("r%d", w.nextID), Status: "complete", Routes: map[string][]string{}}
		for conn, on := range w.announced {
			if on && !w.denied(conn) {
				r.Routes[conn] = []string{shared}
			}
		}
		w.reports[r.ID] = r
		return r, nil
	}
	m.GetRouteReportFn = func(_ context.Context, _, id string) (*transitgateway.RouteReport, error) {
		if r, ok := w.reports[id]; ok {
			return r, nil
		}
		return nil, errors.New("not found")
	}
	return m
}

func siteObj(name, state string, epoch int64) *v1alpha1.VPCSite {
	return &v1alpha1.VPCSite{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1alpha1.VPCSiteSpec{Name: name, State: state, Epoch: epoch, Link: &v1alpha1.SiteLink{
			TransitGatewayID: "gw", ConnectionID: "c-own", PeerConnectionID: "c-peer", SharedPrefixes: []string{shared},
		}},
	}
}

type harness struct {
	r    *Reconciler
	w    *world
	tgw  *transitgateway.MockClient
	rec  *record.FakeRecorder
	name string
}

func newHarness(t *testing.T, site *v1alpha1.VPCSite, w *world) *harness {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(site).WithStatusSubresource(site).Build()
	tags := vpc.NewMockClient()
	tags.ListAttachedTagsFn = func(context.Context, string) ([]string, error) { return w.tags, nil }
	h := &harness{w: w, tgw: w.client(), rec: record.NewFakeRecorder(50), name: site.Name}
	h.r = &Reconciler{Client: cl, Scheme: scheme, TGW: h.tgw, Tags: tags, ClusterID: "c-1", SiteName: site.Spec.Name,
		Now: func() time.Time { return w.now }, Recorder: h.rec}
	return h
}

func (h *harness) pass(t *testing.T) (ctrl.Result, *v1alpha1.VPCSite) {
	t.Helper()
	res, err := h.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: h.name}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := &v1alpha1.VPCSite{}
	if err := h.r.Get(context.Background(), types.NamespacedName{Name: h.name}, got); err != nil {
		t.Fatal(err)
	}
	return res, got
}

func (h *harness) writes() []string {
	var out []string
	for _, c := range h.tgw.Calls {
		if strings.HasPrefix(c, "Create") && !strings.HasPrefix(c, "CreateRouteReport") || strings.HasPrefix(c, "Delete") {
			out = append(out, c)
		}
	}
	return out
}

func blockedWith(t *testing.T, h *harness, line string) {
	t.Helper()
	_, got := h.pass(t)
	if got.Status.Phase != "Blocked" || len(got.Status.Readiness) != 1 || got.Status.Readiness[0] != line {
		t.Errorf("phase %q readiness %q, want Blocked %q", got.Status.Phase, got.Status.Readiness, line)
	}
	if w := h.writes(); len(w) != 0 {
		t.Errorf("a blocked site changed filters: %v", w)
	}
}

func TestReconcile_RefusesWrongSiteName(t *testing.T) {
	h := newHarness(t, siteObj("dr", "Standby", 1), newWorld())
	h.r.SiteName = "prod"
	blockedWith(t, h, `this cluster is site "prod"; the VPCSite names "dr"`)
}

func TestReconcile_RefusesEmptySiteName(t *testing.T) {
	h := newHarness(t, siteObj("dr", "Standby", 1), newWorld())
	h.r.SiteName = ""
	blockedWith(t, h, "site.name is not set on this cluster")
}

func TestReconcile_RefusesEpochGoingDown(t *testing.T) {
	site := siteObj("dr", "Standby", 1)
	site.Status.Epoch = 3
	h := newHarness(t, site, newWorld())
	blockedWith(t, h, "the epoch went down from 3 to 1")
}

func TestReconcile_RefusesUntaggedGateway(t *testing.T) {
	w := newWorld()
	w.tags = []string{"rovs-cluster:someone-else"}
	h := newHarness(t, siteObj("dr", "Standby", 1), w)
	blockedWith(t, h, "Transit Gateway gw does not carry the tag rovs-cluster:c-1")
}

func TestReconcile_StandbyAddsOwnDenyFirst(t *testing.T) {
	w := newWorld()
	w.filters["c-own"] = []transitgateway.PrefixFilter{permitAll("p0")}
	h := newHarness(t, siteObj("dr", "Standby", 1), w)
	h.pass(t)
	if got := h.writes(); len(got) != 1 || got[0] != "CreatePrefixFilter c-own 10.254.10.0/24 deny before=p0" {
		t.Errorf("writes %v", got)
	}
	_, got := h.pass(t)
	if got.Status.Phase != "Ready" || got.Status.Epoch != 1 || got.Status.State != "Standby" {
		t.Errorf("status %+v", got.Status)
	}
	if len(h.writes()) != 1 {
		t.Errorf("a converged pass changed filters: %v", h.writes())
	}
}

// From Standby (own denied) to Active: deny the peer, wait 75 s, request a
// report, then open this site — one step a pass.
func TestReconcile_ActivationRunsToConvergence(t *testing.T) {
	w := newWorld()
	w.filters["c-own"] = []transitgateway.PrefixFilter{deny("old", t0.Add(-time.Hour))}
	site := siteObj("dr", "Active", 2)
	site.Status = v1alpha1.VPCSiteStatus{Phase: "Ready", State: "Standby", Epoch: 1}
	h := newHarness(t, site, w)
	start := w.now
	for i := 0; i < 20; i++ {
		_, got := h.pass(t)
		if w.denied("c-own") == false && w.denied("c-peer") == false {
			t.Fatalf("pass %d: both sites announce the range", i)
		}
		if got.Status.Phase == "Ready" && got.Status.Epoch == 2 {
			if w.denied("c-own") || !w.denied("c-peer") {
				t.Fatalf("converged with own denied %v, peer denied %v", w.denied("c-own"), w.denied("c-peer"))
			}
			if got.Status.LastActivation == nil || got.Status.LastActivation.Epoch != 2 || got.Status.LastActivation.Seconds != int64(w.now.Sub(start).Seconds()) {
				t.Errorf("last activation %+v (elapsed %v)", got.Status.LastActivation, w.now.Sub(start))
			}
			if got.Status.State != "Active" {
				t.Errorf("state %q", got.Status.State)
			}
			select {
			case e := <-h.rec.Events:
				if !strings.Contains(e, "SiteActivated") {
					t.Errorf("event %q", e)
				}
			default:
				t.Error("no SiteActivated event")
			}
			return
		}
		w.now = w.now.Add(20 * time.Second)
	}
	t.Fatal("activation did not converge in 20 passes")
}

func TestReconcile_PeerDenyFailureBlocksWithoutForce(t *testing.T) {
	w := newWorld()
	w.filters["c-own"] = []transitgateway.PrefixFilter{deny("old", t0.Add(-time.Hour))}
	w.failPeer = errors.New("transit gateway API 503: region unavailable")
	h := newHarness(t, siteObj("dr", "Active", 2), w)
	_, got := h.pass(t)
	if got.Status.Phase != "Blocked" || len(got.Status.Readiness) != 1 || !strings.Contains(got.Status.Readiness[0], "region unavailable") {
		t.Errorf("phase %q readiness %q", got.Status.Phase, got.Status.Readiness)
	}
	if !w.denied("c-own") {
		t.Error("this site opened although the peer could not be denied")
	}
}

func TestReconcile_PeerDenyFailureSkippedWithForce(t *testing.T) {
	for _, tc := range []struct {
		annotation string
		opens      bool
	}{{"2", true}, {"1", false}} {
		w := newWorld()
		w.filters["c-own"] = []transitgateway.PrefixFilter{deny("old", t0.Add(-time.Hour))}
		w.failPeer = errors.New("transit gateway API 503: region unavailable")
		site := siteObj("dr", "Active", 2)
		site.Annotations = map[string]string{v1alpha1.ForceActivateAnnotation: tc.annotation}
		h := newHarness(t, site, w)
		h.pass(t)
		h.pass(t)
		if opened := !w.denied("c-own"); opened != tc.opens {
			t.Errorf("force-activate %q: opened = %v, want %v", tc.annotation, opened, tc.opens)
		}
	}
}

func TestReconcile_FilterLimitErrorIsReported(t *testing.T) {
	w := newWorld()
	w.failOwn = errors.New("transit gateway API 412: This request would exceed the limit for connections with prefix filters on a gateway.")
	h := newHarness(t, siteObj("dr", "Standby", 1), w)
	_, got := h.pass(t)
	if got.Status.Phase != "Blocked" || len(got.Status.Readiness) != 1 || !strings.Contains(got.Status.Readiness[0], "exceed the limit") {
		t.Errorf("phase %q readiness %q", got.Status.Phase, got.Status.Readiness)
	}
}

// Both sites Active: each runs its own operator against the same gateway. The
// range is never announced by both, and the sites settle on one.
func TestReconcile_BothActiveSettleWithoutSplit(t *testing.T) {
	w := newWorld()
	w.filters["c-own"] = []transitgateway.PrefixFilter{deny("a-standby", t0.Add(-time.Hour))} // A was Standby
	a := newHarness(t, siteObj("a", "Active", 2), w)
	bw := *w
	bw.peerConn = "c-own"
	b := newHarness(t, func() *v1alpha1.VPCSite {
		s := siteObj("b", "Active", 2)
		s.Spec.Link.ConnectionID, s.Spec.Link.PeerConnectionID = "c-peer", "c-own"
		return s
	}(), &bw)
	b.tgw = bw.client()
	b.r.TGW = b.tgw
	for i := 0; i < 30; i++ {
		a.pass(t)
		b.pass(t)
		if !w.denied("c-own") && !w.denied("c-peer") {
			t.Fatalf("pass %d: both sites announce the range", i)
		}
		w.now = w.now.Add(20 * time.Second)
		bw.now = w.now
	}
	if w.denied("c-own") == w.denied("c-peer") {
		t.Errorf("did not settle on one site: own denied %v, peer denied %v", w.denied("c-own"), w.denied("c-peer"))
	}
}

// The peer is already denied (by its own Standby) when this site turns Active,
// and status still holds a clean report from an earlier epoch. That report
// must not open this site: the gate runs from this activation.
func TestReconcile_OldReportDoesNotOpenANewActivation(t *testing.T) {
	w := newWorld()
	w.filters["c-own"] = []transitgateway.PrefixFilter{deny("old", t0.Add(-2*time.Hour))}
	w.filters["c-peer"] = []transitgateway.PrefixFilter{deny("peer-standby", t0.Add(-time.Hour))}
	w.reports["r-old"] = &transitgateway.RouteReport{ID: "r-old", Status: "complete", Routes: map[string][]string{}}
	site := siteObj("dr", "Active", 2)
	site.Status = v1alpha1.VPCSiteStatus{Phase: "Ready", State: "Standby", Epoch: 1,
		Link: v1alpha1.SiteLinkStatus{Report: &v1alpha1.PendingReport{ID: "r-old", RequestedAt: metav1.NewTime(t0.Add(-30 * time.Minute))}}}
	h := newHarness(t, site, w)
	h.pass(t)
	if !w.denied("c-own") {
		t.Error("an old report opened this site on the first pass of a new activation")
	}
}

// A passing API error (throttled, server error, no answer) retries within the
// swap time; a refusal (such as the filter limit) waits the long resync.
func TestReconcile_PassingAPIErrorRetriesSoon(t *testing.T) {
	for _, tc := range []struct {
		err  error
		soon bool
	}{
		{&transitgateway.APIError{StatusCode: 429, Message: "rate limited"}, true},
		{&transitgateway.APIError{StatusCode: 503, Message: "unavailable"}, true},
		{errors.New("transit gateway POST /x: connection reset"), true},
		{&transitgateway.APIError{StatusCode: 412, Message: "would exceed the limit"}, false},
	} {
		w := newWorld()
		w.failOwn = tc.err
		h := newHarness(t, siteObj("dr", "Standby", 1), w)
		res, got := h.pass(t)
		if got.Status.Phase != "Blocked" {
			t.Errorf("%v: phase %q, want Blocked", tc.err, got.Status.Phase)
		}
		if soon := res.RequeueAfter <= 30*time.Second; soon != tc.soon {
			t.Errorf("%v: requeue after %s, want soon = %v", tc.err, res.RequeueAfter, tc.soon)
		}
	}
}

// A pass that blocks before reading the filters keeps the deny lists it last saw.
func TestReconcile_BlockedPassKeepsDenyLists(t *testing.T) {
	w := newWorld()
	h := newHarness(t, siteObj("dr", "Standby", 1), w)
	h.pass(t)
	h.pass(t)
	h.r.SiteName = "other"
	_, got := h.pass(t)
	if got.Status.Phase != "Blocked" || len(got.Status.Link.DeniedOwn) != 1 {
		t.Errorf("phase %q deniedOwn %v, want Blocked and [%s]", got.Status.Phase, got.Status.Link.DeniedOwn, shared)
	}
}

// The filter limit error says what to do.
func TestReconcile_FilterLimitErrorSaysWhatToDo(t *testing.T) {
	w := newWorld()
	w.failOwn = &transitgateway.APIError{StatusCode: 412, Message: "This request would exceed the limit for connections with prefix filters on a gateway."}
	h := newHarness(t, siteObj("dr", "Standby", 1), w)
	_, got := h.pass(t)
	if len(got.Status.Readiness) != 1 || !strings.Contains(got.Status.Readiness[0], "remove a prefix filter or ask IBM to raise the limit") {
		t.Errorf("readiness %q", got.Status.Readiness)
	}
}

type countingReader struct {
	client.Reader
	gets int
}

func (c *countingReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	c.gets++
	return c.Reader.Get(ctx, key, obj, opts...)
}

// The site is read from the API, not the cache: a stale read could act twice.
func TestReconcile_ReadsTheSiteFromTheAPI(t *testing.T) {
	h := newHarness(t, siteObj("dr", "Standby", 1), newWorld())
	api := &countingReader{Reader: h.r.Client}
	h.r.APIReader = api
	h.pass(t)
	if api.gets == 0 {
		t.Error("the site was not read through the API reader")
	}
}

// A Standby site that cannot read the peer's filters keeps the peer's deny list it last saw.
func TestReconcile_UnreadPeerKeepsPeerDenyList(t *testing.T) {
	w := newWorld()
	w.filters["c-peer"] = []transitgateway.PrefixFilter{deny("p1", t0)}
	h := newHarness(t, siteObj("dr", "Standby", 1), w)
	h.pass(t)
	w.failList = map[string]error{"c-peer": errors.New("transit gateway API 503: unavailable")}
	_, got := h.pass(t)
	if len(got.Status.Link.DeniedPeer) != 1 {
		t.Errorf("deniedPeer %v, want [%s]", got.Status.Link.DeniedPeer, shared)
	}
}
