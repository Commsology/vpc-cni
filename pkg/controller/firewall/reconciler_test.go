package firewall

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	fw "github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
)

var epoch = time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC)

func vm(ns, name string, labels map[string]string, cudn, ip string) *v1alpha1.VPCVirtualMachine {
	return &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: labels},
		Spec:       v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{{Name: "n0", CUDNRef: cudn}}},
		Status: v1alpha1.VPCVirtualMachineStatus{
			VirtualMachineName: name,
			Networks:           []v1alpha1.VPCVMNetworkStatus{{Name: "n0", IP: ip, VNIName: name + "-n0"}},
		},
	}
}

func grp(name string, labels map[string]string) *v1alpha1.WorkloadGroup {
	return &v1alpha1.WorkloadGroup{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       v1alpha1.WorkloadGroupSpec{Selector: &metav1.LabelSelector{MatchLabels: labels}},
	}
}

func pol(name, category string, seq int32, age time.Duration, appliedTo []string, rules ...v1alpha1.FWRule) *v1alpha1.FirewallPolicy {
	return &v1alpha1.FirewallPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(epoch.Add(age))},
		Spec:       v1alpha1.FirewallPolicySpec{Category: category, Sequence: seq, AppliedTo: appliedTo, Rules: rules},
	}
}

func allow(name, dir string, peers ...v1alpha1.FWPeer) v1alpha1.FWRule {
	return v1alpha1.FWRule{Name: name, Action: "allow", Direction: dir, Peers: peers}
}

func defaultDeny(name string, appliedTo ...string) *v1alpha1.FirewallPolicy {
	p := pol(name, v1alpha1.FWCategoryDefault, 0, 0, appliedTo)
	p.Spec.DefaultAction, p.Spec.Acknowledge = "deny", true
	return p
}

// baseObjects: web1, web2 and db1 on vlan250, groups web and db.
func baseObjects() []client.Object {
	return []client.Object{
		vm("a", "web1", map[string]string{"tier": "web"}, "vlan250", "10.0.0.5"),
		vm("a", "web2", map[string]string{"tier": "web"}, "vlan250", "10.0.0.6"),
		vm("a", "db1", map[string]string{"tier": "db"}, "vlan250", "10.0.0.9"),
		grp("web", map[string]string{"tier": "web"}),
		grp("db", map[string]string{"tier": "db"}),
	}
}

type rig struct {
	r   *Reconciler
	c   client.Client
	ops *[]string
}

func setup(t *testing.T, funcs interceptor.Funcs, objs ...client.Object) rig {
	t.Helper()
	s := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	var ops []string
	userCreate, userDelete := funcs.Create, funcs.Delete
	funcs.Create = func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		if u, ok := obj.(*unstructured.Unstructured); ok {
			ops = append(ops, "create "+u.GetName())
		}
		if userCreate != nil {
			return userCreate(ctx, c, obj, opts...)
		}
		return c.Create(ctx, obj, opts...)
	}
	funcs.Delete = func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
		if u, ok := obj.(*unstructured.Unstructured); ok {
			ops = append(ops, "delete "+u.GetName())
		}
		if userDelete != nil {
			return userDelete(ctx, c, obj, opts...)
		}
		return c.Delete(ctx, obj, opts...)
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).
		WithStatusSubresource(&v1alpha1.WorkloadGroup{}, &v1alpha1.FirewallPolicy{}).
		WithInterceptorFuncs(funcs).Build()
	return rig{r: &Reconciler{Client: c}, c: c, ops: &ops}
}

func (g rig) reconcile(t *testing.T) {
	t.Helper()
	if _, err := g.r.Reconcile(context.Background(), ctrl.Request{}); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
}

func (g rig) mnps(t *testing.T) []unstructured.Unstructured {
	t.Helper()
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(mnpGVK.GroupVersion().WithKind("MultiNetworkPolicyList"))
	if err := g.c.List(context.Background(), l); err != nil {
		t.Fatal(err)
	}
	return l.Items
}

func (g rig) policy(t *testing.T, name string) v1alpha1.FirewallPolicy {
	t.Helper()
	var p v1alpha1.FirewallPolicy
	if err := g.c.Get(context.Background(), client.ObjectKey{Name: name}, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func layerOf(t *testing.T, p v1alpha1.FirewallPolicy, rule string) v1alpha1.FWLayerStatus {
	t.Helper()
	for _, r := range p.Status.Rules {
		if r.Name == rule {
			if len(r.Layers) != 1 || r.Layers[0].Layer != v1alpha1.FWLayerOVN {
				t.Fatalf("rule %s layers = %+v, want one OVN layer", rule, r.Layers)
			}
			return r.Layers[0]
		}
	}
	t.Fatalf("no status for rule %s in %+v", rule, p.Status.Rules)
	return v1alpha1.FWLayerStatus{}
}

func owned(name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]interface{}{"spec": map[string]interface{}{}}}
	u.SetGroupVersionKind(mnpGVK)
	u.SetNamespace("a")
	u.SetName(name)
	u.SetLabels(map[string]string{fw.ManagedByLabel: fw.ManagedByValue})
	return u
}

func webToDB() *v1alpha1.FirewallPolicy {
	return pol("app", v1alpha1.FWCategoryApplication, 1, 0, []string{"db"}, allow("web-to-db", "in", v1alpha1.FWPeer{Group: "web"}))
}

