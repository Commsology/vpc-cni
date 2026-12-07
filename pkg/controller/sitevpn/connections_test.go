package sitevpn

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const testPSK = "s3cret-psk-value"

func pskSecret() *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "psk", Namespace: "ns", Labels: map[string]string{annotations.PSKSecretLabel: "true"}},
		Data:       map[string][]byte{"key": []byte(testPSK)},
	}
}

// connFixture is a reconciler over a mock whose VPN gateway holds conns, and
// whose egress routing table rt-1 holds routes.
type connFixture struct {
	r        *Reconciler
	m        *vpc.MockClient
	events   *record.FakeRecorder
	conns    []vpc.VPNConnection
	routes   []vpc.Route
	created  []vpc.CreateVPNConnectionOptions
	deleted  []string
	adminSet map[string]bool
	pskSet   map[string]string
	newRoute []vpc.CreateRouteOptions
	gone     []string
}

func newConnFixture(secrets ...*corev1.Secret) *connFixture {
	f := &connFixture{m: vpc.NewMockClient(), events: record.NewFakeRecorder(20), adminSet: map[string]bool{}, pskSet: map[string]string{}}
	b := fake.NewClientBuilder().WithScheme(newScheme()).WithStatusSubresource(&v1alpha1.VPCSiteVPN{})
	for _, s := range secrets {
		b = b.WithObjects(s)
	}
	f.r = &Reconciler{Client: b.Build(), Scheme: newScheme(), VPC: f.m, ClusterID: testCluster, VPCID: "vpc-1", Recorder: f.events}
	f.m.ListVPNConnectionsFn = func(context.Context, string) ([]vpc.VPNConnection, error) { return f.conns, nil }
	f.m.CreateVPNConnectionFn = func(_ context.Context, _ string, o vpc.CreateVPNConnectionOptions) (*vpc.VPNConnection, error) {
		f.created = append(f.created, o)
		c := vpc.VPNConnection{ID: "vc-new-" + o.Name[len(o.Name)-3:], Name: o.Name, Mode: o.Mode, Status: "down", PeerAddress: o.PeerAddress, AdminStateUp: o.AdminStateUp, PSK: o.PSK}
		f.conns = append(f.conns, c)
		return &c, nil
	}
	f.m.DeleteVPNConnectionFn = func(_ context.Context, _, id string) error {
		f.deleted = append(f.deleted, id)
		for i, c := range f.conns {
			if c.ID == id {
				f.conns = append(f.conns[:i], f.conns[i+1:]...)
				break
			}
		}
		return nil
	}
	f.m.SetVPNConnectionAdminStateFn = func(_ context.Context, _, id string, up bool) (*vpc.VPNConnection, error) {
		f.adminSet[id] = up
		for i := range f.conns {
			if f.conns[i].ID == id {
				f.conns[i].AdminStateUp = up
				return &f.conns[i], nil
			}
		}
		return nil, nil
	}
	f.m.SetVPNConnectionPSKFn = func(_ context.Context, _, id, psk string) (*vpc.VPNConnection, error) {
		f.pskSet[id] = psk
		for i := range f.conns {
			if f.conns[i].ID == id {
				f.conns[i].PSK = psk
				return &f.conns[i], nil
			}
		}
		return nil, nil
	}
	f.m.ListRoutingTablesFn = func(context.Context, string) ([]vpc.RoutingTable, error) {
		return []vpc.RoutingTable{{ID: "rt-default", IsDefault: true}, {ID: "rt-1"}}, nil
	}
	f.m.ListRoutesFn = func(context.Context, string, string) ([]vpc.Route, error) { return f.routes, nil }
	f.m.CreateRouteFn = func(_ context.Context, _, _ string, o vpc.CreateRouteOptions) (*vpc.Route, error) {
		f.newRoute = append(f.newRoute, o)
		rt := vpc.Route{ID: "route-" + string(rune('a'+len(f.newRoute)-1)), Name: o.Name, Destination: o.Destination}
		f.routes = append(f.routes, rt)
		return &rt, nil
	}
	f.m.DeleteRouteFn = func(_ context.Context, _, _, id string) error {
		f.gone = append(f.gone, id)
		for i, rt := range f.routes {
			if rt.ID == id {
				f.routes = append(f.routes[:i], f.routes[i+1:]...)
				break
			}
		}
		return nil
	}
	return f
}

func gwOf(vpn *v1alpha1.VPCSiteVPN) *vpc.VPNGateway {
	return &vpc.VPNGateway{ID: "gw-1", Name: "gw", Mode: vpn.Spec.Mode, Zone: "z1", Status: "stable"}
}

