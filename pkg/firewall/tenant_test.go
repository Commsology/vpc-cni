package firewall

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func tenantObj(name string, age time.Duration, namespaces []string, shared ...string) v1alpha1.Tenant {
	return v1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC).Add(age))},
		Spec:       v1alpha1.TenantSpec{Namespaces: namespaces, Allow: v1alpha1.TenantAllow{SharedNetworks: shared}},
	}
}

func withNetworks(t v1alpha1.Tenant, nets ...string) v1alpha1.Tenant {
	t.Spec.Allow.Networks = nets
	return t
}

func tGroup(name, tenant string, namespaces []string, networks ...string) v1alpha1.WorkloadGroup {
	g := group(name, map[string]string{"app": name})
	g.Spec.Tenant, g.Spec.Namespaces, g.Spec.Networks = tenant, namespaces, networks
	return g
}

func tPolicy(name, tenant, category string, applied []string, rules ...v1alpha1.FWRule) v1alpha1.FirewallPolicy {
	return v1alpha1.FirewallPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       v1alpha1.FirewallPolicySpec{Tenant: tenant, Category: category, AppliedTo: applied, Rules: rules},
	}
}

func tRule(name string, peers ...v1alpha1.FWPeer) v1alpha1.FWRule {
	return v1alpha1.FWRule{Name: name, Action: "allow", Direction: "in", Peers: peers}
}

func mustMention(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want one mentioning %q", err, want)
	}
}

func TestCheckTenants_PlatformObjectsAreNotChecked(t *testing.T) {
	got := CheckTenants(
		[]v1alpha1.WorkloadGroup{group("all", map[string]string{"a": "b"})},
		[]v1alpha1.FirewallPolicy{tPolicy("p", "", v1alpha1.FWCategoryEmergency, []string{"all"})},
		nil)
	if len(got.Groups) != 0 || len(got.Policies) != 0 {
		t.Fatalf("a platform group that selects every namespace and a platform Emergency policy are allowed, got %+v", got)
	}
}

func TestCheckTenants_ATenantGroupMustListItsNamespacesAndOnlyItsOwn(t *testing.T) {
	tenants := []v1alpha1.Tenant{tenantObj("blue", 0, []string{"blue-a"}), tenantObj("red", time.Hour, []string{"red-a"})}
	got := CheckTenants([]v1alpha1.WorkloadGroup{
		tGroup("none", "blue", nil),
		tGroup("foreign", "blue", []string{"blue-a", "red-a"}),
		tGroup("ghost", "gone", []string{"x"}),
		tGroup("ok", "blue", []string{"blue-a"}),
	}, nil, tenants)
	mustMention(t, got.Groups["none"], "must list its namespaces")
	mustMention(t, got.Groups["foreign"], `namespace "red-a" is not in tenant "blue"`)
	mustMention(t, got.Groups["ghost"], `tenant "gone" does not exist`)
	if got.Groups["ok"] != nil {
		t.Errorf("a group inside its tenant is fine, got %v", got.Groups["ok"])
	}
}

func TestCheckTenants_ANamespaceLostInAConflictIsNotTheTenants(t *testing.T) {
	tenants := []v1alpha1.Tenant{tenantObj("old", 0, []string{"shared"}), tenantObj("new", time.Hour, []string{"shared"})}
	got := CheckTenants([]v1alpha1.WorkloadGroup{tGroup("g", "new", []string{"shared"})}, nil, tenants)
	mustMention(t, got.Groups["g"], `namespace "shared" is not in tenant "new"`)
}

func TestCheckTenants_ATenantPolicyUsesTheApplicationCategoryOnly(t *testing.T) {
	tenants := []v1alpha1.Tenant{tenantObj("blue", 0, []string{"blue-a"})}
	groups := []v1alpha1.WorkloadGroup{tGroup("g", "blue", []string{"blue-a"})}
	for _, cat := range []string{v1alpha1.FWCategoryEmergency, v1alpha1.FWCategoryInfrastructure, v1alpha1.FWCategoryEnvironment, v1alpha1.FWCategoryDefault} {
		got := CheckTenants(groups, []v1alpha1.FirewallPolicy{tPolicy("p", "blue", cat, []string{"g"})}, tenants)
		mustMention(t, got.Policies["p"], "Application category only")
	}
	got := CheckTenants(groups, []v1alpha1.FirewallPolicy{tPolicy("p", "blue", v1alpha1.FWCategoryApplication, []string{"g"})}, tenants)
	if got.Policies["p"] != nil {
		t.Errorf("an Application policy over the tenant's own group is fine, got %v", got.Policies["p"])
	}
}