func TestReconcile_WritesOwnedMNPAndStatus(t *testing.T) {
	g := setup(t, interceptor.Funcs{}, append(baseObjects(), webToDB(), defaultDeny("default", "db"))...)
	g.reconcile(t)

	items := g.mnps(t)
	if len(items) != 1 || !strings.HasPrefix(items[0].GetName(), "fw-") || items[0].GetLabels()[fw.ManagedByLabel] != fw.ManagedByValue {
		t.Fatalf("want one owned MNP, got %+v", items)
	}
	l := layerOf(t, g.policy(t, "app"), "web-to-db")
	if l.State != v1alpha1.FWStateEnforced || len(l.Objects) != 1 || l.Objects[0] != items[0].GetName() {
		t.Errorf("rule status = %+v, want Enforced by %s", l, items[0].GetName())
	}
	var web v1alpha1.WorkloadGroup
	if err := g.c.Get(context.Background(), client.ObjectKey{Name: "web"}, &web); err != nil {
		t.Fatal(err)
	}
	if len(web.Status.Members) != 2 || web.Status.Members[0].IP != "10.0.0.5" {
		t.Errorf("group web members = %+v", web.Status.Members)
	}
	if !meta.IsStatusConditionTrue(g.policy(t, "app").Status.Conditions, "Ready") {
		t.Errorf("policy conditions = %+v, want Ready", g.policy(t, "app").Status.Conditions)
	}
}

func TestReconcile_StaleOwnedObjectIsDeleted_ForeignObjectIsNot(t *testing.T) {
	stale := owned("fw-stale")
	labelOnly := owned("someone-elses") // our label, not our name
	nameOnly := owned("fw-lookalike")   // our name, no label
	nameOnly.SetLabels(nil)
	g := setup(t, interceptor.Funcs{}, append(baseObjects(), stale, labelOnly, nameOnly)...)
	g.reconcile(t)

	left := map[string]bool{}
	for _, m := range g.mnps(t) {
		left[m.GetName()] = true
	}
	if left["fw-stale"] {
		t.Error("the stale owned object must be deleted")
	}
	if !left["someone-elses"] || !left["fw-lookalike"] {
		t.Errorf("objects without both our label and our name must be left alone, left = %v", left)
	}
}

func TestReconcile_ApplyBeforeDelete(t *testing.T) {
	g := setup(t, interceptor.Funcs{}, append(baseObjects(), owned("fw-old"), webToDB(), defaultDeny("default", "db"))...)
	g.reconcile(t)

	ops := *g.ops
	created, deleted := -1, -1
	for i, op := range ops {
		switch {
		case strings.HasPrefix(op, "create fw-") && created < 0:
			created = i
		case op == "delete fw-old":
			deleted = i
		}
	}
	if created < 0 || deleted < 0 || created > deleted {
		t.Errorf("the new object must exist before the old one goes (no gap in enforcement); ops = %v", ops)
	}
}

func TestReconcile_SuspendedPolicyRemovesItsObjects(t *testing.T) {
	p := webToDB()
	g := setup(t, interceptor.Funcs{}, append(baseObjects(), p, defaultDeny("default", "db"))...)
	g.reconcile(t)
	if len(g.mnps(t)) != 1 {
		t.Fatal("setup: want one MNP before suspending")
	}

	cur := g.policy(t, "app")
	cur.Spec.Suspended = true
	if err := g.c.Update(context.Background(), &cur); err != nil {
		t.Fatal(err)
	}
	g.reconcile(t)

	// The Default deny still applies to db1, so db1 keeps an MNP, but with no allow in it.
	for _, m := range g.mnps(t) {
		ing, _, _ := unstructured.NestedSlice(m.Object, "spec", "ingress")
		if len(ing) != 0 {
			t.Errorf("suspended policy still enforced: %v", ing)
		}
	}
	if l := layerOf(t, g.policy(t, "app"), "web-to-db"); l.State != v1alpha1.FWStateNotEnforceable || !strings.Contains(l.Reason, "suspended") {
		t.Errorf("status = %+v, want NotEnforceable: suspended", l)
	}
}

func TestReconcile_GroupInUseKeepsFinalizer(t *testing.T) {
	g := setup(t, interceptor.Funcs{}, append(baseObjects(), webToDB())...)
	g.reconcile(t)

	var web v1alpha1.WorkloadGroup
	if err := g.c.Get(context.Background(), client.ObjectKey{Name: "web"}, &web); err != nil {
		t.Fatal(err)
	}
	if len(web.Finalizers) == 0 {
		t.Fatal("the reconciler must put a finalizer on every group")
	}
	if err := g.c.Delete(context.Background(), &web); err != nil {
		t.Fatal(err)
	}
	g.reconcile(t)

	if err := g.c.Get(context.Background(), client.ObjectKey{Name: "web"}, &web); err != nil {
		t.Fatalf("a group a policy still names must not go away: %v", err)
	}
	if web.DeletionTimestamp.IsZero() || len(web.Finalizers) == 0 {
		t.Errorf("group must be held in deletion with its finalizer, got %+v", web.ObjectMeta)
	}
	if !meta.IsStatusConditionTrue(web.Status.Conditions, "InUse") {
		t.Errorf("conditions = %+v, want InUse", web.Status.Conditions)
	}

	// Once the policy that names it is gone, the deletion completes.
	if err := g.c.Delete(context.Background(), webToDB()); err != nil {
		t.Fatal(err)
	}
	g.reconcile(t)
	if err := g.c.Get(context.Background(), client.ObjectKey{Name: "web"}, &web); err == nil {
		t.Error("the group must be gone after its last user is")
	}
}

