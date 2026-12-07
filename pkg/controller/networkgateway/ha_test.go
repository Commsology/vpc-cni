package networkgateway

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// fakeMembers stands in for the agents in the two router pods.
type fakeMembers struct {
	mu      sync.Mutex
	health  map[string]error // by pod IP; absent means healthy
	refuse  map[string]bool  // by pod IP: SetRole answers "not accepted"
	roleErr map[string]error
	roles   map[string]roleCall // what each agent last accepted
	calls   []roleCall
	probes  []string          // pod IPs Health was called with
	reads   []string          // pod IPs Role was called with
	peers   []roleCall        // SetPeer calls: IP is the member told, Role holds the peer address
	leases  map[string]string // by "<ip>/<iface>": lease file content
	puts    []roleCall        // PutLeases calls: IP, Role holds "<iface>=<data>"

	hold    chan struct{} // when set, Health waits for it to be closed
	entered chan struct{} // when set, Health sends on it as it starts to wait
}

type roleCall struct {
	IP, Role string
	Epoch    int64
}

func newFakeMembers() *fakeMembers {
	return &fakeMembers{health: map[string]error{}, refuse: map[string]bool{}, roleErr: map[string]error{},
		roles: map[string]roleCall{ipA: {ipA, "active", 0}, ipB: {ipB, "standby", 0}}, leases: map[string]string{}}
}

func (f *fakeMembers) Health(_ context.Context, ip string) error {
	if f.hold != nil {
		f.entered <- struct{}{}
		<-f.hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.probes = append(f.probes, ip)
	return f.health[ip]
}

func (f *fakeMembers) SetRole(_ context.Context, ip, role string, epoch int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, roleCall{ip, role, epoch})
	if err := f.roleErr[ip]; err != nil {
		return false, err
	}
	if f.refuse[ip] {
		return false, nil
	}
	f.roles[ip] = roleCall{ip, role, epoch}
	return true, nil
}

// Role answers what the agent would: the role and epoch it last accepted.
func (f *fakeMembers) Role(_ context.Context, ip string) (string, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, ip)
	if err := f.health[ip]; err != nil {
		return "", 0, err
	}
	r := f.roles[ip]
	return r.Role, r.Epoch, nil
}

func (f *fakeMembers) promotions() []roleCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []roleCall
	for _, c := range f.calls {
		if c.Role == "active" {
			out = append(out, c)
		}
	}
	return out
}

const (
	ipA = "172.30.0.4" // member 0's pod
	ipB = "172.30.0.5" // member 1's pod
)

// haFailoverRig is a gateway whose two members are up and ready, with a
// floating IP on member 0's VNI and one route on each routing table.
type haFailoverRig struct {
	r       *Reconciler
	cl      client.Client
	vpc     *vpc.MockClient
	members *fakeMembers
	gw      *v1alpha1.VPCNetworkGateway
	deletes []string // pod names deleted, with grace period 0 noted as "!0"
	fipTo   []string // targets the floating IP was bound to
	moved   []string // "<routeID>-><nextHop>"
}

