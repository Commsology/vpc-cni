package firewall

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func blueTenant() *v1alpha1.Tenant {
	return &v1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: "blue", CreationTimestamp: metav1.NewTime(epoch)},
		Spec:       v1alpha1.TenantSpec{Namespaces: []string{"a"}},
	}
}

func tenantGroup(name string, tenant string, namespaces []string, labels map[string]string) *v1alpha1.WorkloadGroup {
	g := grp(name, labels)
	g.Spec.Tenant, g.Spec.Namespaces = tenant, namespaces
	return g
}

func tenantPolicy(name, category string, applied []string, rules ...v1alpha1.FWRule) *v1alpha1.FirewallPolicy {
	p := pol(name, category, 1, 0, applied, rules...)
	p.Spec.Tenant = "blue"
	return p
}

func TestReconcile_ATenantPolicyWithinItsLimitsIsEnforced(t *testing.T) {
	objs := append(baseObjects()[:3], blueTenant(),
		tenantGroup("web", "blue", []string{"a"}, map[string]string{"tier": "web"}),
		tenantGroup("db", "blue", []string{"a"}, map[string]string{"tier": "db"}),
		tenantPolicy("allow-web", v1alpha1.FWCategoryApplication, []string{"db"}, allow("r", "in", v1alpha1.FWPeer{Group: "web"})),
		defaultDeny("default", "db"))
	g := setup(t, interceptor.Funcs{}, objs...)
	g.reconcile(t)
	if len(g.mnps(t)) == 0 {
		t.Fatal("a tenant policy inside its limits is enforced like any other")
	}
	if l := layerOf(t, g.policy(t, "allow-web"), "r"); l.State != v1alpha1.FWStateEnforced {
		t.Errorf("rule status = %+v, want Enforced", l)
	}
}

func TestReconcile_ATenantPolicyOutsideItsLimitsMakesNothingAndSaysWhy(t *testing.T) {
	cases := map[string]*v1alpha1.FirewallPolicy{
		"category":      tenantPolicy("bad", v1alpha1.FWCategoryEmergency, []string{"db"}, allow("r", "in", v1alpha1.FWPeer{Any: true})),
		"foreign group": tenantPolicy("bad", v1alpha1.FWCategoryApplication, []string{"db"}, allow("r", "in", v1alpha1.FWPeer{Group: "platform-web"})),
	}
	for name, bad := range cases {
		objs := append(baseObjects()[:3], blueTenant(),
			tenantGroup("db", "blue", []string{"a"}, map[string]string{"tier": "db"}),
			grp("platform-web", map[string]string{"tier": "web"}), bad)
		g := setup(t, interceptor.Funcs{}, objs...)
		g.reconcile(t)
		if n := len(g.mnps(t)); n != 0 {
			t.Errorf("%s: a policy outside its limits must produce nothing, got %d objects", name, n)
		}
		p := g.policy(t, "bad")
		if !meta.IsStatusConditionTrue(p.Status.Conditions, "Invalid") {
			t.Errorf("%s: conditions = %+v, want Invalid", name, p.Status.Conditions)
		}
	}
}

func TestReconcile_ATenantGroupOutsideItsNamespacesMakesItsPoliciesInvalid(t *testing.T) {
	objs := append(baseObjects()[:3], blueTenant(),
		tenantGroup("db", "blue", nil, map[string]string{"tier": "db"}), // no namespaces: would select every namespace
		tenantPolicy("p", v1alpha1.FWCategoryApplication, []string{"db"}, allow("r", "in", v1alpha1.FWPeer{Any: true})))
	g := setup(t, interceptor.Funcs{}, objs...)
	g.reconcile(t)
	if n := len(g.mnps(t)); n != 0 {
		t.Fatalf("got %d objects, want none", n)
	}
	var grpNow v1alpha1.WorkloadGroup
	if err := g.c.Get(t.Context(), client.ObjectKey{Name: "db"}, &grpNow); err != nil {
		t.Fatal(err)
	}
	ready := meta.FindStatusCondition(grpNow.Status.Conditions, "Ready")
	if ready == nil || ready.Status != metav1.ConditionFalse || !strings.Contains(ready.Message, "must list its namespaces") {
		t.Errorf("group Ready = %+v, want False naming the missing namespaces", ready)
	}
}

func TestReconcile_APlatformPolicyIsUnaffectedByTenants(t *testing.T) {
	objs := append(baseObjects(), blueTenant(), webToDB(), defaultDeny("default", "db"))
	g := setup(t, interceptor.Funcs{}, objs...)
	g.reconcile(t)
	if len(g.mnps(t)) == 0 {
		t.Fatal("a platform policy is enforced as before")
	}
}