func TestReconcile_InvalidPolicyCompilesNothing(t *testing.T) {
	bad := pol("bad", v1alpha1.FWCategoryApplication, 1, 0, []string{"ghost"}, allow("r", "in", v1alpha1.FWPeer{Any: true}))
	g := setup(t, interceptor.Funcs{}, append(baseObjects(), bad)...)
	g.reconcile(t)

	if n := len(g.mnps(t)); n != 0 {
		t.Errorf("an invalid policy must produce nothing, got %d objects", n)
	}
	p := g.policy(t, "bad")
	if !meta.IsStatusConditionTrue(p.Status.Conditions, "Invalid") || meta.IsStatusConditionTrue(p.Status.Conditions, "Ready") {
		t.Errorf("conditions = %+v, want Invalid and not Ready", p.Status.Conditions)
	}
	if l := layerOf(t, p, "r"); l.State != v1alpha1.FWStateNotEnforceable || !strings.Contains(l.Reason, "ghost") {
		t.Errorf("rule status = %+v, want NotEnforceable naming the missing group", l)
	}
}

func TestReconcile_InvalidGroupAddressRefusesThePolicy(t *testing.T) {
	ext := &v1alpha1.WorkloadGroup{ObjectMeta: metav1.ObjectMeta{Name: "ext"}, Spec: v1alpha1.WorkloadGroupSpec{CIDRs: []string{"10.0.0.0/33"}}}
	p := pol("deny-ext", v1alpha1.FWCategoryEmergency, 1, 0, []string{"db"},
		v1alpha1.FWRule{Name: "block", Action: "deny", Direction: "in", Peers: []v1alpha1.FWPeer{{Group: "ext"}}})
	g := setup(t, interceptor.Funcs{}, append(baseObjects(), ext, p)...)
	g.reconcile(t)

	if !meta.IsStatusConditionTrue(g.policy(t, "deny-ext").Status.Conditions, "Invalid") {
		t.Errorf("conditions = %+v, want Invalid: a deny on a bad address must not silently do nothing", g.policy(t, "deny-ext").Status.Conditions)
	}
	var got v1alpha1.WorkloadGroup
	if err := g.c.Get(context.Background(), client.ObjectKey{Name: "ext"}, &got); err != nil {
		t.Fatal(err)
	}
	if meta.IsStatusConditionTrue(got.Status.Conditions, "Ready") {
		t.Errorf("a group with a bad address must not be Ready: %+v", got.Status.Conditions)
	}
}

func TestReconcile_SameSequenceShowsConflict(t *testing.T) {
	older := pol("older", v1alpha1.FWCategoryApplication, 1, 0, []string{"db"}, allow("a", "in", v1alpha1.FWPeer{Group: "web"}))
	newer := pol("newer", v1alpha1.FWCategoryApplication, 1, time.Hour, []string{"db"}, allow("b", "in", v1alpha1.FWPeer{Group: "web"}))
	g := setup(t, interceptor.Funcs{}, append(baseObjects(), older, newer)...)
	g.reconcile(t)

	if !meta.IsStatusConditionTrue(g.policy(t, "newer").Status.Conditions, "Conflict") {
		t.Errorf("newer conditions = %+v, want Conflict", g.policy(t, "newer").Status.Conditions)
	}
	if meta.IsStatusConditionTrue(g.policy(t, "older").Status.Conditions, "Conflict") {
		t.Error("the older policy must not be in conflict")
	}
}

func TestReconcile_MNPKindMissingIsNotEnforceable(t *testing.T) {
	missing := &meta.NoKindMatchError{GroupKind: mnpGVK.GroupKind(), SearchedVersions: []string{"v1beta1"}}
	g := setup(t, interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if u, ok := list.(*unstructured.UnstructuredList); ok && u.GroupVersionKind().Kind == "MultiNetworkPolicyList" {
				return missing
			}
			return c.List(ctx, list, opts...)
		},
	}, append(baseObjects(), webToDB(), defaultDeny("default", "db"))...)
	g.reconcile(t) // must not return an error and loop

	l := layerOf(t, g.policy(t, "app"), "web-to-db")
	if l.State != v1alpha1.FWStateNotEnforceable || !strings.Contains(l.Reason, "multi-network policy is off") {
		t.Errorf("rule status = %+v, want NotEnforceable: multi-network policy is off", l)
	}
}

func TestReconcile_PendingPeerReportsPending(t *testing.T) {
	objs := baseObjects()
	objs[1] = vm("a", "web2", map[string]string{"tier": "web"}, "vlan250", "") // no address yet
	g := setup(t, interceptor.Funcs{}, append(objs, webToDB(), defaultDeny("default", "db"))...)
	g.reconcile(t)

	l := layerOf(t, g.policy(t, "app"), "web-to-db")
	if l.State != v1alpha1.FWStatePending || !strings.Contains(l.Reason, "no address") {
		t.Errorf("rule status = %+v, want Pending: a peer has no address yet", l)
	}
}

func TestReconcile_RuleThatAppliesToNoVMIsPending(t *testing.T) {
	p := pol("lonely", v1alpha1.FWCategoryApplication, 1, 0, []string{"db"}, allow("r", "in", v1alpha1.FWPeer{Group: "web"}))
	objs := []client.Object{grp("web", map[string]string{"tier": "web"}), grp("db", map[string]string{"tier": "db"}), p}
	g := setup(t, interceptor.Funcs{}, objs...)
	g.reconcile(t)

	if l := layerOf(t, g.policy(t, "lonely"), "r"); l.State != v1alpha1.FWStatePending || !strings.Contains(l.Reason, "no VM") {
		t.Errorf("rule status = %+v, want Pending: no VM matches appliedTo", l)
	}
}