func stateOf(vpn *v1alpha1.VPCSiteVPN, name string) v1alpha1.VPNConnectionStatus {
	for _, c := range vpn.Status.Connections {
		if c.Name == name {
			return c
		}
	}
	return v1alpha1.VPNConnectionStatus{}
}

func twoConns() *v1alpha1.VPCSiteVPN {
	vpn := siteVPN()
	vpn.Spec.RoutingTableID = "rt-1"
	vpn.Spec.Connections = append(vpn.Spec.Connections, conn("branch", "203.0.113.20", "192.168.5.0/24"))
	return vpn
}

func TestEnsureConnections_CreatesOnePerSpecEntryWithThePSKFromTheSecret(t *testing.T) {
	f := newConnFixture(pskSecret())
	vpn := twoConns()

	if err := f.r.ensureConnections(context.Background(), vpn, gwOf(vpn)); err != nil {
		t.Fatal(err)
	}

	if len(f.created) != 2 {
		t.Fatalf("want 2 connections created, got %d", len(f.created))
	}
	for _, o := range f.created {
		if o.PSK != testPSK || !o.AdminStateUp || o.Mode != "route" {
			t.Errorf("bad create options: %+v", o)
		}
		if !vpc.HasGeneratedName(o.Name, testCluster) {
			t.Errorf("connection name %q is not generated", o.Name)
		}
	}
}

func TestEnsureConnections_MissingSecretWaitsAndSaysSo(t *testing.T) {
	f := newConnFixture(pskSecret())
	vpn := twoConns()
	vpn.Spec.Connections[0].PSKRef = &v1alpha1.SecretKeyRef{Name: "absent", Key: "key"}

	if err := f.r.ensureConnections(context.Background(), vpn, gwOf(vpn)); err != nil {
		t.Fatal(err)
	}

	hq := stateOf(vpn, "hq")
	if hq.State != "Down" || !strings.Contains(hq.Message, `"absent"`) {
		t.Fatalf("want hq Down naming the Secret, got %+v", hq)
	}
	if len(f.created) != 1 || f.created[0].PeerAddress != "203.0.113.20" {
		t.Fatalf("only branch should be created, got %+v", f.created)
	}
	if got := stateOf(vpn, "branch"); got.Message != "" {
		t.Fatalf("branch must be unaffected, got %+v", got)
	}
}

func TestEnsureConnections_PSKNeverAppearsInStatusOrEvents(t *testing.T) {
	f := newConnFixture(pskSecret())
	vpn := twoConns()
	if err := f.r.ensureConnections(context.Background(), vpn, gwOf(vpn)); err != nil {
		t.Fatal(err)
	}
	// A connection that comes up raises an event.
	for i := range f.conns {
		f.conns[i].Status = "up"
	}
	if err := f.r.ensureConnections(context.Background(), vpn, gwOf(vpn)); err != nil {
		t.Fatal(err)
	}

	raw, _ := json.Marshal(vpn.Status)
	if strings.Contains(string(raw), testPSK) {
		t.Fatal("the PSK is in status")
	}
	close(f.events.Events)
	seen := 0
	for e := range f.events.Events {
		seen++
		if strings.Contains(e, testPSK) {
			t.Fatalf("the PSK is in an event: %s", e)
		}
	}
	if seen == 0 {
		t.Fatal("expected a ConnectionUp event, so this test can tell")
	}
}

