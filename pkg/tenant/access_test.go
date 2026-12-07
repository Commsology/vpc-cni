package tenant

import (
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func tenantWith(members ...v1alpha1.TenantMember) *v1alpha1.Tenant {
	return &v1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: "blue"},
		Spec:       v1alpha1.TenantSpec{Namespaces: []string{"blue-a", "blue-b"}, Members: members},
	}
}

var anyWriteVerb = map[string]bool{"create": true, "update": true, "patch": true, "delete": true, "deletecollection": true, "*": true, "escalate": true, "bind": true, "impersonate": true}

func hasWrite(r rbacv1.PolicyRule) bool {
	for _, v := range r.Verbs {
		if anyWriteVerb[v] {
			return true
		}
	}
	return false
}

func allRules(a Access) []rbacv1.PolicyRule {
	var out []rbacv1.PolicyRule
	for _, r := range a.Roles {
		out = append(out, r.Rules...)
	}
	for _, r := range a.ClusterRoles {
		out = append(out, r.Rules...)
	}
	return out
}

func TestAccessFor_NoMembersMakesNothing(t *testing.T) {
	a, problems := AccessFor(tenantWith(), []string{"blue-a"})
	if len(a.Roles)+len(a.Bindings)+len(a.ClusterRoles)+len(a.ClusterBindings) != 0 || len(problems) != 0 {
		t.Fatalf("a tenant with no members must get no access objects, got %+v %v", a, problems)
	}
}

func TestAccessFor_OneRoleAndBindingPerOwnedNamespace(t *testing.T) {
	a, _ := AccessFor(tenantWith(
		v1alpha1.TenantMember{Kind: "User", Name: "ann", Role: "admin"},
		v1alpha1.TenantMember{Kind: "Group", Name: "readers", Role: "viewer"},
	), []string{"blue-a"})
	ns := map[string]int{}
	for _, b := range a.Bindings {
		ns[b.Namespace]++
		if b.Namespace != "blue-a" {
			t.Errorf("binding in %q: only the owned namespace blue-a is allowed", b.Namespace)
		}
	}
	if ns["blue-a"] != 2 {
		t.Fatalf("want an admin and a viewer binding in blue-a, got %v", ns)
	}
	for _, r := range a.Roles {
		if r.Namespace != "blue-a" {
			t.Errorf("role in %q: only the owned namespace blue-a is allowed", r.Namespace)
		}
	}
}

func TestAccessFor_SubjectsFollowMembers(t *testing.T) {
	a, _ := AccessFor(tenantWith(
		v1alpha1.TenantMember{Kind: "User", Name: "ann", Role: "admin"},
		v1alpha1.TenantMember{Kind: "ServiceAccount", Name: "bot", Namespace: "ci", Role: "admin"},
		v1alpha1.TenantMember{Kind: "Group", Name: "readers", Role: "viewer"},
	), []string{"blue-a"})
	got := map[string][]string{}
	for _, b := range a.Bindings {
		for _, s := range b.Subjects {
			got[b.RoleRef.Name] = append(got[b.RoleRef.Name], s.Kind+"/"+s.Namespace+"/"+s.Name)
		}
	}
	if strings.Join(got[AdminRole], ",") != "User//ann,ServiceAccount/ci/bot" {
		t.Errorf("admin subjects = %v", got[AdminRole])
	}
	if strings.Join(got[ViewerRole], ",") != "Group//readers" {
		t.Errorf("viewer subjects = %v", got[ViewerRole])
	}
}

func TestAccessFor_NoRuleWritesStatus(t *testing.T) {
	a, _ := AccessFor(tenantWith(v1alpha1.TenantMember{Kind: "User", Name: "ann", Role: "admin"}), []string{"blue-a"})
	for _, r := range allRules(a) {
		for _, res := range r.Resources {
			if strings.HasSuffix(res, "/status") && hasWrite(r) {
				t.Errorf("rule gives a write verb on %s: the quota count is read from status", res)
			}
			if res == "*" {
				t.Errorf("wildcard resource in %+v", r)
			}
		}
	}
}

