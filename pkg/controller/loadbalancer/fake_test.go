package loadbalancer

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/go-sdk-core/v5/core"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/idcheck"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const (
	testVPC     = "vpc-1"
	testZone    = "eu-de-3"
	testCluster = "c1"
	lbSubnet    = "sub-lb" // the subnet of the CUDN vlan322
)

// fakeVPC holds load balancers in memory on top of vpc.MockClient. Every
// write is recorded in ops.
type fakeVPC struct {
	m        *vpc.MockClient
	lbs      map[string]*vpc.LoadBalancer
	health   map[string]string // member address -> health
	ops      []string
	nextID   int
	failNext error // returned by the next write, then cleared
}

func newFakeVPC() *fakeVPC {
	f := &fakeVPC{m: vpc.NewMockClient(), lbs: map[string]*vpc.LoadBalancer{}, health: map[string]string{}}
	subnets := map[string]vpc.Subnet{
		lbSubnet:    {ID: lbSubnet, VPCID: testVPC, Zone: testZone, CIDR: "10.250.3.0/24"},
		"sub-other": {ID: "sub-other", VPCID: "vpc-other", Zone: testZone, CIDR: "10.9.0.0/24"},
		"sub-work":  {ID: "sub-work", VPCID: testVPC, Zone: testZone, CIDR: "10.250.0.0/24"}, // the cluster's workers
		"sub-b":     {ID: "sub-b", VPCID: testVPC, Zone: testZone, CIDR: "10.250.5.0/24"},
	}
	f.m.GetSubnetFn = func(_ context.Context, id string) (*vpc.Subnet, error) {
		s, ok := subnets[id]
		if !ok {
			return nil, fmt.Errorf("subnet not_found")
		}
		return &s, nil
	}
	f.m.ListSubnetsFn = func(_ context.Context, vpcID string) ([]vpc.Subnet, error) {
		var out []vpc.Subnet
		for _, s := range subnets {
			if s.VPCID == vpcID {
				out = append(out, s)
			}
		}
		return out, nil
	}
	f.m.GetSecurityGroupFn = func(_ context.Context, id string) (*vpc.SecurityGroup, error) {
		vpcID := testVPC
		if id == "sg-other" {
			vpcID = "vpc-other"
		}
		return &vpc.SecurityGroup{ID: id, VPCID: vpcID}, nil
	}
	f.m.ListLoadBalancersFn = func(context.Context) ([]vpc.LoadBalancer, error) {
		var out []vpc.LoadBalancer
		for _, lb := range f.lbs {
			out = append(out, *lb)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
		return out, nil
	}
	f.m.GetLoadBalancerFn = func(_ context.Context, id string) (*vpc.LoadBalancer, error) {
		lb, ok := f.lbs[id]
		if !ok {
			return nil, fmt.Errorf("load balancer not_found")
		}
		return deepCopy(lb), nil
	}
	f.m.CreateLoadBalancerFn = func(_ context.Context, o vpc.CreateLoadBalancerOptions) (*vpc.LoadBalancer, error) {
		if err := f.write("", "create "+o.Name); err != nil {
			return nil, err
		}
		f.nextID++
		lb := &vpc.LoadBalancer{
			ID: fmt.Sprintf("lb-%d", f.nextID), Name: o.Name, Hostname: fmt.Sprintf("lb-%d.lb.example", f.nextID),
			IsPublic: o.Public, SubnetIDs: o.SubnetIDs, ProvisioningStatus: "create_pending",
			SecurityGroupIDs: append([]string(nil), o.SecurityGroupIDs...),
			PrivateIPs:       []string{fmt.Sprintf("10.250.3.%d", 69+f.nextID)},
		}
		if o.Public {
			lb.PublicIPs = []string{"169.0.0.1"}
		}
		if len(lb.SecurityGroupIDs) == 0 {
			lb.SecurityGroupIDs = []string{"sg-default"} // the VPC's default group
		}
		for _, p := range o.Pools {
			f.nextID++
			lb.Pools = append(lb.Pools, vpc.LBPoolRef{ID: fmt.Sprintf("pool-%d", f.nextID), Name: p.Name, Spec: vpcDefaults(p)})
		}
		for _, l := range o.Listeners {
			f.nextID++
			lb.Listeners = append(lb.Listeners, vpc.LBListenerRef{ID: fmt.Sprintf("lis-%d", f.nextID), Spec: listenerDefaults(l)})
		}
		f.lbs[lb.ID] = lb
		c := *lb
		return &c, nil
	}
	f.m.DeleteLoadBalancerFn = func(_ context.Context, id string) error {
		if err := f.write(id, "delete "+id); err != nil {
			return err
		}
		delete(f.lbs, id)
		return nil
	}
	f.m.AttachLoadBalancerSecurityGroupFn = func(_ context.Context, lbID, sgID string) error {
		if err := f.write(lbID, "attach "+sgID); err != nil {
			return err
		}
		f.lbs[lbID].SecurityGroupIDs = append(f.lbs[lbID].SecurityGroupIDs, sgID)
		return nil
	}
	f.m.DetachLoadBalancerSecurityGroupFn = func(_ context.Context, lbID, sgID string) error {
		if err := f.write(lbID, "detach "+sgID); err != nil {
			return err
		}
		lb := f.lbs[lbID]
		lb.SecurityGroupIDs = slices.DeleteFunc(lb.SecurityGroupIDs, func(id string) bool { return id == sgID })
		return nil
	}
	f.m.CreateLoadBalancerPoolFn = func(_ context.Context, lbID string, p vpc.LBPoolSpec) (*vpc.LBPoolRef, error) {
		if err := f.write(lbID, "create pool "+p.Name); err != nil {
			return nil, err
		}
		f.nextID++
		ref := vpc.LBPoolRef{ID: fmt.Sprintf("pool-%d", f.nextID), Name: p.Name, Spec: vpcDefaults(p)}
		f.lbs[lbID].Pools = append(f.lbs[lbID].Pools, ref)
		return &ref, nil
	}
	f.m.UpdateLoadBalancerPoolFn = func(_ context.Context, lbID, poolID string, p vpc.LBPoolSpec) error {
		pool := f.pool(lbID, poolID)
		if err := f.write(lbID, "update pool "+pool.Name); err != nil {
			return err
		}
		p.Members = pool.Spec.Members
		pool.Spec = vpcDefaults(p)
		return nil
	}
	f.m.DeleteLoadBalancerPoolFn = func(_ context.Context, lbID, poolID string) error {
		pool := f.pool(lbID, poolID)
		if err := f.write(lbID, "delete pool "+pool.Name); err != nil {
			return err
		}
		lb := f.lbs[lbID]
		for i := range lb.Pools {
			if lb.Pools[i].ID == poolID {
				lb.Pools = append(lb.Pools[:i], lb.Pools[i+1:]...)
				break
			}
		}
		return nil
	}
	f.m.ReplaceLoadBalancerPoolMembersFn = func(_ context.Context, lbID, poolID string, ms []vpc.LBMemberSpec, weighted bool) error {
		pool := f.pool(lbID, poolID)
		if err := f.write(lbID, fmt.Sprintf("replace members %s %v", pool.Name, ms)); err != nil {
			return err
		}
		pool.Spec.Members = ms
		pool.Spec = vpcDefaults(pool.Spec)
		return nil
	}
	f.m.CreateLoadBalancerListenerFn = func(_ context.Context, lbID string, l vpc.LBListenerSpec, policies []vpc.LBPolicySpec) (*vpc.LBListenerRef, error) {
		op := fmt.Sprintf("create listener %d", l.Port)
		if len(policies) > 0 {
			op += fmt.Sprintf(" with %d policies", len(policies))
		}
		if err := f.write(lbID, op); err != nil {
			return nil, err
		}
		f.nextID++
		ref := vpc.LBListenerRef{ID: fmt.Sprintf("lis-%d", f.nextID), Spec: listenerDefaults(l)}
		for _, p := range policies {
			f.nextID++
			ref.Policies = append(ref.Policies, vpc.LBPolicyRef{ID: fmt.Sprintf("pol-%d", f.nextID), Spec: p})
		}
		f.lbs[lbID].Listeners = append(f.lbs[lbID].Listeners, ref)
		return &ref, nil
	}
	f.m.UpdateLoadBalancerListenerFn = func(_ context.Context, lbID, listenerID string, l vpc.LBListenerSpec) error {
		lis := f.listener(lbID, listenerID)
		if err := f.write(lbID, fmt.Sprintf("update listener %d", lis.Spec.Port)); err != nil {
			return err
		}
		lis.Spec = listenerDefaults(l)
		return nil
	}
	f.m.DeleteLoadBalancerListenerFn = func(_ context.Context, lbID, listenerID string) error {
		lis := f.listener(lbID, listenerID)
		if err := f.write(lbID, fmt.Sprintf("delete listener %d", lis.Spec.Port)); err != nil {
			return err
		}
		lb := f.lbs[lbID]
		for i := range lb.Listeners {
			if lb.Listeners[i].ID == listenerID {
				lb.Listeners = append(lb.Listeners[:i], lb.Listeners[i+1:]...)
				break
			}
		}
		return nil
	}
	f.m.CreateLoadBalancerListenerPolicyFn = func(_ context.Context, lbID, listenerID string, p vpc.LBPolicySpec) (*vpc.LBPolicyRef, error) {
		if err := f.write(lbID, "create policy "+p.Name); err != nil {
			return nil, err
		}
		f.nextID++
		ref := vpc.LBPolicyRef{ID: fmt.Sprintf("pol-%d", f.nextID), Spec: p}
		lis := f.listener(lbID, listenerID)
		lis.Policies = append(lis.Policies, ref)
		return &ref, nil
	}
	f.m.DeleteLoadBalancerListenerPolicyFn = func(_ context.Context, lbID, listenerID, policyID string) error {
		lis := f.listener(lbID, listenerID)
		for i := range lis.Policies {
			if lis.Policies[i].ID == policyID {
				if err := f.write(lbID, "delete policy "+lis.Policies[i].Spec.Name); err != nil {
					return err
				}
				lis.Policies = append(lis.Policies[:i], lis.Policies[i+1:]...)
				return nil
			}
		}
		return fmt.Errorf("policy not_found")
	}
	f.m.ListLoadBalancerPoolMembersFn = func(_ context.Context, lbID, poolID string) ([]vpc.LBMemberState, error) {
		for _, p := range f.lbs[lbID].Pools {
			if p.ID == poolID {
				var out []vpc.LBMemberState
				for _, m := range p.Spec.Members {
					h := f.health[m.Address]
					if h == "" {
						h = "ok"
					}
					out = append(out, vpc.LBMemberState{LBMemberSpec: m, Health: h})
				}
				return out, nil
			}
		}
		return nil, fmt.Errorf("pool not_found")
	}
	return f
}

// conflict is the 409 the VPC answers while a load balancer is updating.
func conflict() error {
	return fmt.Errorf("VPC API: %w", &core.HTTPProblem{
		IBMProblem: &core.IBMProblem{Summary: "load balancer is updating"},
		Response:   &core.DetailedResponse{StatusCode: 409},
	})
}

// write records op on load balancer lbID ("" for a create). It fails once
// with failNext when that is set, and with a 409 while the load balancer is
// not active, as the VPC does. A write leaves the load balancer updating.
func (f *fakeVPC) write(lbID, op string) error {
	if err := f.failNext; err != nil {
		f.failNext = nil
		return err
	}
	lb := f.lbs[lbID]
	if lb != nil && lb.ProvisioningStatus != "active" {
		return conflict()
	}
	f.ops = append(f.ops, op)
	if lb != nil {
		lb.ProvisioningStatus = "update_pending"
	}
	return nil
}

func (f *fakeVPC) pool(lbID, poolID string) *vpc.LBPoolRef {
	for i, p := range f.lbs[lbID].Pools {
		if p.ID == poolID {
			return &f.lbs[lbID].Pools[i]
		}
	}
	panic("no pool " + poolID)
}

func (f *fakeVPC) listener(lbID, listenerID string) *vpc.LBListenerRef {
	for i, l := range f.lbs[lbID].Listeners {
		if l.ID == listenerID {
			return &f.lbs[lbID].Listeners[i]
		}
	}
	panic("no listener " + listenerID)
}

// opsSince returns the writes after the first n.
func (f *fakeVPC) opsSince(n int) []string { return append([]string(nil), f.ops[n:]...) }

// activate makes every load balancer active, as the VPC does after a change.
func (f *fakeVPC) activate() {
	for _, lb := range f.lbs {
		lb.ProvisioningStatus = "active"
	}
}

func (f *fakeVPC) only(t *testing.T) *vpc.LoadBalancer {
	t.Helper()
	if len(f.lbs) != 1 {
		t.Fatalf("want one load balancer, have %d", len(f.lbs))
	}
	for _, lb := range f.lbs {
		return lb
	}
	return nil
}

func vvm(ns, name string, labels map[string]string, ip string) *v1alpha1.VPCVirtualMachine {
	return &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: labels},
		Spec:       v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{{Name: "n0", CUDNRef: "vlan322"}}},
		Status: v1alpha1.VPCVirtualMachineStatus{
			VirtualMachineName: name,
			Networks:           []v1alpha1.VPCVMNetworkStatus{{Name: "n0", IP: ip, VNIName: name + "-n0"}},
		},
	}
}