// A typo in one rule must not open the VM: the policy is Invalid, its rules
// give nothing, but its default deny still closes the VMs it names.
func TestReconcile_InvalidPolicyStillKeepsItsDefaultDeny(t *testing.T) {
	deny := defaultDeny("default", "db")
	deny.Spec.Rules = []v1alpha1.FWRule{allow("web-to-db", "in", v1alpha1.FWPeer{Group: "web"})}
	g := setup(t, interceptor.Funcs{}, append(baseObjects(), deny)...)
	g.reconcile(t)
	if n := len(g.mnps(t)); n != 1 {
		t.Fatalf("setup: want one MNP while the policy is valid, got %d", n)
	}

	cur := g.policy(t, "default")
	cur.Spec.Rules = append(cur.Spec.Rules, allow("typo", "in", v1alpha1.FWPeer{Group: "wbe"})) // no such group
	if err := g.c.Update(context.Background(), &cur); err != nil {
		t.Fatal(err)
	}
	g.reconcile(t)

	items := g.mnps(t)
	if len(items) != 1 {
		t.Fatalf("db1 must stay closed while the policy is invalid, got %d objects", len(items))
	}
	ing, _, _ := unstructured.NestedSlice(items[0].Object, "spec", "ingress")
	types, _, _ := unstructured.NestedSlice(items[0].Object, "spec", "policyTypes")
	if len(ing) != 0 || len(types) != 2 {
		t.Errorf("want an empty deny for both directions, got ingress=%v policyTypes=%v", ing, types)
	}
	if !meta.IsStatusConditionTrue(g.policy(t, "default").Status.Conditions, "Invalid") {
		t.Error("the policy must still be reported Invalid")
	}
}

func TestReconcile_RuleWithNoPeerAddressesIsNotReportedEnforced(t *testing.T) {
	quarantine := grp("quarantine", map[string]string{"tier": "nobody"}) // matches nothing
	block := pol("block", v1alpha1.FWCategoryEmergency, 1, 0, []string{"db"},
		v1alpha1.FWRule{Name: "block-q", Action: "deny", Direction: "in", Peers: []v1alpha1.FWPeer{{Group: "quarantine"}}})
	g := setup(t, interceptor.Funcs{}, append(baseObjects(), quarantine, block)...)
	g.reconcile(t)

	l := layerOf(t, g.policy(t, "block"), "block-q")
	if l.State != v1alpha1.FWStatePending || !strings.Contains(l.Reason, "no peer address") {
		t.Errorf("rule status = %+v, want Pending: the deny has nobody to block, so it does nothing", l)
	}
}

// plainVM is a KubeVirt VirtualMachine (no VPCVirtualMachine) with a pod network.
func plainVM(ns, name string, labels map[string]string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "kubevirt.io/v1",
		"kind":       "VirtualMachine",
		"spec": map[string]interface{}{"template": map[string]interface{}{"spec": map[string]interface{}{
			"networks": []interface{}{map[string]interface{}{"name": "default", "pod": map[string]interface{}{}}},
		}}},
	}}
	u.SetNamespace(ns)
	u.SetName(name)
	u.SetUID(types.UID("uid-vm-" + ns + "-" + name))
	u.SetLabels(labels)
	return u
}

// udnClaim is the IPAMClaim OVN-Kubernetes writes for VM vm on the primary
// network blue when it has persistent IPAM; it holds ip.
func udnClaim(ns, vm, ip string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "k8s.cni.cncf.io/v1alpha1", "kind": "IPAMClaim",
		"status": map[string]interface{}{"ips": []interface{}{ip + "/16"}},
	}}
	u.SetNamespace(ns)
	u.SetName(vm + ".blue")
	u.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "kubevirt.io/v1", Kind: "VirtualMachine", Name: vm, UID: types.UID("uid-vm-" + ns + "-" + vm)}})
	return u
}

// vmi is the running instance of a VM; its status.activePods names the
// launcher pod (launcherPod's UID) the VM runs in.
func vmi(ns, vm string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "kubevirt.io/v1",
		"kind":       "VirtualMachineInstance",
		"spec": map[string]interface{}{
			"networks": []interface{}{map[string]interface{}{"name": "default", "pod": map[string]interface{}{}}},
		},
		"status": map[string]interface{}{"activePods": map[string]interface{}{"uid-" + vm: "node1"}},
	}}
	u.SetNamespace(ns)
	u.SetName(vm)
	return u
}

func launcherPod(ns, vm, ip string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns, Name: "virt-launcher-" + vm, UID: types.UID("uid-" + vm),
			Labels:      map[string]string{"kubevirt.io": "virt-launcher", "vm.kubevirt.io/name": vm},
			Annotations: map[string]string{"k8s.ovn.org/pod-networks": `{"default":{"ip_addresses":["` + ip + `/23"],"role":"primary"}}`},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIPs: []corev1.PodIP{{IP: ip}}},
	}
}