func TestAccessFor_NoDirectWriteOnVNIsOrClusterScopedKinds(t *testing.T) {
	a, _ := AccessFor(tenantWith(v1alpha1.TenantMember{Kind: "User", Name: "ann", Role: "admin"}), []string{"blue-a"})
	banned := []string{"virtualnetworkinterfaces", "tenants", "workloadgroups", "firewallpolicies", "vpcsites", "vpcsubnets", "vlanattachments", "clusteruserdefinednetworks", "userdefinednetworks"}
	for _, r := range a.Roles {
		for _, rule := range r.Rules {
			for _, res := range rule.Resources {
				for _, b := range banned {
					if strings.TrimSuffix(res, "/status") == b && hasWrite(rule) {
						t.Errorf("namespaced role writes %s", res)
					}
				}
			}
		}
	}
	for _, cr := range a.ClusterRoles {
		for _, rule := range cr.Rules {
			if len(rule.Resources) != 1 || rule.Resources[0] != "vpcnetworking" || len(rule.ResourceNames) != 1 || rule.ResourceNames[0] != "blue" {
				t.Errorf("tenant cluster role may only touch vpcnetworking named blue, got %+v", rule)
			}
		}
	}
}

func TestAccessFor_AdminWritesTheFiveKinds_ViewerOnlyReads(t *testing.T) {
	a, _ := AccessFor(tenantWith(
		v1alpha1.TenantMember{Kind: "User", Name: "ann", Role: "admin"},
		v1alpha1.TenantMember{Kind: "User", Name: "vic", Role: "viewer"},
	), []string{"blue-a"})
	writable := map[string]bool{}
	for _, r := range a.Roles {
		for _, rule := range r.Rules {
			for _, res := range rule.Resources {
				if hasWrite(rule) {
					if r.Name == ViewerRole {
						t.Errorf("viewer role writes %s", res)
					}
					writable[res] = true
				}
			}
		}
	}
	for _, want := range []string{"vpcvirtualmachines", "vpcnetworkgateways", "floatingips", "vpcloadbalancers", "vpcsitevpns"} {
		if !writable[want] {
			t.Errorf("admin cannot write %s", want)
		}
	}
	if len(writable) != 5 {
		t.Errorf("admin writes %v, want exactly the five kinds", writable)
	}
}

func TestAccessFor_ClusterRoleNamesTheTenantAndSplitsRoles(t *testing.T) {
	a, _ := AccessFor(tenantWith(
		v1alpha1.TenantMember{Kind: "User", Name: "ann", Role: "admin"},
		v1alpha1.TenantMember{Kind: "User", Name: "vic", Role: "viewer"},
	), []string{"blue-a"})
	verbs := map[string]string{}
	for _, cr := range a.ClusterRoles {
		verbs[cr.Name] = strings.Join(cr.Rules[0].Verbs, ",")
	}
	if verbs["rovs-tenant-blue-viewer"] != "get" || verbs["rovs-tenant-blue-admin"] != "get,update" {
		t.Fatalf("cluster roles = %v", verbs)
	}
	if len(a.ClusterBindings) != 2 {
		t.Fatalf("want 2 cluster bindings, got %d", len(a.ClusterBindings))
	}
}

func TestAccessFor_EveryObjectCarriesTheTenantLabel(t *testing.T) {
	a, _ := AccessFor(tenantWith(v1alpha1.TenantMember{Kind: "User", Name: "ann", Role: "admin"}), []string{"blue-a"})
	check := func(kind, name string, l map[string]string) {
		if l[AccessLabel] != "blue" {
			t.Errorf("%s %s lacks the %s label: %v", kind, name, AccessLabel, l)
		}
	}
	for _, r := range a.Roles {
		check("Role", r.Name, r.Labels)
	}
	for _, r := range a.Bindings {
		check("RoleBinding", r.Name, r.Labels)
	}
	for _, r := range a.ClusterRoles {
		check("ClusterRole", r.Name, r.Labels)
	}
	for _, r := range a.ClusterBindings {
		check("ClusterRoleBinding", r.Name, r.Labels)
	}
}

func TestAccessFor_BadMembersAreSkippedAndReported(t *testing.T) {
	a, problems := AccessFor(tenantWith(
		v1alpha1.TenantMember{Kind: "User", Name: "", Role: "admin"},
		v1alpha1.TenantMember{Kind: "Robot", Name: "x", Role: "admin"},
		v1alpha1.TenantMember{Kind: "User", Name: "y", Role: "owner"},
		v1alpha1.TenantMember{Kind: "ServiceAccount", Name: "z", Role: "admin"},
		v1alpha1.TenantMember{Kind: "User", Name: "ok", Role: "viewer"},
	), []string{"blue-a"})
	if len(problems) != 4 {
		t.Fatalf("want 4 problems, got %v", problems)
	}
	for _, b := range a.Bindings {
		for _, s := range b.Subjects {
			if s.Name != "ok" {
				t.Errorf("bad member %q was bound", s.Name)
			}
		}
	}
}