// cudn is a network that selects namespaces labelled net-<name>=yes.
func cudn(name, subnetID string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("k8s.ovn.org/v1")
	u.SetKind("ClusterUserDefinedNetwork")
	u.SetName(name)
	_ = unstructured.SetNestedStringMap(u.Object, map[string]string{"net-" + name: "yes"}, "spec", "namespaceSelector", "matchLabels")
	if subnetID != "" {
		u.SetAnnotations(map[string]string{annotations.SubnetID: subnetID})
	}
	return u
}

// namespace is a namespace that the named networks select.
func namespace(name string, networks ...string) *corev1.Namespace {
	labels := map[string]string{}
	for _, n := range networks {
		labels["net-"+n] = "yes"
	}
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels}}
}

func nad(ns, name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("k8s.cni.cncf.io/v1")
	u.SetKind("NetworkAttachmentDefinition")
	u.SetNamespace(ns)
	u.SetName(name)
	return u
}

func vlb(ns, name string) *v1alpha1.VPCLoadBalancer {
	return &v1alpha1.VPCLoadBalancer{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Generation: 1},
		Spec: v1alpha1.VPCLoadBalancerSpec{
			Exposure:  "vpc",
			Engine:    "auto",
			Placement: v1alpha1.LBPlacement{Network: "vlan322"},
			Listeners: []v1alpha1.LBListener{{Name: "http", Protocol: "http", Port: 80, Pool: "web"}},
			Pools: []v1alpha1.LBPool{{
				Name: "web", Protocol: "http",
				Members: v1alpha1.LBMembers{
					Selector: metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}},
					Network:  "vlan322", Port: 8080,
				},
				Monitor: v1alpha1.LBMonitor{Type: "http", Path: "/health"},
			}},
		},
	}
}