func TestCheckTenants_ATenantPolicyProtectsAndNamesOnlyItsOwnGroups(t *testing.T) {
	tenants := []v1alpha1.Tenant{tenantObj("blue", 0, []string{"blue-a"}), tenantObj("red", time.Hour, []string{"red-a"})}
	groups := []v1alpha1.WorkloadGroup{
		tGroup("mine", "blue", []string{"blue-a"}),
		tGroup("theirs", "red", []string{"red-a"}),
		group("platform", map[string]string{"x": "y"}),
	}
	app := v1alpha1.FWCategoryApplication
	got := CheckTenants(groups, []v1alpha1.FirewallPolicy{
		tPolicy("applies-theirs", "blue", app, []string{"theirs"}),
		tPolicy("applies-platform", "blue", app, []string{"platform"}),
		tPolicy("peer-theirs", "blue", app, []string{"mine"}, tRule("r", v1alpha1.FWPeer{Group: "theirs"})),
		tPolicy("peer-cidr", "blue", app, []string{"mine"}, tRule("r", v1alpha1.FWPeer{CIDR: "10.0.0.0/24"}, v1alpha1.FWPeer{Group: "mine"}, v1alpha1.FWPeer{Any: true})),
	}, tenants)
	mustMention(t, got.Policies["applies-theirs"], `appliedTo names the group "theirs", which is not tenant "blue"'s`)
	mustMention(t, got.Policies["applies-platform"], `appliedTo names the group "platform", which is not tenant "blue"'s`)
	mustMention(t, got.Policies["peer-theirs"], `rule "r" names the group "theirs", which is not tenant "blue"'s`)
	if got.Policies["peer-cidr"] != nil {
		t.Errorf("own groups, address blocks and any are fine as peers, got %v", got.Policies["peer-cidr"])
	}
}

func TestCheckTenants_PerimeterTooOnlyOnNetworksExclusiveToTheTenant(t *testing.T) {
	blue := withNetworks(tenantObj("blue", 0, []string{"blue-a"}, "common"), "blue-net")
	red := withNetworks(tenantObj("red", time.Hour, []string{"red-a"}, "red-shared"), "red-net")
	groups := []v1alpha1.WorkloadGroup{
		tGroup("on-shared", "blue", []string{"blue-a"}, "common"),
		tGroup("on-own", "blue", []string{"blue-a"}, "blue-net"),
		tGroup("on-own-udn", "blue", []string{"blue-a"}, "blue-a/primary"),
		tGroup("on-foreign-udn", "blue", []string{"blue-a"}, "red-a/primary"),
		tGroup("on-default", "blue", []string{"blue-a"}, "default"),
		tGroup("on-unlisted", "blue", []string{"blue-a"}, "nobody-listed-this"),
		tGroup("mixed", "blue", []string{"blue-a"}, "blue-net", "common"),
		tGroup("anywhere", "blue", []string{"blue-a"}),
	}
	perim := tRule("r", v1alpha1.FWPeer{Any: true})
	perim.Enforce = v1alpha1.FWEnforcePerimeter
	app := v1alpha1.FWCategoryApplication
	var policies []v1alpha1.FirewallPolicy
	for _, g := range groups {
		policies = append(policies, tPolicy("p-"+g.Name, "blue", app, []string{g.Name}, perim))
	}
	got := CheckTenants(groups, policies, []v1alpha1.Tenant{blue, red})
	for _, name := range []string{"on-own", "on-own-udn"} {
		if got.Policies["p-"+name] != nil {
			t.Errorf("%s: PerimeterToo on the tenant's own network is fine, got %v", name, got.Policies["p-"+name])
		}
	}
	for _, name := range []string{"on-shared", "on-foreign-udn", "on-default", "on-unlisted", "mixed", "anywhere"} {
		if got.Policies["p-"+name] == nil {
			t.Errorf("%s: PerimeterToo must be refused: the group names a network that is not exclusively the tenant's", name)
		}
	}
	mustMention(t, got.Policies["p-on-shared"], `"common"`)
	mustMention(t, got.Policies["p-anywhere"], "groups that name their networks")
}