func newFailoverRig(t *testing.T) *haFailoverRig {
	t.Helper()
	gw := uplinkGateway("gw", "ns", &v1alpha1.GatewayHA{Mode: "ActiveStandby"})
	gw.UID = "uid-gw"
	gw.Spec.Uplink.FloatingIP = &v1alpha1.GatewayFloatingIP{Enabled: true}
	gw.Status.Phase = "Ready"
	gw.Status.HighAvailability = &v1alpha1.GatewayHAStatus{ActiveMember: 0, StandbyReady: true, Members: []v1alpha1.HAMember{
		{Index: 0, Role: "Active", Ready: true, PodName: "vng-gw", PodIP: ipA, UplinkVNIID: "vni-a", UplinkIP: "10.240.2.4"},
		{Index: 1, Role: "Standby", Ready: true, PodName: "vngb-gw", PodIP: ipB, UplinkVNIID: "vni-b", UplinkIP: "10.240.2.5"},
	}}
	gw.Status.UplinkVNIID, gw.Status.UplinkIP, gw.Status.PodName, gw.Status.PodIP, gw.Status.PodReady = "vni-a", "10.240.2.4", "vng-gw", ipA, true
	gw.Status.FloatingIPID, gw.Status.FloatingIP = "fip-1", "150.1.1.1"
	gw.Status.VPCRouteIDs = []string{"route-1"}
	gw.Status.IngressRoutingTableID = "rt-ingress"

	mk := func(name, ip, node string) *corev1.Pod {
		yes := true
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", Labels: map[string]string{"vpc.rovs.ibm.com/managed-by": "networkgateway"},
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "vpc.rovs.ibm.com/v1alpha1", Kind: "VPCNetworkGateway", Name: "gw", UID: "uid-gw", Controller: &yes}}},
			Spec:   corev1.PodSpec{NodeName: node},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: ip},
		}
	}
	node := func(n string) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: n, Labels: map[string]string{"node-role.kubernetes.io/worker": ""}},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}
	}
	rig := &haFailoverRig{gw: gw, members: newFakeMembers(), vpc: vpc.NewMockClient()}
	funcs := interceptor.Funcs{Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
		o := &client.DeleteOptions{}
		o.ApplyOptions(opts)
		tag := obj.GetName()
		if o.GracePeriodSeconds != nil && *o.GracePeriodSeconds == 0 {
			tag += "!0"
		}
		rig.deletes = append(rig.deletes, tag)
		return c.Delete(ctx, obj, opts...)
	}}
	scheme := rovsTestScheme()
	rig.cl = fake.NewClientBuilder().WithScheme(scheme).WithObjects(gw, mk("vng-gw", ipA, "node-a"), mk("vngb-gw", ipB, "node-b"), node("node-a"), node("node-b")).
		WithStatusSubresource(gw).WithInterceptorFuncs(funcs).Build()

	rig.vpc.GetFloatingIPFn = func(_ context.Context, id string) (*vpc.FloatingIP, error) {
		target := "vni-a"
		if n := len(rig.fipTo); n > 0 {
			target = rig.fipTo[n-1]
		}
		return &vpc.FloatingIP{ID: id, Address: "150.1.1.1", Target: target}, nil
	}
	rig.vpc.UpdateFloatingIPFn = func(_ context.Context, id string, o vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		rig.fipTo = append(rig.fipTo, o.TargetID)
		return &vpc.FloatingIP{ID: id, Target: o.TargetID}, nil
	}
	rig.vpc.ListRoutingTablesFn = defaultRoutingTableMock(t)
	hop := map[string]string{"route-1": "10.240.2.4", "route-p": "10.240.2.4"}
	rig.vpc.ListRoutesFn = func(_ context.Context, _, rt string) ([]vpc.Route, error) {
		if rt == "rt-ingress" {
			return []vpc.Route{{ID: "route-p", NextHop: hop["route-p"]}}, nil
		}
		return []vpc.Route{{ID: "route-1", NextHop: hop["route-1"]}, {ID: "route-other", NextHop: "10.240.2.99"}}, nil
	}
	rig.vpc.UpdateRouteFn = func(_ context.Context, _, _, id string, o vpc.UpdateRouteOptions) (*vpc.Route, error) {
		hop[id] = o.NextHopIP
		rig.moved = append(rig.moved, id+"->"+o.NextHopIP)
		return &vpc.Route{ID: id, NextHop: o.NextHopIP}, nil
	}
	rig.r = &Reconciler{Client: rig.cl, Scheme: scheme, VPC: rig.vpc, ClusterID: "cluster-abc", VPCID: "vpc-123", Zone: "eu-de-1",
		MemberClient: rig.members, GatewayImage: testRouterImage}
	return rig
}

// beat runs one heartbeat: reload the gateway, then reconcileHA.
func (g *haFailoverRig) beat(t *testing.T) {
	t.Helper()
	gw := &v1alpha1.VPCNetworkGateway{}
	if err := g.cl.Get(context.Background(), types.NamespacedName{Name: "gw", Namespace: "ns"}, gw); err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.reconcileHA(context.Background(), gw); err != nil {
		t.Fatalf("reconcileHA: %v", err)
	}
	g.gw = gw
}

func (g *haFailoverRig) status(t *testing.T) *v1alpha1.VPCNetworkGateway {
	t.Helper()
	gw := &v1alpha1.VPCNetworkGateway{}
	if err := g.cl.Get(context.Background(), types.NamespacedName{Name: "gw", Namespace: "ns"}, gw); err != nil {
		t.Fatal(err)
	}
	return gw
}

func (g *haFailoverRig) beats(t *testing.T, n int) {
	for i := 0; i < n; i++ {
		g.beat(t)
	}
}