// world is namespace a with the network vlan322, two web VMs and one db VM.
func world() []client.Object {
	web := map[string]string{"app": "web"}
	return []client.Object{
		cudn("vlan322", lbSubnet), nad("a", "vlan322"), namespace("a", "vlan322"), namespace("b"),
		vvm("a", "web-1", web, "10.250.3.4"),
		vvm("a", "web-2", web, "10.250.3.5"),
		vvm("a", "db-1", map[string]string{"app": "db"}, "10.250.3.8"),
	}
}

type rig struct {
	r   *Reconciler
	c   client.Client
	vpc *fakeVPC
	rec *record.FakeRecorder
}

func setup(t *testing.T, objs ...client.Object) rig {
	t.Helper()
	s := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).
		WithStatusSubresource(&v1alpha1.VPCLoadBalancer{}).Build()
	f := newFakeVPC()
	rec := record.NewFakeRecorder(100)
	r := &Reconciler{
		Client: c, VPC: f.m, Recorder: rec,
		VPCID: testVPC, Zone: testZone, ClusterID: testCluster, ResourceGroupID: "rg-1",
		IDs: &idcheck.Checker{VPC: f.m, VPCID: testVPC, Zone: testZone, ClusterID: testCluster},
	}
	return rig{r: r, c: c, vpc: f, rec: rec}
}