// udnLauncherPod is a launcher pod on the primary UDN or CUDN network "blue",
// seen from namespace ns as "<ns>/blue". udnVMI reports its address.
func udnLauncherPod(ns, vm, ip string) *corev1.Pod {
	p := launcherPod(ns, vm, "10.128.2.99")
	p.Annotations["k8s.ovn.org/pod-networks"] = `{"default":{"ip_addresses":["10.128.2.99/23"],"role":"infrastructure-locked"},"` +
		ns + `/blue":{"ip_addresses":["` + ip + `/24"],"role":"primary"}}`
	return p
}

func udnVMI(ns, vm, ip string) *unstructured.Unstructured {
	u := vmi(ns, vm)
	u.Object["status"].(map[string]interface{})["interfaces"] = []interface{}{map[string]interface{}{"name": "default", "ipAddress": ip}}
	return u
}

// ns is a Namespace; udn adds the primary-UDN label and env=udn.
func ns(name string, udn bool) *corev1.Namespace {
	n := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if udn {
		n.Labels = map[string]string{"k8s.ovn.org/primary-user-defined-network": "", "env": "udn"}
	}
	return n
}

// primaryBlue is the primary CUDN "blue" on 10.100.0.0/16 for namespaces with env=udn.
func primaryBlue() *unstructured.Unstructured {
	u := cudn("blue", "Layer2")
	_ = unstructured.SetNestedField(u.Object, map[string]interface{}{"role": "Primary", "subnets": []interface{}{"10.100.0.0/16"}}, "spec", "network", "layer2")
	_ = unstructured.SetNestedField(u.Object, map[string]interface{}{"matchLabels": map[string]interface{}{"env": "udn"}}, "spec", "namespaceSelector")
	return u
}

func TestReconcile_PrimaryCUDNPeerInOtherNamespaceIsPending(t *testing.T) {
	g := setup(t, interceptor.Funcs{},
		ns("a", true), ns("b", true), primaryBlue(),
		plainVM("a", "uapp", map[string]string{"app": "uapp"}),
		plainVM("b", "uclient", map[string]string{"app": "uclient"}),
		udnVMI("a", "uapp", "10.100.0.5"),
		udnVMI("b", "uclient", "10.100.0.6"),
		udnLauncherPod("a", "uapp", "10.100.0.5"),
		udnLauncherPod("b", "uclient", "10.100.0.6"),
		udnClaim("a", "uapp", "10.100.0.5"),
		udnClaim("b", "uclient", "10.100.0.6"),
		grp("uapp", map[string]string{"app": "uapp"}),
		grp("uclient", map[string]string{"app": "uclient"}),
		pol("u-app", v1alpha1.FWCategoryApplication, 2, 0, []string{"uapp"}, allow("client-in", "in", v1alpha1.FWPeer{Group: "uclient"})),
		defaultDeny("u-default", "uapp"),
	)
	g.reconcile(t)
	l := layerOf(t, g.policy(t, "u-app"), "client-in")
	if l.State != v1alpha1.FWStatePending || l.Reason != "peers on primary network blue in other namespaces are not used" {
		t.Errorf("rule status = %+v, want Pending: its peer is in another namespace", l)
	}
}

// podObjects: plain VMs papp (app=papp) and pclient (app=pclient) on the pod
// network, groups papp and pclient, a default deny on papp and a policy that
// lets pclient into papp.
func podObjects() []client.Object {
	return []client.Object{
		ns("a", false),
		plainVM("a", "papp", map[string]string{"app": "papp"}),
		plainVM("a", "pclient", map[string]string{"app": "pclient"}),
		vmi("a", "papp"),
		vmi("a", "pclient"),
		launcherPod("a", "papp", "10.128.2.15"),
		launcherPod("a", "pclient", "10.128.2.20"),
		grp("papp", map[string]string{"app": "papp"}),
		grp("pclient", map[string]string{"app": "pclient"}),
		podPolicy(),
		defaultDeny("pod-default", "papp"),
	}
}

func podPolicy() *v1alpha1.FirewallPolicy {
	return pol("pod-app", v1alpha1.FWCategoryApplication, 2, 0, []string{"papp"}, allow("client-in", "in", v1alpha1.FWPeer{Group: "pclient"}))
}

func (g rig) nps(t *testing.T) []unstructured.Unstructured {
	t.Helper()
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(npListGVK)
	if err := g.c.List(context.Background(), l); err != nil {
		t.Fatal(err)
	}
	return l.Items
}

func ownedNPs(items []unstructured.Unstructured) []unstructured.Unstructured {
	var out []unstructured.Unstructured
	for _, o := range items {
		if ours(&o) {
			out = append(out, o)
		}
	}
	return out
}

// gatewayNP is the gateway's own NetworkPolicy: not ours, must never be touched.
func gatewayNP() *networkingv1.NetworkPolicy {
	return &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "vng-router-ingress"},
		Spec:       networkingv1.NetworkPolicySpec{PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}},
	}
}

func TestReconcile_PodNetworkVMGetsNetworkPolicy(t *testing.T) {
	g := setup(t, interceptor.Funcs{}, podObjects()...)
	g.reconcile(t)

	items := ownedNPs(g.nps(t))
	if len(items) != 1 || !strings.HasPrefix(items[0].GetName(), "fw-") {
		t.Fatalf("want one owned NetworkPolicy, got %+v", g.nps(t))
	}
	if n := len(g.mnps(t)); n != 0 {
		t.Errorf("a pod-network rule must write no MultiNetworkPolicy, got %d", n)
	}
	l := layerOf(t, g.policy(t, "pod-app"), "client-in")
	if l.State != v1alpha1.FWStateEnforced || len(l.Objects) != 1 || l.Objects[0] != items[0].GetName() {
		t.Errorf("rule status = %+v, want Enforced by %s", l, items[0].GetName())
	}
}