func TestEnsureConnections_DisabledSetsAdminStateDownAndDeletesRoutes(t *testing.T) {
	f := newConnFixture(pskSecret())
	vpn := twoConns()
	ctx := context.Background()
	if err := f.r.ensureConnections(ctx, vpn, gwOf(vpn)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.r.ensureRoutes(ctx, vpn, gwOf(vpn), f.conns); err != nil {
		t.Fatal(err)
	}
	vpn.Status.RouteIDs = []string{f.routes[0].ID, f.routes[1].ID}
	off := false
	vpn.Spec.Connections[0].Enabled = &off

	if err := f.r.ensureConnections(ctx, vpn, gwOf(vpn)); err != nil {
		t.Fatal(err)
	}
	ids, err := f.r.ensureRoutes(ctx, vpn, gwOf(vpn), f.conns)
	if err != nil {
		t.Fatal(err)
	}

	var hqID string
	for _, c := range f.conns {
		if c.Name == f.r.connectionName(vpn, "hq") {
			hqID = c.ID
		}
	}
	if up, ok := f.adminSet[hqID]; !ok || up {
		t.Fatalf("hq should be set administratively down, got %v", f.adminSet)
	}
	if got := stateOf(vpn, "hq"); got.State != "Disabled" {
		t.Fatalf("want hq Disabled, got %+v", got)
	}
	if len(f.gone) != 1 || len(ids) != 1 {
		t.Fatalf("want hq's one route deleted and one kept, deleted=%v kept=%v", f.gone, ids)
	}
}

func TestEnsureConnections_ReenableCreatesTheRoutesAgain(t *testing.T) {
	f := newConnFixture(pskSecret())
	vpn := twoConns()
	off := false
	vpn.Spec.Connections[0].Enabled = &off
	ctx := context.Background()
	if err := f.r.ensureConnections(ctx, vpn, gwOf(vpn)); err != nil {
		t.Fatal(err)
	}
	if ids, _ := f.r.ensureRoutes(ctx, vpn, gwOf(vpn), f.conns); len(ids) != 1 {
		t.Fatalf("while disabled only branch has a route, got %v", ids)
	}

	vpn.Spec.Connections[0].Enabled = nil // nil means enabled
	if err := f.r.ensureConnections(ctx, vpn, gwOf(vpn)); err != nil {
		t.Fatal(err)
	}
	ids, err := f.r.ensureRoutes(ctx, vpn, gwOf(vpn), f.conns)
	if err != nil {
		t.Fatal(err)
	}

	if len(ids) != 2 {
		t.Fatalf("want both routes after re-enable, got %v", ids)
	}
	for _, c := range f.conns {
		if !c.AdminStateUp {
			t.Errorf("connection %s still administratively down", c.Name)
		}
	}
}

func TestEnsureConnections_ChangedPeerAddressReplacesTheConnection(t *testing.T) {
	f := newConnFixture(pskSecret())
	vpn := siteVPN()
	vpn.Spec.RoutingTableID = "rt-1"
	ctx := context.Background()
	if err := f.r.ensureConnections(ctx, vpn, gwOf(vpn)); err != nil {
		t.Fatal(err)
	}
	old := f.conns[0].ID
	vpn.Spec.Connections[0].PeerAddress = "198.51.100.7"

	if err := f.r.ensureConnections(ctx, vpn, gwOf(vpn)); err != nil {
		t.Fatal(err)
	}

	if len(f.deleted) != 1 || f.deleted[0] != old {
		t.Fatalf("want the old connection deleted, got %v", f.deleted)
	}
	if len(f.conns) != 1 || f.conns[0].PeerAddress != "198.51.100.7" {
		t.Fatalf("want one connection to the new peer, got %+v", f.conns)
	}
}

func TestEnsureRoutes_RouteMode_UsesTheConnectionIDAsNextHopInTheNamedEgressTable(t *testing.T) {
	f := newConnFixture(pskSecret())
	vpn := siteVPN()
	vpn.Spec.RoutingTableID = "rt-1"
	var table string
	f.m.CreateRouteFn = func(_ context.Context, _, rt string, o vpc.CreateRouteOptions) (*vpc.Route, error) {
		table = rt
		f.newRoute = append(f.newRoute, o)
		return &vpc.Route{ID: "route-1", Name: o.Name}, nil
	}
	conns := []vpc.VPNConnection{{ID: "vc-1", Name: f.r.connectionName(vpn, "hq")}}

	if _, err := f.r.ensureRoutes(context.Background(), vpn, gwOf(vpn), conns); err != nil {
		t.Fatal(err)
	}

	if table != "rt-1" || len(f.newRoute) != 1 {
		t.Fatalf("want one route in rt-1, got table=%q routes=%d", table, len(f.newRoute))
	}
	o := f.newRoute[0]
	if o.NextHopVPNConnectionID != "vc-1" || o.NextHopIP != "" || o.Destination != "192.168.0.0/24" || o.Action != "deliver" || o.Zone != "z1" {
		t.Fatalf("bad route: %+v", o)
	}
}

func TestEnsureRoutes_PolicyMode_CreatesNoRoutes(t *testing.T) {
	f := newConnFixture(pskSecret())
	vpn := siteVPN()
	vpn.Spec.Mode = "policy"
	conns := []vpc.VPNConnection{{ID: "vc-1", Name: f.r.connectionName(vpn, "hq")}}

	ids, err := f.r.ensureRoutes(context.Background(), vpn, gwOf(vpn), conns)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 0 || f.m.CallCount("CreateRoute") != 0 {
		t.Fatalf("policy mode must create no routes, got %v", ids)
	}
}

func TestEnsureRoutes_RouteNamesAreGeneratedAndRecordedByID(t *testing.T) {
	f := newConnFixture(pskSecret())
	vpn := siteVPN()
	vpn.Spec.RoutingTableID = "rt-1"
	conns := []vpc.VPNConnection{{ID: "vc-1", Name: f.r.connectionName(vpn, "hq")}}
	ctx := context.Background()

	ids, err := f.r.ensureRoutes(ctx, vpn, gwOf(vpn), conns)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != f.routes[0].ID || !vpc.HasGeneratedName(f.routes[0].Name, testCluster) {
		t.Fatalf("want one generated route recorded by ID, got ids=%v routes=%+v", ids, f.routes)
	}

	again, err := f.r.ensureRoutes(ctx, vpn, gwOf(vpn), conns)
	if err != nil || len(again) != 1 || f.m.CallCount("CreateRoute") != 1 {
		t.Fatalf("a second run must find the route by name, got %v creates=%d err=%v", again, f.m.CallCount("CreateRoute"), err)
	}
}

func TestPruneConnections_DeletesOnlyAGeneratedConnectionThatLeftTheSpec(t *testing.T) {
	f := newConnFixture(pskSecret())
	vpn := siteVPN()
	conns := []vpc.VPNConnection{
		{ID: "vc-keep", Name: f.r.connectionName(vpn, "hq")},
		{ID: "vc-gone", Name: f.r.connectionName(vpn, "old-site")},
		{ID: "vc-foreign", Name: "someone-elses"},
	}
	f.conns = conns

	if err := f.r.pruneConnections(context.Background(), vpn, gwOf(vpn), conns); err != nil {
		t.Fatal(err)
	}

	if len(f.deleted) != 1 || f.deleted[0] != "vc-gone" {
		t.Fatalf("want only vc-gone deleted, got %v", f.deleted)
	}
}

func TestEnsureConnections_ASecretWithoutTheOptInLabelIsNotRead(t *testing.T) {
	plain := pskSecret()
	plain.Labels = nil
	plain.Data["key"] = []byte("some-other-credential")
	f := newConnFixture(plain)
	vpn := siteVPN()

	if err := f.r.ensureConnections(context.Background(), vpn, gwOf(vpn)); err != nil {
		t.Fatal(err)
	}

	if len(f.created) != 0 {
		t.Fatal("a Secret that did not opt in must never reach the peer")
	}
	got := stateOf(vpn, "hq")
	if got.State != "Down" || !strings.Contains(got.Message, annotations.PSKSecretLabel) {
		t.Fatalf("want the connection waiting and naming the label, got %+v", got)
	}
}

func otherVPN() *v1alpha1.VPCSiteVPN {
	v := siteVPN()
	v.Name = "other"
	return v
}

func TestPruneConnections_NeverTouchesAnotherObjectsConnections(t *testing.T) {
	f := newConnFixture(pskSecret())
	vpn := siteVPN()
	conns := []vpc.VPNConnection{
		{ID: "vc-mine", Name: f.r.connectionName(vpn, "hq")},
		{ID: "vc-theirs", Name: f.r.connectionName(otherVPN(), "hq")},
	}
	f.conns = conns

	if err := f.r.pruneConnections(context.Background(), vpn, gwOf(vpn), conns); err != nil {
		t.Fatal(err)
	}

	if len(f.deleted) != 0 {
		t.Fatalf("a connection of another VPCSiteVPN on a shared gateway must stay, deleted %v", f.deleted)
	}
}

func TestEnsureConnections_OneRefusedConnectionDoesNotStopTheOthers(t *testing.T) {
	f := newConnFixture(pskSecret())
	vpn := twoConns()
	good := f.m.CreateVPNConnectionFn
	f.m.CreateVPNConnectionFn = func(ctx context.Context, gw string, o vpc.CreateVPNConnectionOptions) (*vpc.VPNConnection, error) {
		if o.PeerAddress == "203.0.113.10" {
			return nil, errors.New("VPC API: psk " + o.PSK + " is too short")
		}
		return good(ctx, gw, o)
	}

	if err := f.r.ensureConnections(context.Background(), vpn, gwOf(vpn)); err != nil {
		t.Fatalf("one refused connection must not fail the pass: %v", err)
	}

	hq := stateOf(vpn, "hq")
	if hq.State != "Down" || !strings.Contains(hq.Message, "too short") || strings.Contains(hq.Message, testPSK) {
		t.Fatalf("want hq Down with the reason and no key, got %+v", hq)
	}
	if len(f.created) != 1 || stateOf(vpn, "branch").ID == "" {
		t.Fatalf("branch must still be created, got %+v", f.created)
	}
}

// setKey changes the key in the Secret the connections read.
func (f *connFixture) setKey(t *testing.T, key string) {
	t.Helper()
	sec := &corev1.Secret{}
	if err := f.r.Get(context.Background(), types.NamespacedName{Namespace: "ns", Name: "psk"}, sec); err != nil {
		t.Fatal(err)
	}
	sec.Data["key"] = []byte(key)
	if err := f.r.Update(context.Background(), sec); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureConnections_AChangedKeyIsPatchedInPlace(t *testing.T) {
	f := newConnFixture(pskSecret())
	vpn := siteVPN()
	ctx := context.Background()
	if err := f.r.ensureConnections(ctx, vpn, gwOf(vpn)); err != nil {
		t.Fatal(err)
	}
	id := f.conns[0].ID
	f.setKey(t, "a-new-key")

	if err := f.r.ensureConnections(ctx, vpn, gwOf(vpn)); err != nil {
		t.Fatal(err)
	}

	if f.pskSet[id] != "a-new-key" {
		t.Fatalf("want the new key patched onto %s, got %v", id, f.pskSet)
	}
	if len(f.deleted) != 0 || len(f.created) != 1 {
		t.Fatalf("a key change must not rebuild the connection, deleted=%v created=%d", f.deleted, len(f.created))
	}
	select {
	case ev := <-f.events.Events:
		if !strings.Contains(ev, "KeyChanged") || strings.Contains(ev, "a-new-key") {
			t.Fatalf("want a KeyChanged event that does not carry the key, got %q", ev)
		}
	default:
		t.Fatal("want a KeyChanged event")
	}
}

func TestEnsureConnections_ASameKeyIsNotPatched(t *testing.T) {
	f := newConnFixture(pskSecret())
	vpn := siteVPN()
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if err := f.r.ensureConnections(ctx, vpn, gwOf(vpn)); err != nil {
			t.Fatal(err)
		}
	}
	if f.m.CallCount("SetVPNConnectionPSK") != 0 {
		t.Fatal("an unchanged key must not be sent to VPC again")
	}
}

func TestEnsureConnections_AMissingSecretLeavesALiveConnectionAlone(t *testing.T) {
	f := newConnFixture(pskSecret())
	vpn := siteVPN()
	ctx := context.Background()
	if err := f.r.ensureConnections(ctx, vpn, gwOf(vpn)); err != nil {
		t.Fatal(err)
	}
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "psk", Namespace: "ns"}}
	if err := f.r.Delete(ctx, sec); err != nil {
		t.Fatal(err)
	}

	if err := f.r.ensureConnections(ctx, vpn, gwOf(vpn)); err != nil {
		t.Fatal(err)
	}

	if f.m.CallCount("SetVPNConnectionPSK") != 0 || len(f.deleted) != 0 {
		t.Fatal("a Secret that is gone must not touch a live connection")
	}
}