func TestCheckTenants_ANetworkAnotherTenantSharesIsNotExclusive(t *testing.T) {
	blue := withNetworks(tenantObj("blue", 0, []string{"blue-a"}), "blue-net")
	red := tenantObj("red", time.Hour, []string{"red-a"}, "blue-net")
	g := tGroup("g", "blue", []string{"blue-a"}, "blue-net")
	perim := tRule("r", v1alpha1.FWPeer{Any: true})
	perim.Enforce = v1alpha1.FWEnforcePerimeter
	got := CheckTenants([]v1alpha1.WorkloadGroup{g}, []v1alpha1.FirewallPolicy{tPolicy("p", "blue", v1alpha1.FWCategoryApplication, []string{"g"}, perim)}, []v1alpha1.Tenant{blue, red})
	mustMention(t, got.Policies["p"], `"blue-net"`)
}

func TestNewPlanFor_ATenantPolicyCannotTakeAPlatformPolicysSlot(t *testing.T) {
	tenants := []v1alpha1.Tenant{tenantObj("blue", 0, []string{"blue-a"})}
	groups := []v1alpha1.WorkloadGroup{
		group("platform-g", map[string]string{"x": "y"}),
		tGroup("blue-g", "blue", []string{"blue-a"}),
	}
	app := v1alpha1.FWCategoryApplication
	older := func(p v1alpha1.FirewallPolicy, age time.Duration) v1alpha1.FirewallPolicy {
		p.CreationTimestamp = metav1.NewTime(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC).Add(age))
		p.Spec.Sequence = 10
		return p
	}
	// The tenant policy is OLDER and has the same category and sequence.
	policies := []v1alpha1.FirewallPolicy{
		older(tPolicy("blue-p", "blue", app, []string{"blue-g"}, tRule("r", v1alpha1.FWPeer{Any: true})), 0),
		older(tPolicy("platform-p", "", app, []string{"platform-g"}, tRule("r", v1alpha1.FWPeer{Any: true})), time.Hour),
	}
	plan := NewPlanFor(groups, policies, nil, CheckTenants(groups, policies, tenants))
	if _, dropped := plan.Conflicts["platform-p"]; dropped {
		t.Fatal("a platform policy must never lose its slot to a tenant policy, however old")
	}
	if _, dropped := plan.Conflicts["blue-p"]; !dropped {
		t.Fatal("the tenant policy gives way to the platform policy at the same slot")
	}
	names := map[string]bool{}
	for _, p := range plan.Valid {
		names[p.Name] = true
	}
	if !names["platform-p"] {
		t.Errorf("valid = %v, want the platform policy", names)
	}
}

func TestNewPlanFor_TwoTenantsMayUseTheSameSequence_OneTenantMayNot(t *testing.T) {
	tenants := []v1alpha1.Tenant{tenantObj("blue", 0, []string{"blue-a"}), tenantObj("red", time.Hour, []string{"red-a"})}
	groups := []v1alpha1.WorkloadGroup{tGroup("bg", "blue", []string{"blue-a"}), tGroup("rg", "red", []string{"red-a"})}
	app := v1alpha1.FWCategoryApplication
	mk := func(name, tenant string, applied string, age time.Duration) v1alpha1.FirewallPolicy {
		p := tPolicy(name, tenant, app, []string{applied}, tRule("r", v1alpha1.FWPeer{Any: true}))
		p.Spec.Sequence = 5
		p.CreationTimestamp = metav1.NewTime(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC).Add(age))
		return p
	}
	policies := []v1alpha1.FirewallPolicy{
		mk("blue-1", "blue", "bg", 0), mk("red-1", "red", "rg", time.Minute), mk("blue-2", "blue", "bg", 2*time.Minute),
	}
	plan := NewPlanFor(groups, policies, nil, CheckTenants(groups, policies, tenants))
	if _, c := plan.Conflicts["red-1"]; c {
		t.Error("another tenant's policy at the same sequence is no conflict: their groups never overlap")
	}
	if _, c := plan.Conflicts["blue-2"]; !c {
		t.Error("two policies of one tenant at the same slot conflict; the older keeps it")
	}
}