func TestReconcile_StaleNetworkPolicyRemoved(t *testing.T) {
	g := setup(t, interceptor.Funcs{}, append(podObjects(), gatewayNP())...)
	g.reconcile(t)
	if len(ownedNPs(g.nps(t))) != 1 {
		t.Fatal("setup: want one owned NetworkPolicy")
	}

	// With both policies on papp gone, nothing is wanted on the pod network.
	for _, p := range []client.Object{podPolicy(), defaultDeny("pod-default", "papp")} {
		if err := g.c.Delete(context.Background(), p); err != nil {
			t.Fatal(err)
		}
	}
	g.reconcile(t)

	left := g.nps(t)
	if n := len(ownedNPs(left)); n != 0 {
		t.Errorf("the stale NetworkPolicy must be deleted, %d left", n)
	}
	if len(left) != 1 || left[0].GetName() != "vng-router-ingress" {
		t.Errorf("the gateway's NetworkPolicy must stay, left = %+v", left)
	}
}

func TestReconcile_ForeignNetworkPolicyNotTouched(t *testing.T) {
	// Learn the generated name, then start again with a foreign object at it.
	first := setup(t, interceptor.Funcs{}, podObjects()...)
	first.reconcile(t)
	mine := ownedNPs(first.nps(t))
	if len(mine) != 1 {
		t.Fatalf("setup: want one owned NetworkPolicy, got %d", len(mine))
	}
	name := mine[0].GetName()

	foreign := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: name},
		Spec:       networkingv1.NetworkPolicySpec{PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeEgress}},
	}
	g := setup(t, interceptor.Funcs{}, append(podObjects(), foreign)...)
	g.reconcile(t)

	var got networkingv1.NetworkPolicy
	if err := g.c.Get(context.Background(), client.ObjectKey{Namespace: "a", Name: name}, &got); err != nil {
		t.Fatalf("the foreign NetworkPolicy must not be deleted: %v", err)
	}
	if len(got.Labels) != 0 || len(got.Spec.PolicyTypes) != 1 || got.Spec.PolicyTypes[0] != networkingv1.PolicyTypeEgress {
		t.Errorf("the foreign NetworkPolicy must not be updated, got %+v", got)
	}
	if l := layerOf(t, g.policy(t, "pod-app"), "client-in"); l.State != v1alpha1.FWStateNotEnforceable || !strings.Contains(l.Reason, "does not own") {
		t.Errorf("rule status = %+v, want NotEnforceable: does not own", l)
	}
}

func TestReconcile_MNPOffStillWritesNetworkPolicy(t *testing.T) {
	missing := &meta.NoKindMatchError{GroupKind: mnpGVK.GroupKind(), SearchedVersions: []string{"v1beta1"}}
	g := setup(t, interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if u, ok := list.(*unstructured.UnstructuredList); ok && u.GroupVersionKind().Kind == "MultiNetworkPolicyList" {
				return missing
			}
			return c.List(ctx, list, opts...)
		},
	}, append(append(baseObjects(), podObjects()...), webToDB(), defaultDeny("default", "db"))...)
	g.reconcile(t)

	if len(ownedNPs(g.nps(t))) != 1 {
		t.Fatalf("the NetworkPolicy must still be written with multi-network policy off, got %+v", g.nps(t))
	}
	if l := layerOf(t, g.policy(t, "pod-app"), "client-in"); l.State != v1alpha1.FWStateEnforced {
		t.Errorf("pod-network rule status = %+v, want Enforced", l)
	}
	if l := layerOf(t, g.policy(t, "app"), "web-to-db"); l.State != v1alpha1.FWStateNotEnforceable || !strings.Contains(l.Reason, "multi-network policy is off") {
		t.Errorf("secondary rule status = %+v, want NotEnforceable: multi-network policy is off", l)
	}
}

func mnpMissing() interceptor.Funcs {
	missing := &meta.NoKindMatchError{GroupKind: mnpGVK.GroupKind(), SearchedVersions: []string{"v1beta1"}}
	return interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if u, ok := list.(*unstructured.UnstructuredList); ok && u.GroupVersionKind().Kind == "MultiNetworkPolicyList" {
				return missing
			}
			return c.List(ctx, list, opts...)
		},
	}
}

func TestReconcile_MNPOffMakesASecondaryDefaultDenyNotEnforceable(t *testing.T) {
	g := setup(t, mnpMissing(), append(append(baseObjects(), podObjects()...), webToDB(), defaultDeny("default", "db"))...)
	g.reconcile(t)

	d := g.policy(t, "default").Status.DefaultAction
	if d == nil || d.Layer != v1alpha1.FWLayerOVN || d.State != v1alpha1.FWStateNotEnforceable || !strings.Contains(d.Reason, "multi-network policy is off") {
		t.Errorf("default deny status = %+v, want NotEnforceable: multi-network policy is off", d)
	}
	if got := g.policy(t, "pod-default").Status.DefaultAction; got != nil {
		t.Errorf("a default deny on the pod network is a NetworkPolicy and is enforced, got %+v", got)
	}
	if got := g.policy(t, "app").Status.DefaultAction; got != nil {
		t.Errorf("only a Default policy that denies has a default action status, got %+v", got)
	}
}