func (g rig) reconcile(t *testing.T, ns, name string) ctrl.Result {
	t.Helper()
	res, err := g.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: ns, Name: name}})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	return res
}

func (g rig) get(t *testing.T, ns, name string) *v1alpha1.VPCLoadBalancer {
	t.Helper()
	lb := &v1alpha1.VPCLoadBalancer{}
	if err := g.c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: name}, lb); err != nil {
		t.Fatal(err)
	}
	return lb
}

// events drains the recorded events.
func (g rig) events() []string {
	var out []string
	for {
		select {
		case e := <-g.rec.Events:
			out = append(out, e)
		case <-time.After(10 * time.Millisecond):
			return out
		}
	}
}

func deepCopy(lb *vpc.LoadBalancer) *vpc.LoadBalancer {
	c := *lb
	c.SecurityGroupIDs = slices.Clone(lb.SecurityGroupIDs)
	c.Pools = nil
	for _, p := range lb.Pools {
		p.Spec.Members = append([]vpc.LBMemberSpec(nil), p.Spec.Members...)
		c.Pools = append(c.Pools, p)
	}
	c.Listeners = nil
	for _, l := range lb.Listeners {
		l.Policies = append([]vpc.LBPolicyRef(nil), l.Policies...)
		c.Listeners = append(c.Listeners, l)
	}
	return &c
}

func keyOf(ns, name string) client.ObjectKey { return client.ObjectKey{Namespace: ns, Name: name} }

func reqOf(ns, name string) ctrl.Request { return ctrl.Request{NamespacedName: keyOf(ns, name)} }

// vpcDefaults is what the VPC reports back for a pool it was sent: an http
// health check without a path checks "/", and a member of a pool that is not
// weighted reports weight 50.
func vpcDefaults(p vpc.LBPoolSpec) vpc.LBPoolSpec {
	if (p.Monitor.Type == "http" || p.Monitor.Type == "https") && p.Monitor.URLPath == "" {
		p.Monitor.URLPath = "/"
	}
	if p.Algorithm != "weighted_round_robin" {
		ms := slices.Clone(p.Members)
		for i := range ms {
			ms[i].Weight = 50
		}
		p.Members = ms
	}
	return p
}

// listenerDefaults is what the VPC reports back for a listener: an idle
// timeout of 50 seconds when none was sent.
func listenerDefaults(l vpc.LBListenerSpec) vpc.LBListenerSpec {
	if l.IdleTimeout == 0 {
		l.IdleTimeout = 50
	}
	return l
}