func TestHA_HealthyPairChangesNothing(t *testing.T) {
	rig := newFailoverRig(t)
	rig.beats(t, 5)
	ha := rig.status(t).Status.HighAvailability
	if ha.ActiveMember != 0 || ha.Epoch != 0 || !ha.StandbyReady {
		t.Errorf("a healthy pair stays as it is: %+v", ha)
	}
	if len(rig.deletes) != 0 || len(rig.fipTo) != 0 {
		t.Errorf("nothing is deleted or moved: deletes %v fip %v", rig.deletes, rig.fipTo)
	}
}

func TestHA_PromotesStandbyWhenActiveProbeFails(t *testing.T) {
	rig := newFailoverRig(t)
	rig.members.health[ipA] = fmt.Errorf("connection refused")
	rig.beats(t, 2)
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 0 {
		t.Fatalf("two misses are below the threshold of three, active member = %d", got)
	}
	rig.beat(t)
	st := rig.status(t)
	ha := st.Status.HighAvailability
	if ha.ActiveMember != 1 || ha.Epoch != 1 || ha.LastFailoverReason != "ProbeFailed" {
		t.Errorf("member 1 takes over at epoch 1 for ProbeFailed: %+v", ha)
	}
	if st.Status.UplinkVNIID != "vni-b" || st.Status.UplinkIP != "10.240.2.5" || st.Status.PodName != "vngb-gw" {
		t.Errorf("the flat status now describes member 1: %+v", st.Status)
	}
	if p := rig.members.promotions(); len(p) == 0 || p[0].IP != ipB || p[0].Epoch != 1 {
		t.Errorf("member 1's agent is told to become active at epoch 1, got %+v", p)
	}
	if ha.FailoverStage != "" {
		t.Errorf("a finished failover leaves no stage, got %q", ha.FailoverStage)
	}
}

func TestHA_DoesNotFailOverWhenNeitherMemberReachable(t *testing.T) {
	rig := newFailoverRig(t)
	rig.members.health[ipA] = fmt.Errorf("timeout")
	rig.members.health[ipB] = fmt.Errorf("timeout")
	rig.beats(t, 6)
	st := rig.status(t)
	if ha := st.Status.HighAvailability; ha.ActiveMember != 0 || ha.Epoch != 0 {
		t.Errorf("the operator cannot tell its own partition from a dead gateway, so it must not move anything: %+v", ha)
	}
	if len(rig.members.promotions()) != 0 || len(rig.deletes) != 0 || len(rig.fipTo) != 0 {
		t.Errorf("no orders, no deletes, no VPC change: roles %v deletes %v fip %v", rig.members.promotions(), rig.deletes, rig.fipTo)
	}
	var msg string
	for _, c := range st.Status.Conditions {
		if c.Type == "Degraded" {
			msg = c.Message
		}
	}
	if !strings.Contains(msg, "cannot reach gateway members") {
		t.Errorf("status must say the operator cannot reach the members, got %q", msg)
	}
}

func TestHA_EpochOnlyGoesUp(t *testing.T) {
	rig := newFailoverRig(t)
	// The second failover comes after the flap window that spaces probe failures.
	clock := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	rig.r.Now = func() time.Time { return clock }
	rig.members.health[ipA] = fmt.Errorf("down")
	rig.beats(t, 3) // member 1 active, epoch 1
	delete(rig.members.health, ipA)
	rig.members.health[ipB] = fmt.Errorf("down")
	// Member 0's pod was force-deleted; the operator recreates it. Bring a pod back.
	yes := true
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "vng-gw", Namespace: "ns", OwnerReferences: []metav1.OwnerReference{{APIVersion: "vpc.rovs.ibm.com/v1alpha1", Kind: "VPCNetworkGateway", Name: "gw", UID: "uid-gw", Controller: &yes}}},
		Spec: corev1.PodSpec{NodeName: "node-a"}, Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: ipA}}
	if err := rig.cl.Create(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	gw := rig.status(t)
	gw.Status.HighAvailability.Members[0].PodIP, gw.Status.HighAvailability.Members[0].Ready, gw.Status.HighAvailability.Members[0].Role = ipA, true, "Standby"
	if err := rig.cl.Status().Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(6 * time.Minute)
	rig.beats(t, 3) // member 0 active again
	ha := rig.status(t).Status.HighAvailability
	if ha.ActiveMember != 0 || ha.Epoch != 2 {
		t.Errorf("back to member 0 at epoch 2: %+v", ha)
	}
	last := int64(0)
	for _, c := range rig.members.promotions() {
		if c.Epoch < last {
			t.Errorf("an order went out with a lower epoch (%d after %d)", c.Epoch, last)
		}
		last = c.Epoch
	}
}