func TestReconcile_DefaultDenyHasNoStatusWhenMNPIsOn(t *testing.T) {
	g := setup(t, interceptor.Funcs{}, append(baseObjects(), webToDB(), defaultDeny("default", "db"))...)
	g.reconcile(t)

	if got := g.policy(t, "default").Status.DefaultAction; got != nil {
		t.Errorf("default deny status = %+v, want none while multi-network policy is on", got)
	}
}

// netsGrp is grp limited to the given networks.
func netsGrp(name string, labels map[string]string, networks ...string) *v1alpha1.WorkloadGroup {
	g := grp(name, labels)
	g.Spec.Networks = networks
	return g
}

// denyAllBoth fails the test unless items is one owned NetworkPolicy that
// denies all traffic in both directions.
func denyAllBoth(t *testing.T, items []unstructured.Unstructured) {
	t.Helper()
	if len(items) != 1 {
		t.Fatalf("want one owned NetworkPolicy, got %d", len(items))
	}
	ing, _, _ := unstructured.NestedSlice(items[0].Object, "spec", "ingress")
	eg, _, _ := unstructured.NestedSlice(items[0].Object, "spec", "egress")
	types, _, _ := unstructured.NestedSlice(items[0].Object, "spec", "policyTypes")
	if len(ing) != 0 || len(eg) != 0 || len(types) != 2 {
		t.Fatalf("want deny-all both ways, got ingress=%v egress=%v policyTypes=%v", ing, eg, types)
	}
}

func TestReconcile_PendingVMInNetworksLimitedGroupIsDeniedAll(t *testing.T) {
	// No IPAMClaim backs uapp's address, so uapp is pending on a/blue. Its
	// group is limited to blue; it must stay in and be closed.
	g := setup(t, interceptor.Funcs{},
		ns("a", true), primaryBlue(),
		plainVM("a", "uapp", map[string]string{"app": "uapp"}),
		udnVMI("a", "uapp", "10.100.0.99"),
		udnLauncherPod("a", "uapp", "10.100.0.5"),
		netsGrp("uapp", map[string]string{"app": "uapp"}, "blue"),
		defaultDeny("u-default", "uapp"),
	)
	g.reconcile(t)
	denyAllBoth(t, ownedNPs(g.nps(t)))
}

func TestReconcile_UnknownNamespaceVMInNetworksLimitedGroupIsDeniedAll(t *testing.T) {
	// Namespace x does not exist, so x's primary network is unknown: the VM
	// matches every network limit and is closed.
	g := setup(t, interceptor.Funcs{},
		plainVM("x", "papp", map[string]string{"app": "papp"}),
		vmi("x", "papp"),
		launcherPod("x", "papp", "10.128.2.15"),
		netsGrp("papp", map[string]string{"app": "papp"}, "vlan250"),
		defaultDeny("p-default", "papp"),
	)
	g.reconcile(t)
	denyAllBoth(t, ownedNPs(g.nps(t)))
}

func TestReconcile_PendingPeerInNetworksLimitedGroupIsPending(t *testing.T) {
	// bad has two VMs on a/blue: ubad1 with a claimed address, ubad2 pending.
	// A deny naming bad cannot block ubad2 yet, so the rule is not Enforced.
	g := setup(t, interceptor.Funcs{},
		ns("a", true), primaryBlue(),
		plainVM("a", "uapp", map[string]string{"app": "uapp"}),
		plainVM("a", "ubad1", map[string]string{"app": "bad"}),
		plainVM("a", "ubad2", map[string]string{"app": "bad"}),
		udnVMI("a", "uapp", "10.100.0.5"),
		udnVMI("a", "ubad1", "10.100.0.6"),
		udnVMI("a", "ubad2", "10.100.0.99"),
		udnLauncherPod("a", "uapp", "10.100.0.5"),
		udnLauncherPod("a", "ubad1", "10.100.0.6"),
		udnLauncherPod("a", "ubad2", "10.100.0.7"),
		udnClaim("a", "uapp", "10.100.0.5"),
		udnClaim("a", "ubad1", "10.100.0.6"),
		grp("uapp", map[string]string{"app": "uapp"}),
		netsGrp("bad", map[string]string{"app": "bad"}, "blue"),
		pol("block", v1alpha1.FWCategoryEmergency, 1, 0, []string{"uapp"},
			v1alpha1.FWRule{Name: "block-bad", Action: "deny", Direction: "in", Peers: []v1alpha1.FWPeer{{Group: "bad"}}}),
	)
	g.reconcile(t)
	l := layerOf(t, g.policy(t, "block"), "block-bad")
	if l.State != v1alpha1.FWStatePending || !strings.Contains(l.Reason, "no address yet") {
		t.Errorf("rule status = %+v, want Pending: a peer VM has no address", l)
	}
}

func TestReconcile_PendingTargetIsPendingWithAllTrafficBlocked(t *testing.T) {
	// uapp has no IPAMClaim, so its address is not known: every rule on it
	// reads Pending, never Enforced, and says that all its traffic is blocked.
	g := setup(t, interceptor.Funcs{},
		ns("a", true), primaryBlue(),
		plainVM("a", "uapp", map[string]string{"app": "uapp"}),
		udnVMI("a", "uapp", "10.100.0.5"),
		udnLauncherPod("a", "uapp", "10.100.0.5"),
		grp("uapp", map[string]string{"app": "uapp"}),
		pol("u-app", v1alpha1.FWCategoryApplication, 2, 0, []string{"uapp"}, allow("lan-in", "in", v1alpha1.FWPeer{CIDR: "192.168.0.0/16"})),
	)
	g.reconcile(t)
	denyAllBoth(t, ownedNPs(g.nps(t)))
	l := layerOf(t, g.policy(t, "u-app"), "lan-in")
	if l.State != v1alpha1.FWStatePending || !strings.Contains(l.Reason, "a/uapp") || !strings.Contains(l.Reason, "all its traffic is blocked") {
		t.Errorf("rule status = %+v, want Pending: address not known, all traffic blocked", l)
	}
}

