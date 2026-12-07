package tenant

import (
	"context"
	"strings"
	"testing"
	"time"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
)

func accessSetup(t *testing.T, manage bool, objs ...client.Object) (*Reconciler, client.Client) {
	t.Helper()
	s := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := rbacv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).WithStatusSubresource(&v1alpha1.Tenant{}).Build()
	hr := &fakeHeadroom{}
	return &Reconciler{
		Client:       c,
		Admit:        &tenant.Admitter{Dir: &tenant.Directory{Reader: c}, Reader: c, Headroom: hr},
		Headroom:     hr,
		ManageAccess: manage,
		NetworkResolver: func(context.Context, string, string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet"}, nil
		},
	}, c
}

func reconcileOnce(t *testing.T, r *Reconciler, name string) {
	t.Helper()
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name}}); err != nil {
		t.Fatalf("Reconcile %s: %v", name, err)
	}
}

func member(kind, name, role string) v1alpha1.TenantMember {
	return v1alpha1.TenantMember{Kind: kind, Name: name, Role: role}
}

func countLabelled(t *testing.T, c client.Client, tenantName string) (roles, bindings, croles, cbindings int) {
	t.Helper()
	sel := client.MatchingLabels{tenant.AccessLabel: tenantName}
	var rl rbacv1.RoleList
	var bl rbacv1.RoleBindingList
	var cl rbacv1.ClusterRoleList
	var cbl rbacv1.ClusterRoleBindingList
	for _, err := range []error{c.List(context.Background(), &rl, sel), c.List(context.Background(), &bl, sel), c.List(context.Background(), &cl, sel), c.List(context.Background(), &cbl, sel)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return len(rl.Items), len(bl.Items), len(cl.Items), len(cbl.Items)
}

func TestAccess_OffByDefaultMakesNothing(t *testing.T) {
	tn := tnt("blue", 0, v1alpha1.TenantSpec{Namespaces: []string{"blue-a"}, Members: []v1alpha1.TenantMember{member("User", "ann", "admin")}})
	r, c := accessSetup(t, false, tn)
	reconcileOnce(t, r, "blue")
	if a, b, d, e := countLabelled(t, c, "blue"); a+b+d+e != 0 {
		t.Fatalf("access objects made with ManageAccess off: %d %d %d %d", a, b, d, e)
	}
}

func TestAccess_MembersGetObjectsOwnedByTheTenant(t *testing.T) {
	tn := tnt("blue", 0, v1alpha1.TenantSpec{Namespaces: []string{"blue-a", "blue-b"}, Members: []v1alpha1.TenantMember{member("User", "ann", "admin"), member("Group", "g", "viewer")}})
	tn.UID = "uid-blue"
	r, c := accessSetup(t, true, tn)
	reconcileOnce(t, r, "blue")
	roles, bindings, croles, cbindings := countLabelled(t, c, "blue")
	if roles != 4 || bindings != 4 || croles != 2 || cbindings != 2 {
		t.Fatalf("roles %d bindings %d clusterroles %d clusterbindings %d, want 4 4 2 2", roles, bindings, croles, cbindings)
	}
	var cr rbacv1.ClusterRole
	if err := c.Get(context.Background(), types.NamespacedName{Name: "rovs-tenant-blue-admin"}, &cr); err != nil {
		t.Fatal(err)
	}
	if len(cr.OwnerReferences) != 1 || cr.OwnerReferences[0].UID != "uid-blue" {
		t.Errorf("cluster role is not owned by the Tenant, so deleting the Tenant would leave it: %+v", cr.OwnerReferences)
	}
}

func TestAccess_OnlyNamespacesTheTenantWon(t *testing.T) {
	older := tnt("blue", 0, v1alpha1.TenantSpec{Namespaces: []string{"shared"}, Members: []v1alpha1.TenantMember{member("User", "ann", "admin")}})
	newer := tnt("red", time.Hour, v1alpha1.TenantSpec{Namespaces: []string{"shared", "red-a"}, Members: []v1alpha1.TenantMember{member("User", "rob", "admin")}})
	r, c := accessSetup(t, true, older, newer)
	reconcileOnce(t, r, "red")
	var rl rbacv1.RoleList
	if err := c.List(context.Background(), &rl, client.MatchingLabels{tenant.AccessLabel: "red"}); err != nil {
		t.Fatal(err)
	}
	for _, role := range rl.Items {
		if role.Namespace == "shared" {
			t.Fatalf("red got access in a namespace that belongs to blue")
		}
	}
	if len(rl.Items) != 1 || rl.Items[0].Namespace != "red-a" {
		t.Fatalf("want one role in red-a, got %+v", rl.Items)
	}
}

func TestAccess_RemovedMemberAndDroppedNamespaceAreCleaned(t *testing.T) {
	tn := tnt("blue", 0, v1alpha1.TenantSpec{Namespaces: []string{"blue-a", "blue-b"}, Members: []v1alpha1.TenantMember{member("User", "ann", "admin"), member("User", "vic", "viewer")}})
	r, c := accessSetup(t, true, tn)
	reconcileOnce(t, r, "blue")

	var cur v1alpha1.Tenant
	if err := c.Get(context.Background(), types.NamespacedName{Name: "blue"}, &cur); err != nil {
		t.Fatal(err)
	}
	cur.Spec.Members = cur.Spec.Members[:1] // viewer leaves
	cur.Spec.Namespaces = []string{"blue-a"}
	if err := c.Update(context.Background(), &cur); err != nil {
		t.Fatal(err)
	}
	reconcileOnce(t, r, "blue")
	roles, bindings, croles, cbindings := countLabelled(t, c, "blue")
	if roles != 1 || bindings != 1 || croles != 1 || cbindings != 1 {
		t.Fatalf("after the change: %d %d %d %d, want 1 1 1 1", roles, bindings, croles, cbindings)
	}
}

func TestAccess_RemovingAllMembersRemovesAllAccess(t *testing.T) {
	tn := tnt("blue", 0, v1alpha1.TenantSpec{Namespaces: []string{"blue-a"}, Members: []v1alpha1.TenantMember{member("User", "ann", "admin")}})
	r, c := accessSetup(t, true, tn)
	reconcileOnce(t, r, "blue")
	var cur v1alpha1.Tenant
	_ = c.Get(context.Background(), types.NamespacedName{Name: "blue"}, &cur)
	cur.Spec.Members = nil
	if err := c.Update(context.Background(), &cur); err != nil {
		t.Fatal(err)
	}
	reconcileOnce(t, r, "blue")
	if a, b, d, e := countLabelled(t, c, "blue"); a+b+d+e != 0 {
		t.Fatalf("access left behind: %d %d %d %d", a, b, d, e)
	}
}

func TestAccess_DoesNotTakeOverSomeoneElsesRole(t *testing.T) {
	foreign := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: tenant.AdminRole, Namespace: "blue-a"},
		Rules:      []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"pods"}, Verbs: []string{"get"}}},
	}
	tn := tnt("blue", 0, v1alpha1.TenantSpec{Namespaces: []string{"blue-a"}, Members: []v1alpha1.TenantMember{member("User", "ann", "admin")}})
	r, c := accessSetup(t, true, tn, foreign)
	reconcileOnce(t, r, "blue")
	var got rbacv1.Role
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: "blue-a", Name: tenant.AdminRole}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Rules[0].Resources[0] != "pods" || got.Labels[tenant.AccessLabel] != "" {
		t.Fatalf("an object the operator did not make was changed: %+v", got)
	}
	var cur v1alpha1.Tenant
	_ = c.Get(context.Background(), types.NamespacedName{Name: "blue"}, &cur)
	cond := meta.FindStatusCondition(cur.Status.Conditions, "AccessReady")
	if cond == nil || cond.Status != metav1.ConditionFalse || !strings.Contains(cond.Message, tenant.AdminRole) {
		t.Fatalf("AccessReady should be False and name the clash, got %+v", cond)
	}
}