func TestHA_FloatingIPRebindsToNewActiveVNI(t *testing.T) {
	rig := newFailoverRig(t)
	rig.members.health[ipA] = fmt.Errorf("down")
	rig.beats(t, 3)
	if len(rig.fipTo) != 1 || rig.fipTo[0] != "vni-b" {
		t.Errorf("the floating IP is bound to member 1's VNI once, got %v", rig.fipTo)
	}
}

func TestHA_RoutesAndPARIngressRouteFollowActive(t *testing.T) {
	rig := newFailoverRig(t)
	rig.members.health[ipA] = fmt.Errorf("down")
	rig.beats(t, 3)
	want := map[string]bool{"route-1->10.240.2.5": true, "route-p->10.240.2.5": true}
	for _, m := range rig.moved {
		delete(want, m)
	}
	if len(want) != 0 {
		t.Errorf("routes not moved: %v (moved: %v)", want, rig.moved)
	}
	for _, m := range rig.moved {
		if strings.HasPrefix(m, "route-other") {
			t.Errorf("a route that did not point at the old member must stay: %v", rig.moved)
		}
	}
}

func TestHA_ForceDeletesOldActivePod(t *testing.T) {
	rig := newFailoverRig(t)
	rig.members.health[ipA] = fmt.Errorf("down")
	rig.beats(t, 3)
	found := false
	for _, d := range rig.deletes {
		if d == "vng-gw!0" {
			found = true
		}
		if d == "vngb-gw" || d == "vng-gw-1!0" {
			t.Errorf("the new active pod must not be deleted: %v", rig.deletes)
		}
	}
	if !found {
		t.Errorf("the old active pod is deleted with grace period 0, got %v", rig.deletes)
	}
}

func TestHA_VPCFailureKeepsOldVNIAndRetries(t *testing.T) {
	rig := newFailoverRig(t)
	rig.members.health[ipA] = fmt.Errorf("down")
	failing := true
	rig.vpc.UpdateFloatingIPFn = func(_ context.Context, id string, o vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		if failing {
			return nil, fmt.Errorf("VPC API rate limited")
		}
		rig.fipTo = append(rig.fipTo, o.TargetID)
		return &vpc.FloatingIP{ID: id, Target: o.TargetID}, nil
	}
	rig.vpc.DeleteVNIFn = func(context.Context, string) error {
		t.Error("the old active's VNI must not be touched during a failover")
		return nil
	}
	rig.beats(t, 3)
	st := rig.status(t)
	if st.Status.HighAvailability.FailoverStage != "VPC" {
		t.Errorf("the VPC half is unfinished, stage = %q", st.Status.HighAvailability.FailoverStage)
	}
	var msg string
	for _, c := range st.Status.Conditions {
		if c.Type == "Degraded" {
			msg = c.Message
		}
	}
	if !strings.Contains(msg, "FailoverIncomplete") {
		t.Errorf("status says what is missing, got %q", msg)
	}
	if st.Status.HighAvailability.ActiveMember != 1 {
		t.Errorf("the segment half already moved: member 1 is active")
	}
	failing = false
	rig.beat(t)
	st = rig.status(t)
	if st.Status.HighAvailability.FailoverStage != "" || len(rig.fipTo) != 1 || rig.fipTo[0] != "vni-b" {
		t.Errorf("the retry finishes the VPC half: stage %q fip %v", st.Status.HighAvailability.FailoverStage, rig.fipTo)
	}
	if st.Status.HighAvailability.Epoch != 1 {
		t.Errorf("a retry is not a second failover, epoch = %d", st.Status.HighAvailability.Epoch)
	}
}

func TestHA_ResumesAfterOperatorRestartWithoutSecondFailover(t *testing.T) {
	rig := newFailoverRig(t)
	rig.members.health[ipA] = fmt.Errorf("down")
	rig.vpc.UpdateFloatingIPFn = func(context.Context, string, vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		return nil, fmt.Errorf("API down")
	}
	rig.beats(t, 3) // dies in the VPC half, as an operator crash would leave it

	// A new operator: no memory of misses or timers, only the status.
	fresh := newFailoverRig(t)
	gw := rig.status(t)
	fresh.members.health[ipA] = fmt.Errorf("down")
	restarted := &Reconciler{Client: rig.cl, Scheme: rig.r.Scheme, VPC: fresh.vpc, ClusterID: "cluster-abc", VPCID: "vpc-123", Zone: "eu-de-1",
		MemberClient: fresh.members, GatewayImage: testRouterImage}
	if _, err := restarted.reconcileHA(context.Background(), gw); err != nil {
		t.Fatalf("reconcileHA: %v", err)
	}
	got := rig.status(t).Status.HighAvailability
	if got.Epoch != 1 || got.ActiveMember != 1 || got.FailoverStage != "" {
		t.Errorf("the new operator finishes the unfinished failover and does not start another: %+v", got)
	}
	if len(fresh.fipTo) != 1 || fresh.fipTo[0] != "vni-b" {
		t.Errorf("the floating IP follows the active member, got %v", fresh.fipTo)
	}
}