func TestReconcile_PrimaryInputFailureKeepsSecondaryAndNetworkPolicies(t *testing.T) {
	failing := false
	g := setup(t, interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if u, ok := list.(*unstructured.UnstructuredList); ok && failing && u.GroupVersionKind().Kind == "IPAMClaimList" {
				return errors.New("forbidden")
			}
			return c.List(ctx, list, opts...)
		},
	}, append(append(baseObjects(), podObjects()...), webToDB(), defaultDeny("default", "db"))...)
	g.reconcile(t)
	np := ownedNPs(g.nps(t))
	if len(np) != 1 || len(g.mnps(t)) != 1 {
		t.Fatalf("setup: want one NetworkPolicy and one MultiNetworkPolicy, got %d and %d", len(np), len(g.mnps(t)))
	}
	mnpBefore := g.mnps(t)[0].GetName()

	// The primary inputs cannot be read, and a new web VM appears on vlan250.
	failing = true
	if err := g.c.Create(context.Background(), vm("a", "web3", map[string]string{"tier": "web"}, "vlan250", "10.0.0.7")); err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.Reconcile(context.Background(), ctrl.Request{}); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("want the read error returned so the pass retries, got %v", err)
	}

	// The secondary layer still follows: db's MultiNetworkPolicy now lets web3 in.
	mnps := g.mnps(t)
	if len(mnps) != 1 || mnps[0].GetName() == mnpBefore {
		t.Fatalf("the MultiNetworkPolicy must be rewritten for web3, got %+v", mnps)
	}
	// The NetworkPolicy is kept as it was.
	if left := ownedNPs(g.nps(t)); len(left) != 1 || left[0].GetName() != np[0].GetName() {
		t.Fatalf("the NetworkPolicy must be kept, got %+v", left)
	}
	if l := layerOf(t, g.policy(t, "app"), "web-to-db"); l.State != v1alpha1.FWStateEnforced {
		t.Errorf("secondary rule status = %+v, want Enforced", l)
	}
	if l := layerOf(t, g.policy(t, "pod-app"), "client-in"); l.State != v1alpha1.FWStatePending || !strings.Contains(l.Reason, "forbidden") {
		t.Errorf("primary rule status = %+v, want Pending with the error", l)
	}
}

func TestPredicates_PassOnlyWhatTheFirewallReads(t *testing.T) {
	base := vmi("a", "web")
	base.SetGeneration(1)
	change := func(f func(u *unstructured.Unstructured)) *unstructured.Unstructured {
		u := base.DeepCopy()
		f(u)
		return u
	}
	for name, c := range map[string]struct {
		next *unstructured.Unstructured
		want bool
	}{
		"guest agent interfaces": {change(func(u *unstructured.Unstructured) {
			_ = unstructured.SetNestedSlice(u.Object, []interface{}{map[string]interface{}{"ipAddress": "10.0.0.1"}}, "status", "interfaces")
		}), false},
		"conditions": {change(func(u *unstructured.Unstructured) {
			_ = unstructured.SetNestedSlice(u.Object, []interface{}{map[string]interface{}{"type": "Ready"}}, "status", "conditions")
		}), false},
		"active pods": {change(func(u *unstructured.Unstructured) {
			_ = unstructured.SetNestedMap(u.Object, map[string]interface{}{"uid-2": "n2"}, "status", "activePods")
		}), true},
		"generation": {change(func(u *unstructured.Unstructured) { u.SetGeneration(2) }), true},
		"labels":     {change(func(u *unstructured.Unstructured) { u.SetLabels(map[string]string{"app": "x"}) }), true},
		"owner refs": {change(func(u *unstructured.Unstructured) {
			u.SetOwnerReferences([]metav1.OwnerReference{{Kind: "VPCVirtualMachine", UID: "u"}})
		}), true},
	} {
		if got := kubevirtChanged(base, c.next); got != c.want {
			t.Errorf("VM/VMI %s: changed = %v, want %v", name, got, c.want)
		}
	}

	pod := launcherPod("a", "web", "10.128.2.15")
	for name, c := range map[string]struct {
		f    func(p *corev1.Pod)
		want bool
	}{
		"conditions": {func(p *corev1.Pod) { p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady}} }, false},
		"phase":      {func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed }, true},
		"pod IPs":    {func(p *corev1.Pod) { p.Status.PodIPs = []corev1.PodIP{{IP: "10.128.2.16"}} }, true},
		"deleting":   {func(p *corev1.Pod) { now := metav1.Now(); p.DeletionTimestamp = &now }, true},
		"labels":     {func(p *corev1.Pod) { p.Labels = map[string]string{"kubevirt.io": "virt-launcher"} }, true},
	} {
		next := pod.DeepCopy()
		c.f(next)
		if got := launcherChanged(pod, next); got != c.want {
			t.Errorf("pod %s: changed = %v, want %v", name, got, c.want)
		}
	}
}