func TestEnsureConnections_ARefusedKeyChangeKeepsTheConnectionAndHidesTheKey(t *testing.T) {
	f := newConnFixture(pskSecret())
	vpn := siteVPN()
	ctx := context.Background()
	if err := f.r.ensureConnections(ctx, vpn, gwOf(vpn)); err != nil {
		t.Fatal(err)
	}
	f.setKey(t, "too-short")
	f.m.SetVPNConnectionPSKFn = func(_ context.Context, _, _, psk string) (*vpc.VPNConnection, error) {
		return nil, errors.New("VPC API: psk " + psk + " is too short")
	}

	if err := f.r.ensureConnections(ctx, vpn, gwOf(vpn)); err != nil {
		t.Fatal(err)
	}

	st := stateOf(vpn, "hq")
	if !strings.Contains(st.Message, "key") || strings.Contains(st.Message, "too-short") {
		t.Fatalf("want a message about the key without its value, got %q", st.Message)
	}
	if len(f.deleted) != 0 {
		t.Fatal("a refused key change must not delete the connection")
	}
}

func TestEnsureConnections_AConnectionWhoseKeyVPCDidNotReportIsNotPatched(t *testing.T) {
	f := newConnFixture(pskSecret())
	vpn := siteVPN()
	ctx := context.Background()
	if err := f.r.ensureConnections(ctx, vpn, gwOf(vpn)); err != nil {
		t.Fatal(err)
	}
	f.conns[0].PSK = ""

	if err := f.r.ensureConnections(ctx, vpn, gwOf(vpn)); err != nil {
		t.Fatal(err)
	}

	if f.m.CallCount("SetVPNConnectionPSK") != 0 {
		t.Fatal("with no key to compare, the key must not be re-sent on every pass")
	}
}