func TestHA_NoSecondFailoverWhileTheOldPodIsRecreated(t *testing.T) {
	rig := newFailoverRig(t)
	rig.members.health[ipA] = fmt.Errorf("down")
	rig.beats(t, 3)
	rig.beats(t, 5) // member 0 has no pod yet; member 1 is healthy and active
	if ha := rig.status(t).Status.HighAvailability; ha.Epoch != 1 || ha.ActiveMember != 1 {
		t.Errorf("a lost standby is not a reason to move: %+v", ha)
	}
	if ha := rig.status(t).Status.HighAvailability; ha.StandbyReady {
		t.Errorf("with no standby pod the gateway says so: %+v", ha)
	}
	var gone corev1.Pod
	if err := rig.cl.Get(context.Background(), types.NamespacedName{Name: "vng-gw", Namespace: "ns"}, &gone); !apierrors.IsNotFound(err) {
		t.Errorf("the old pod stays deleted until the member loop recreates it, err = %v", err)
	}
}

func TestHA_AMemberReportingANewerEpochRaisesTheOperatorsEpochAndKeepsItsRole(t *testing.T) {
	rig := newFailoverRig(t)
	// Someone reached the active agent and left it standby at a very high epoch.
	rig.members.roles[ipA] = roleCall{ipA, "standby", 99}
	rig.beat(t)
	ha := rig.status(t).Status.HighAvailability
	if ha.Epoch < 99 {
		t.Errorf("a future order must outrank what the member has seen: epoch = %d", ha.Epoch)
	}
	if got := rig.members.roles[ipA]; got.Role != "active" || got.Epoch < 99 {
		t.Errorf("the active member is put back to active above that epoch, got %+v", got)
	}
	if ha.ActiveMember != 0 {
		t.Errorf("tampering is not a reason to fail over: active member = %d", ha.ActiveMember)
	}
}

func TestHA_AForeignPodIsNeitherProbedNorDeleted(t *testing.T) {
	rig := newFailoverRig(t)
	ctx := context.Background()
	old := &corev1.Pod{}
	if err := rig.cl.Get(ctx, types.NamespacedName{Name: "vng-gw", Namespace: "ns"}, old); err != nil {
		t.Fatal(err)
	}
	if err := rig.cl.Delete(ctx, old); err != nil {
		t.Fatal(err)
	}
	rig.deletes = nil
	foreign := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "vng-gw", Namespace: "ns"}, // same name, no controller
		Spec: corev1.PodSpec{NodeName: "node-a"}, Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.9.9.9"}}
	if err := rig.cl.Create(ctx, foreign); err != nil {
		t.Fatal(err)
	}
	probed := false
	rig.members.health["10.9.9.9"] = fmt.Errorf("must not be probed")
	rig.beats(t, 4)
	for _, ip := range rig.members.probes {
		if ip == "10.9.9.9" {
			probed = true
		}
	}
	for _, c := range rig.members.calls {
		if c.IP == "10.9.9.9" {
			probed = true
		}
	}
	if probed {
		t.Error("an address read from a pod this gateway does not control must never be contacted")
	}
	for _, d := range rig.deletes {
		if strings.HasPrefix(d, "vng-gw") && !strings.HasPrefix(d, "vngb") {
			t.Errorf("a pod this gateway does not control must never be deleted, deleted %v", rig.deletes)
		}
	}
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 1 {
		t.Errorf("the active member's pod is not ours, so it counts as gone and the standby takes over: active = %d", got)
	}
}

func reqOf(name, ns string) ctrl.Request {
	return ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: ns}}
}