func TestNewPlanFor_ATenantPolicyOutsideApplicationTakesNoSlotAndNoDefaultDeny(t *testing.T) {
	tenants := []v1alpha1.Tenant{tenantObj("blue", 0, []string{"blue-a"})}
	groups := []v1alpha1.WorkloadGroup{
		group("platform-g", map[string]string{"x": "y"}),
		tGroup("bg", "blue", []string{"blue-a"}),
	}
	deny := tPolicy("squat-default", "blue", v1alpha1.FWCategoryDefault, []string{"bg"})
	deny.Spec.DefaultAction, deny.Spec.Acknowledge = "deny", true
	emergency := tPolicy("squat-emergency", "blue", v1alpha1.FWCategoryEmergency, []string{"bg"})
	emergency.Spec.Sequence = 1
	platform := tPolicy("platform-emergency", "", v1alpha1.FWCategoryEmergency, []string{"platform-g"}, tRule("r", v1alpha1.FWPeer{Any: true}))
	platform.Spec.Sequence = 1
	platform.CreationTimestamp = metav1.NewTime(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) // newer than the squatter
	policies := []v1alpha1.FirewallPolicy{deny, emergency, platform}
	plan := NewPlanFor(groups, policies, nil, CheckTenants(groups, policies, tenants))
	if _, c := plan.Conflicts["platform-emergency"]; c {
		t.Fatal("a tenant policy outside Application must not take an Emergency slot")
	}
	for _, p := range plan.Valid {
		if p.Name != "platform-emergency" {
			t.Errorf("policy %s is enforced; only the platform policy may be", p.Name)
		}
	}
}

func TestNewPlanFor_ATenantViolationMakesTheGroupAndItsPoliciesInvalid(t *testing.T) {
	tenants := []v1alpha1.Tenant{tenantObj("blue", 0, []string{"blue-a"})}
	groups := []v1alpha1.WorkloadGroup{tGroup("wide", "blue", nil)}
	app := v1alpha1.FWCategoryApplication
	policies := []v1alpha1.FirewallPolicy{
		tPolicy("on-wide", "blue", app, []string{"wide"}, tRule("r", v1alpha1.FWPeer{Any: true})),
		tPolicy("emergency", "blue", v1alpha1.FWCategoryEmergency, []string{"wide"}),
	}
	plan := NewPlanFor(groups, policies, nil, CheckTenants(groups, policies, tenants))
	if len(plan.Valid) != 0 {
		t.Fatalf("no policy may be enforced, got %d valid", len(plan.Valid))
	}
	mustMention(t, plan.Invalid["on-wide"], "must list its namespaces")
	mustMention(t, plan.Invalid["emergency"], "Application category only")
	if plan.Resolved["wide"].Invalid == nil {
		t.Error("the group is invalid, so a policy that names it is too")
	}
	if plan.Hold {
		t.Error("a faulty tenant policy must not hold the VPC groups of everyone else")
	}
}

func TestNewPlan_WithoutTenantRulesIsAsBefore(t *testing.T) {
	groups := []v1alpha1.WorkloadGroup{group("g", map[string]string{"a": "b"})}
	policies := []v1alpha1.FirewallPolicy{tPolicy("p", "", v1alpha1.FWCategoryEnvironment, []string{"g"}, tRule("r", v1alpha1.FWPeer{Any: true}))}
	if plan := NewPlan(groups, policies, nil); len(plan.Valid) != 1 || len(plan.Invalid) != 0 {
		t.Fatalf("plan = %+v", plan)
	}
}