func TestAccess_RepairsAnEditedRole(t *testing.T) {
	tn := tnt("blue", 0, v1alpha1.TenantSpec{Namespaces: []string{"blue-a"}, Members: []v1alpha1.TenantMember{member("User", "ann", "admin")}})
	r, c := accessSetup(t, true, tn)
	reconcileOnce(t, r, "blue")
	var role rbacv1.Role
	key := types.NamespacedName{Namespace: "blue-a", Name: tenant.AdminRole}
	if err := c.Get(context.Background(), key, &role); err != nil {
		t.Fatal(err)
	}
	role.Rules = append(role.Rules, rbacv1.PolicyRule{APIGroups: []string{"*"}, Resources: []string{"*"}, Verbs: []string{"*"}})
	if err := c.Update(context.Background(), &role); err != nil {
		t.Fatal(err)
	}
	reconcileOnce(t, r, "blue")
	if err := c.Get(context.Background(), key, &role); err != nil {
		t.Fatal(err)
	}
	for _, rule := range role.Rules {
		for _, v := range rule.Verbs {
			if v == "*" {
				t.Fatalf("a wildcard rule added by hand was kept: %+v", role.Rules)
			}
		}
	}
}

func TestAccess_BadMemberIsReportedInAccessReady(t *testing.T) {
	tn := tnt("blue", 0, v1alpha1.TenantSpec{Namespaces: []string{"blue-a"}, Members: []v1alpha1.TenantMember{member("Robot", "x", "admin"), member("User", "ann", "admin")}})
	r, c := accessSetup(t, true, tn)
	reconcileOnce(t, r, "blue")
	var cur v1alpha1.Tenant
	_ = c.Get(context.Background(), types.NamespacedName{Name: "blue"}, &cur)
	cond := meta.FindStatusCondition(cur.Status.Conditions, "AccessReady")
	if cond == nil || cond.Status != metav1.ConditionFalse || !strings.Contains(cond.Message, "Robot") {
		t.Fatalf("want AccessReady False naming the bad member, got %+v", cond)
	}
}