func TestHA_OrdersGoToThePodTheOperatorCheckedNotToAStatusCopy(t *testing.T) {
	rig := newFailoverRig(t)
	stale := "10.1.1.1" // a copy in status that no longer matches the controlled pod
	gw := rig.status(t)
	gw.Status.HighAvailability.Members[0].PodIP, gw.Status.HighAvailability.Members[1].PodIP = stale, stale
	if err := rig.cl.Status().Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	rig.beats(t, 2) // healthy: roles are read
	rig.members.health[ipA] = fmt.Errorf("down")
	rig.beats(t, 3) // failover: the promotion is sent
	for _, ip := range append(append([]string{}, rig.members.probes...), rig.members.reads...) {
		if ip == stale {
			t.Fatalf("the operator contacted %s, an address from status and not from the pod it checked", stale)
		}
	}
	for _, c := range rig.members.calls {
		if c.IP == stale {
			t.Fatalf("an order went to %s, an address from status and not from the pod it checked", stale)
		}
	}
	if p := rig.members.promotions(); len(p) == 0 || p[0].IP != ipB {
		t.Errorf("the promotion goes to the standby's own pod address, got %+v", p)
	}
}

func (f *fakeMembers) SetPeer(_ context.Context, ip, peer string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.peers = append(f.peers, roleCall{ip, peer, 0})
	return nil
}

func (f *fakeMembers) Leases(_ context.Context, ip, iface string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.leases[ip+"/"+iface]
	return v, ok, nil
}

func (f *fakeMembers) PutLeases(_ context.Context, ip, iface, data string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.puts = append(f.puts, roleCall{ip, iface + "=" + data, 0})
	return nil
}

func TestHA_EachMemberIsToldTheOthersAddressOnceUntilItChanges(t *testing.T) {
	rig := newFailoverRig(t)
	clock := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	rig.r.Now = func() time.Time { return clock }
	rig.beats(t, 3)
	told := map[string]string{}
	for _, p := range rig.members.peers {
		told[p.IP] = p.Role
	}
	if told[ipA] != ipB || told[ipB] != ipA || len(rig.members.peers) != 2 {
		t.Errorf("each member is told the other's address, once: %+v", rig.members.peers)
	}
	// member 1's pod comes back with a new address
	pod := &corev1.Pod{}
	if err := rig.cl.Get(context.Background(), types.NamespacedName{Name: "vngb-gw", Namespace: "ns"}, pod); err != nil {
		t.Fatal(err)
	}
	pod.Status.PodIP = "172.30.0.55"
	if err := rig.cl.Status().Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	rig.members.mu.Lock()
	rig.members.peers = nil
	rig.members.mu.Unlock()
	rig.beat(t)
	got := map[string]string{}
	for _, p := range rig.members.peers {
		got[p.IP] = p.Role
	}
	if got[ipA] != "172.30.0.55" {
		t.Errorf("member 0 is told the new address, got %+v", rig.members.peers)
	}
}

func TestHA_StateSyncOffSendsNoPeerAddress(t *testing.T) {
	rig := newFailoverRig(t)
	gw := rig.status(t)
	gw.Spec.HighAvailability.StateSync = &v1alpha1.HAStateSync{Enabled: false}
	if err := rig.cl.Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	rig.beats(t, 3)
	if len(rig.members.peers) != 0 {
		t.Errorf("no peer addresses with state sync off: %+v", rig.members.peers)
	}
}

func TestHA_LeasesAreCopiedFromTheActiveToTheStandbyEveryFiveSeconds(t *testing.T) {
	rig := newFailoverRig(t)
	gw := rig.status(t)
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	gw.Spec.Networks = []v1alpha1.NetworkAttachment{{Name: "l2", Kind: "ClusterUserDefinedNetwork", Address: "10.99.0.1/24"}}
	if err := rig.cl.Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	rig.members.leases[ipA+"/net2"] = "1700000000 aa:bb:cc:dd:ee:01 10.99.0.50 vm1 *"
	clock := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	rig.r.Now = func() time.Time { return clock }
	rig.beat(t)
	if len(rig.members.puts) != 1 || rig.members.puts[0].IP != ipB || !strings.Contains(rig.members.puts[0].Role, "net2=1700000000 aa:bb:cc:dd:ee:01") {
		t.Fatalf("the standby gets the active's lease file: %+v", rig.members.puts)
	}
	clock = clock.Add(2 * time.Second)
	rig.beat(t)
	if len(rig.members.puts) != 1 {
		t.Errorf("not again inside five seconds: %+v", rig.members.puts)
	}
	clock = clock.Add(4 * time.Second)
	rig.beat(t)
	if len(rig.members.puts) != 2 {
		t.Errorf("again after five seconds: %+v", rig.members.puts)
	}
}

