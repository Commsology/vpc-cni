package tenant

import (
	"fmt"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

const (
	// AccessLabel marks every access object the operator makes for a tenant.
	// Its value is the tenant name.
	AccessLabel = "vpc.rovs.ibm.com/tenant-access"

	// AdminRole and ViewerRole are the names of the Role and RoleBinding made in
	// each tenant namespace.
	AdminRole  = "rovs-tenant-admin"
	ViewerRole = "rovs-tenant-viewer"

	apiGroup = "vpc.rovs.ibm.com"
)

// Access is the Kubernetes access one Tenant's members get.
type Access struct {
	Roles           []rbacv1.Role
	Bindings        []rbacv1.RoleBinding
	ClusterRoles    []rbacv1.ClusterRole
	ClusterBindings []rbacv1.ClusterRoleBinding
}

// TenantClusterRole is the name of the cluster role that lets a member use the
// console for one tenant. role is "admin" or "viewer".
func TenantClusterRole(tenant, role string) string {
	return "rovs-tenant-" + tenant + "-" + role
}

// The kinds an admin member may create, change and delete in the tenant's
// namespaces. Status, VNIs and every cluster-scoped kind are left out on
// purpose: the quota count is read from status, a tenant gets VNIs only
// through a VM or a gateway, and a cluster-scoped object can reach other
// teams' namespaces.
var (
	tenantWritable = []string{"vpcvirtualmachines", "vpcnetworkgateways", "floatingips", "vpcloadbalancers", "vpcsitevpns"}
	tenantReadOnly = []string{"virtualnetworkinterfaces"}
	readVerbs      = []string{"get", "list", "watch"}
	writeVerbs     = []string{"create", "update", "patch", "delete"}
)

// AccessFor builds the access objects for a Tenant's members in the given
// namespaces. Pass only the namespaces the tenant owns: a namespace it lost in
// a conflict must not appear. Members that cannot be bound are skipped and
// reported in the second result. A tenant with no valid members gets nothing.
func AccessFor(t *v1alpha1.Tenant, namespaces []string) (Access, []string) {
	var a Access
	var problems []string
	subjects := map[string][]rbacv1.Subject{}
	for _, m := range t.Spec.Members {
		s, err := subjectOf(m)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		subjects[m.Role] = append(subjects[m.Role], s)
	}
	if len(subjects) == 0 {
		return a, problems
	}

	labels := map[string]string{AccessLabel: t.Name, "app.kubernetes.io/managed-by": "rovs-vpc-cni-lite"}
	for _, role := range []string{"admin", "viewer"} {
		subs := subjects[role]
		if len(subs) == 0 {
			continue
		}
		roleName := AdminRole
		if role == "viewer" {
			roleName = ViewerRole
		}
		for _, ns := range namespaces {
			a.Roles = append(a.Roles, rbacv1.Role{
				ObjectMeta: metav1.ObjectMeta{Name: roleName, Namespace: ns, Labels: copyLabels(labels)},
				Rules:      namespacedRules(role == "admin"),
			})
			a.Bindings = append(a.Bindings, rbacv1.RoleBinding{
				ObjectMeta: metav1.ObjectMeta{Name: roleName, Namespace: ns, Labels: copyLabels(labels)},
				RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: roleName},
				Subjects:   subs,
			})
		}
		verbs := []string{"get"}
		if role == "admin" {
			verbs = []string{"get", "update"}
		}
		crName := TenantClusterRole(t.Name, role)
		a.ClusterRoles = append(a.ClusterRoles, rbacv1.ClusterRole{
			ObjectMeta: metav1.ObjectMeta{Name: crName, Labels: copyLabels(labels)},
			Rules: []rbacv1.PolicyRule{{
				APIGroups: []string{apiGroup}, Resources: []string{"vpcnetworking"},
				ResourceNames: []string{t.Name}, Verbs: verbs,
			}},
		})
		a.ClusterBindings = append(a.ClusterBindings, rbacv1.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: crName, Labels: copyLabels(labels)},
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: crName},
			Subjects:   subs,
		})
	}
	return a, problems
}

func namespacedRules(admin bool) []rbacv1.PolicyRule {
	var rules []rbacv1.PolicyRule
	var read []string
	for _, k := range tenantWritable {
		read = append(read, k, k+"/status")
	}
	for _, k := range tenantReadOnly {
		read = append(read, k, k+"/status")
	}
	rules = append(rules, rbacv1.PolicyRule{APIGroups: []string{apiGroup}, Resources: read, Verbs: readVerbs})
	if admin {
		rules = append(rules, rbacv1.PolicyRule{APIGroups: []string{apiGroup}, Resources: append([]string(nil), tenantWritable...), Verbs: writeVerbs})
	}
	// What the console pages read about the tenant's VMs.
	rules = append(rules, rbacv1.PolicyRule{
		APIGroups: []string{"kubevirt.io"}, Resources: []string{"virtualmachines", "virtualmachineinstances"}, Verbs: readVerbs,
	})
	return rules
}

func subjectOf(m v1alpha1.TenantMember) (rbacv1.Subject, error) {
	if m.Name == "" {
		return rbacv1.Subject{}, fmt.Errorf("member with no name (kind %q)", m.Kind)
	}
	if m.Role != "admin" && m.Role != "viewer" {
		return rbacv1.Subject{}, fmt.Errorf("member %s: role %q is not admin or viewer", m.Name, m.Role)
	}
	switch m.Kind {
	case "User":
		return rbacv1.Subject{Kind: rbacv1.UserKind, APIGroup: rbacv1.GroupName, Name: m.Name}, nil
	case "Group":
		return rbacv1.Subject{Kind: rbacv1.GroupKind, APIGroup: rbacv1.GroupName, Name: m.Name}, nil
	case "ServiceAccount":
		if m.Namespace == "" {
			return rbacv1.Subject{}, fmt.Errorf("member %s: a ServiceAccount needs a namespace", m.Name)
		}
		return rbacv1.Subject{Kind: rbacv1.ServiceAccountKind, Name: m.Name, Namespace: m.Namespace}, nil
	}
	return rbacv1.Subject{}, fmt.Errorf("member %s: kind %q is not User, Group or ServiceAccount", m.Name, m.Kind)
}

func copyLabels(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