func TestNewPlanFor_AFaultyTenantPolicyNeverHoldsEnforcementForOthers(t *testing.T) {
	tenants := []v1alpha1.Tenant{tenantObj("blue", 0, []string{"blue-a"})}
	groups := []v1alpha1.WorkloadGroup{tGroup("bg", "blue", []string{"blue-a"})}
	app := v1alpha1.FWCategoryApplication
	for name, pol := range map[string]v1alpha1.FirewallPolicy{
		"names a group that does not exist": tPolicy("p", "blue", app, []string{"ghost"}, tRule("r", v1alpha1.FWPeer{Any: true})),
		"breaks the tenant limits":          tPolicy("p", "blue", v1alpha1.FWCategoryEmergency, []string{"bg"}),
	} {
		policies := []v1alpha1.FirewallPolicy{pol}
		plan := NewPlanFor(groups, policies, nil, CheckTenants(groups, policies, tenants))
		if plan.Hold {
			t.Errorf("%s: one tenant's mistake must not freeze the VPC groups of everyone else", name)
		}
	}
	platform := tPolicy("p", "", app, []string{"ghost"}, tRule("r", v1alpha1.FWPeer{Any: true}))
	if plan := NewPlanFor(nil, []v1alpha1.FirewallPolicy{platform}, nil, TenantRules{}); !plan.Hold {
		t.Error("a faulty platform policy still holds enforcement, as before")
	}
}

func rowsOf(t *testing.T, groups []v1alpha1.WorkloadGroup, policies []v1alpha1.FirewallPolicy, tenants []v1alpha1.Tenant) map[string]string {
	t.Helper()
	plan := NewPlanFor(groups, policies, nil, CheckTenants(groups, policies, tenants))
	problems := map[string]string{}
	for _, r := range Rows(plan, policies) {
		problems[r.Policy] = r.Problem
	}
	return problems
}

func TestRows_OnlyPoliciesOfTheSameOwnerContestASlot(t *testing.T) {
	tenants := []v1alpha1.Tenant{tenantObj("blue", 0, []string{"blue-a"})}
	groups := []v1alpha1.WorkloadGroup{group("pg", map[string]string{"x": "y"}), tGroup("bg", "blue", []string{"blue-a"})}
	app := v1alpha1.FWCategoryApplication
	at := func(p v1alpha1.FirewallPolicy, seq int32, age time.Duration) v1alpha1.FirewallPolicy {
		p.Spec.Sequence = seq
		p.CreationTimestamp = metav1.NewTime(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC).Add(age))
		return p
	}
	any := tRule("r", v1alpha1.FWPeer{Any: true})

	// a platform policy and a tenant policy at one slot: the tenant's gives way,
	// and the platform row does not name the tenant's policy.
	got := rowsOf(t, groups, []v1alpha1.FirewallPolicy{
		at(tPolicy("platform", "", app, []string{"pg"}, any), 5, 0),
		at(tPolicy("blue--p", "blue", app, []string{"bg"}, any), 5, time.Hour),
	}, tenants)
	if got["platform"] != "" {
		t.Errorf("the platform row must not mention a tenant's policy, got %q", got["platform"])
	}
	if got["blue--p"] == "" {
		t.Error("the tenant row says it is not enforced")
	}

	// two policies of one tenant: the older row is contested and names the newer.
	got = rowsOf(t, groups, []v1alpha1.FirewallPolicy{
		at(tPolicy("blue--a", "blue", app, []string{"bg"}, any), 7, 0),
		at(tPolicy("blue--b", "blue", app, []string{"bg"}, any), 7, time.Hour),
	}, tenants)
	if !strings.Contains(got["blue--a"], "blue--b") {
		t.Errorf("the older policy of the same owner is contested by the newer: %q", got["blue--a"])
	}

	// a tenant policy that breaks its limits takes no slot and contests nothing.
	got = rowsOf(t, groups, []v1alpha1.FirewallPolicy{
		at(tPolicy("squat", "blue", v1alpha1.FWCategoryEmergency, []string{"bg"}, any), 1, 0),
		at(tPolicy("platform-e", "", v1alpha1.FWCategoryEmergency, []string{"pg"}, any), 1, time.Hour),
	}, tenants)
	if got["platform-e"] != "" {
		t.Errorf("a squatter must not contest the platform's slot: %q", got["platform-e"])
	}
}