// The console shows "Active on <node>" and the standby's node from the member
// status, so a heartbeat must record the node each member's pod runs on.
func TestHA_HeartbeatRecordsEachMembersNode(t *testing.T) {
	rig := newFailoverRig(t)
	rig.beat(t)
	ha := rig.status(t).Status.HighAvailability
	if ha.Members[0].NodeName != "node-a" || ha.Members[1].NodeName != "node-b" {
		t.Fatalf("members: %+v", ha.Members)
	}
}

// makePodsNew gives both member pods a creation time of five seconds ago.
func (g *haFailoverRig) makePodsNew(t *testing.T) {
	t.Helper()
	for _, name := range []string{"vng-gw", "vngb-gw"} {
		pod := &corev1.Pod{}
		if err := g.cl.Get(context.Background(), types.NamespacedName{Name: name, Namespace: "ns"}, pod); err != nil {
			t.Fatal(err)
		}
		pod.CreationTimestamp = metav1.NewTime(time.Now().Add(-5 * time.Second))
		if err := g.cl.Update(context.Background(), pod); err != nil {
			t.Fatal(err)
		}
	}
}

// A new gateway starts both pods at once. The preferred member is still booting
// when the standby is already up; its missed probes are start-up, not failure,
// and must not hand the role over (the first live run did exactly that).
func TestHA_StartingMemberIsNotFailedOver(t *testing.T) {
	rig := newFailoverRig(t)
	rig.makePodsNew(t)
	rig.members.health[ipA] = fmt.Errorf("connection refused")
	rig.beats(t, 6)
	ha := rig.status(t).Status.HighAvailability
	if ha.ActiveMember != 0 || ha.Epoch != 0 || ha.LastFailoverReason != "" {
		t.Fatalf("a booting active member must keep the role: %+v", ha)
	}
}

// Once a young pod has answered, its next misses are real failures.
func TestHA_YoungMemberThatAnsweredCanStillFail(t *testing.T) {
	rig := newFailoverRig(t)
	rig.makePodsNew(t)
	rig.beat(t) // both answer
	rig.members.health[ipA] = fmt.Errorf("connection refused")
	rig.beats(t, 3)
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 1 {
		t.Fatalf("three misses after it answered fail it over, active member = %d", got)
	}
}

// spec.highAvailability.timing.heartbeatInterval used to have no effect: the
// runner probed every gateway on every tick (review of the HA branch).
func TestHA_TickHonoursTheGatewaysOwnHeartbeatInterval(t *testing.T) {
	rig := newFailoverRig(t)
	gw := &v1alpha1.VPCNetworkGateway{}
	if err := rig.cl.Get(context.Background(), types.NamespacedName{Name: "gw", Namespace: "ns"}, gw); err != nil {
		t.Fatal(err)
	}
	gw.Spec.HighAvailability.Timing = &v1alpha1.HATiming{HeartbeatInterval: metav1.Duration{Duration: 10 * time.Second}}
	if err := rig.cl.Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	rig.r.Now = func() time.Time { return clock }
	hb := &Heartbeat{R: rig.r}
	probes := func() int { return len(rig.members.probes) }

	hb.Tick(context.Background())
	first := probes()
	if first == 0 {
		t.Fatal("the first tick probes the members")
	}
	clock = clock.Add(time.Second)
	hb.Tick(context.Background())
	if probes() != first {
		t.Errorf("one second later is inside the 10 s interval: %d probes became %d", first, probes())
	}
	clock = clock.Add(10 * time.Second)
	hb.Tick(context.Background())
	if probes() == first {
		t.Error("after the interval the members are probed again")
	}
}

// putPodBack recreates a member pod the way the operator does after a failover.
func (g *haFailoverRig) putPodBack(t *testing.T, name, ip, node string) {
	t.Helper()
	yes := true
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", Labels: map[string]string{"vpc.rovs.ibm.com/managed-by": "networkgateway"},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "vpc.rovs.ibm.com/v1alpha1", Kind: "VPCNetworkGateway", Name: "gw", UID: "uid-gw", Controller: &yes}}},
		Spec:   corev1.PodSpec{NodeName: node},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: ip},
	}
	if err := g.cl.Create(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
}

// A fault that fails the active member's readiness but not the standby's (a DNS or
// DHCP service that cannot bind) would move the role back and forth every minute,
// each time moving the floating IP and the routes. Probe-failure failovers are
// therefore spaced by a window; a lost pod or node is not held back.
func TestHA_ProbeFailuresDoNotFlipTheRoleBackAndForth(t *testing.T) {
	rig := newFailoverRig(t)
	clock := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	rig.r.Now = func() time.Time { return clock }

	rig.members.health[ipA] = fmt.Errorf("not ready")
	rig.beats(t, 3)
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 1 {
		t.Fatalf("the first probe failure fails over, active member = %d", got)
	}

	// The old pod is back as a standby and the new active now fails the same way.
	rig.putPodBack(t, "vng-gw", ipA, "node-a")
	delete(rig.members.health, ipA)
	rig.members.health[ipB] = fmt.Errorf("not ready")
	clock = clock.Add(time.Minute)
	rig.beats(t, 4)
	ha := rig.status(t).Status.HighAvailability
	if ha.ActiveMember != 1 || ha.Epoch != 1 {
		t.Fatalf("a second probe failure inside the window must not fail over again: %+v", ha)
	}

	clock = clock.Add(6 * time.Minute)
	rig.beats(t, 4)
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 0 {
		t.Fatalf("outside the window the failure is handled, active member = %d", got)
	}
}

// Issue #140, run 2: a new operator leader (the old one ran on the failed
// worker) has never seen the active pod answer. For a pod younger than
// startupGrace its misses were not counted, so only the node going NotReady
// (about 40 s) ended the wait. A pod the kubelet already reports Ready has
// started; its misses count at once.
func TestRecordProbe_ReadyYoungPodMissesCountOnAFreshOperator(t *testing.T) {
	r := &Reconciler{}
	gw := &v1alpha1.VPCNetworkGateway{ObjectMeta: metav1.ObjectMeta{Name: "gw", Namespace: "ns"}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "vng-gw", UID: "u1", CreationTimestamp: metav1.NewTime(time.Now().Add(-30 * time.Second))},
		Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}}
	var p haProbe
	for i := 0; i < 3; i++ {
		p = r.recordProbe(gw, 0, false, pod)
	}
	if p.misses != 3 {
		t.Errorf("misses = %d, want 3: a Ready pod has started, its probe failures are real", p.misses)
	}
}

func TestRecordProbe_YoungPodNotYetReadyStillGetsItsGrace(t *testing.T) {
	r := &Reconciler{}
	gw := &v1alpha1.VPCNetworkGateway{ObjectMeta: metav1.ObjectMeta{Name: "gw", Namespace: "ns"}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "vng-gw", UID: "u1", CreationTimestamp: metav1.NewTime(time.Now().Add(-30 * time.Second))}}
	if p := r.recordProbe(gw, 0, false, pod); p.misses != 0 {
		t.Errorf("misses = %d, want 0: a booting pod is not failing", p.misses)
	}
}

// failOnceStatus makes the next status update fail with a conflict, as when the
// main reconcile wrote the gateway at the same moment.
type failOnceStatus struct {
	client.Client
	fail *bool
}

func (c failOnceStatus) Status() client.SubResourceWriter {
	return failOnceWriter{c.Client.Status(), c.fail}
}

type failOnceWriter struct {
	client.SubResourceWriter
	fail *bool
}

func (w failOnceWriter) Update(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
	if *w.fail {
		*w.fail = false
		return apierrors.NewConflict(v1alpha1.GroupVersion.WithResource("vpcnetworkgateways").GroupResource(), obj.GetName(), fmt.Errorf("modified"))
	}
	return w.SubResourceWriter.Update(ctx, obj, opts...)
}

// Issue #140: the miss counters were cleared before the promotion was written.
// A conflicting status write then sent the detector back to zero, and the dead
// active had to be noticed all over again (three more beats).
func TestHA_LostStatusWriteDoesNotRestartDetection(t *testing.T) {
	rig := newFailoverRig(t)
	rig.members.health[ipA] = fmt.Errorf("connection refused")
	rig.beats(t, 2)
	fail := true
	rig.r.Client = failOnceStatus{rig.cl, &fail}
	gw := rig.status(t)
	_, _ = rig.r.reconcileHA(context.Background(), gw) // third miss: promotion write conflicts
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 0 {
		t.Fatalf("the write was lost, so member 0 is still recorded active, got %d", got)
	}
	rig.beat(t) // the very next beat must promote
	if got := rig.status(t).Status.HighAvailability.ActiveMember; got != 1 {
		t.Errorf("active member = %d, want 1 on the next beat: the misses must survive a lost write", got)
	}
}
