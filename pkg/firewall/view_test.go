package firewall

import (
	"reflect"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func viewWorld() (Plan, []v1alpha1.FirewallPolicy) {
	vms := []v1alpha1.VPCVirtualMachine{
		vvm("a", "web", map[string]string{"tier": "web"}, [2]string{"vlan250", "10.0.0.5"}),
		vvm("a", "db", map[string]string{"tier": "db"}, [2]string{"vlan250", "10.0.0.9"}),
		vvm("a", "lone", nil, [2]string{"vlan250", "10.0.0.20"}),
	}
	groups := []v1alpha1.WorkloadGroup{
		group("web", map[string]string{"tier": "web"}),
		group("db", map[string]string{"tier": "db"}),
	}
	policies := []v1alpha1.FirewallPolicy{
		rulePolicy("to-web", v1alpha1.FWCategoryApplication, 10, []string{"web"},
			allowRule("https", "in", []v1alpha1.FWPeer{{Any: true}}, v1alpha1.FWService{Protocol: "TCP", Port: 443}),
			allowRule("chat", "both", []v1alpha1.FWPeer{{Group: "db"}})),
		rulePolicy("to-db", v1alpha1.FWCategoryApplication, 20, []string{"db"},
			allowRule("sql", "in", []v1alpha1.FWPeer{{Group: "web"}}, v1alpha1.FWService{Protocol: "TCP", Port: 5432})),
	}
	return NewPlan(groups, policies, WorkloadsFromVPCVMs(vms)), policies
}

func TestRows_GlobalOrder(t *testing.T) {
	plan, _ := viewWorld()
	pols := []v1alpha1.FirewallPolicy{
		rulePolicy("app20", v1alpha1.FWCategoryApplication, 20, []string{"web"}, allowRule("r", "in", []v1alpha1.FWPeer{{Any: true}})),
		rulePolicy("emerg5", v1alpha1.FWCategoryEmergency, 5, []string{"web"}, allowRule("r", "in", []v1alpha1.FWPeer{{Any: true}})),
		rulePolicy("app10", v1alpha1.FWCategoryApplication, 10, []string{"web"}, allowRule("r", "in", []v1alpha1.FWPeer{{Any: true}})),
	}
	rows := Rows(plan, pols)
	var got []string
	for i, r := range rows {
		if r.Position != i+1 {
			t.Errorf("row %d has position %d", i, r.Position)
		}
		got = append(got, r.Policy)
	}
	if want := []string{"emerg5", "app10", "app20"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func TestRows_FormatsPeersServicesAndLayers(t *testing.T) {
	plan, pols := viewWorld()
	end := int32(5010)
	pols[0].Spec.Rules = append(pols[0].Spec.Rules, allowRule("range", "out",
		[]v1alpha1.FWPeer{{CIDR: "10.0.0.0/8"}}, v1alpha1.FWService{Protocol: "UDP", Port: 5000, EndPort: &end}))
	pols[0].Status.Rules = []v1alpha1.FWRuleStatus{{Name: "https", Layers: []v1alpha1.FWLayerStatus{{Layer: "OVN", State: "Enforced"}}}}
	rows := Rows(plan, pols)
	if r := rows[0]; r.Rule != "https" || !reflect.DeepEqual(r.Peers, []string{"any"}) ||
		!reflect.DeepEqual(r.Services, []string{"TCP 443"}) || len(r.Layers) != 1 || r.Direction != "in" || r.Action != "allow" {
		t.Errorf("row 0 = %+v", r)
	}
	if r := rows[1]; !reflect.DeepEqual(r.Peers, []string{"group:db"}) || len(r.Services) != 0 || r.Layers != nil {
		t.Errorf("row 1 = %+v", r)
	}
	if r := rows[2]; !reflect.DeepEqual(r.Peers, []string{"10.0.0.0/8"}) || !reflect.DeepEqual(r.Services, []string{"UDP 5000-5010"}) {
		t.Errorf("row 2 = %+v", r)
	}
}

func TestRows_InvalidPolicyKeepsRowsWithProblem(t *testing.T) {
	pols := []v1alpha1.FirewallPolicy{
		rulePolicy("bad", v1alpha1.FWCategoryApplication, 10, []string{"nope"}, allowRule("r", "in", []v1alpha1.FWPeer{{Any: true}})),
	}
	plan := NewPlan([]v1alpha1.WorkloadGroup{group("web", nil)}, pols, nil)
	rows := Rows(plan, pols)
	if len(rows) != 1 || !strings.Contains(rows[0].Problem, "nope") {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestRows_ConflictMarksBoth(t *testing.T) {
	pols := []v1alpha1.FirewallPolicy{
		rulePolicy("a", v1alpha1.FWCategoryApplication, 10, []string{"web"}, allowRule("r", "in", []v1alpha1.FWPeer{{Any: true}})),
		rulePolicy("b", v1alpha1.FWCategoryApplication, 10, []string{"web"}, allowRule("r", "in", []v1alpha1.FWPeer{{Any: true}})),
	}
	plan := NewPlan([]v1alpha1.WorkloadGroup{group("web", nil)}, pols, nil)
	rows := Rows(plan, pols)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	for _, r := range rows {
		if r.Problem == "" {
			t.Errorf("row %s/%s has no problem", r.Policy, r.Rule)
		}
	}
	if rows[0].Policy != "a" || rows[1].Policy != "b" {
		t.Errorf("order = %s, %s", rows[0].Policy, rows[1].Policy)
	}
}

func TestRows_DefaultPolicyRow(t *testing.T) {
	pol := denyAll("closed", "web")
	plan := NewPlan([]v1alpha1.WorkloadGroup{group("web", nil)}, []v1alpha1.FirewallPolicy{pol}, nil)
	rows := Rows(plan, []v1alpha1.FirewallPolicy{pol})
	if len(rows) != 1 || rows[0].Rule != "" || rows[0].Action != "deny" || rows[0].Category != v1alpha1.FWCategoryDefault {
		t.Fatalf("rows = %+v", rows)
	}
	if rows[0].Services == nil {
		t.Error("default row Services is nil, want an empty slice")
	}
}

func TestRows_NoPoliciesGivesEmptySlice(t *testing.T) {
	if rows := Rows(NewPlan(nil, nil, nil), nil); rows == nil || len(rows) != 0 {
		t.Fatalf("rows = %#v, want an empty non-nil slice", rows)
	}
}

func TestEffectiveFor_OnlyRulesThatHitTheVM(t *testing.T) {
	plan, pols := viewWorld()
	web := EffectiveFor(plan, pols, "a", "web")
	if !reflect.DeepEqual(web.Groups, []string{"web"}) {
		t.Errorf("groups = %v", web.Groups)
	}
	ruleNames := func(rows []RuleRow) []string {
		var out []string
		for _, r := range rows {
			out = append(out, r.Policy+"/"+r.Rule)
		}
		return out
	}
	if got, want := ruleNames(web.In), []string{"to-web/https", "to-web/chat"}; !reflect.DeepEqual(got, want) {
		t.Errorf("web in = %v, want %v", got, want)
	}
	if got, want := ruleNames(web.Out), []string{"to-web/chat"}; !reflect.DeepEqual(got, want) {
		t.Errorf("web out = %v, want %v", got, want)
	}
	if web.In[1].Position != 2 {
		t.Errorf("position not kept: %d", web.In[1].Position)
	}
	db := EffectiveFor(plan, pols, "a", "db")
	if got, want := ruleNames(db.In), []string{"to-db/sql"}; !reflect.DeepEqual(got, want) {
		t.Errorf("db in = %v, want %v", got, want)
	}
}

func TestEffectiveFor_NoGroupNoRules(t *testing.T) {
	plan, pols := viewWorld()
	e := EffectiveFor(plan, pols, "a", "lone")
	if len(e.In) != 0 || len(e.Out) != 0 || len(e.Groups) != 0 {
		t.Fatalf("effective = %+v", e)
	}
}

func TestRows_StaleStatusCarriesNoLayers(t *testing.T) {
	plan, pols := viewWorld()
	pols[0].Generation = 2
	pols[0].Status.ObservedGeneration = 1
	pols[0].Status.Rules = []v1alpha1.FWRuleStatus{{Name: "https", Layers: []v1alpha1.FWLayerStatus{{Layer: "OVN", State: "Enforced"}}}}
	if rows := Rows(plan, pols); rows[0].Layers != nil {
		t.Fatalf("a status older than the spec must not be shown, got layers %+v", rows[0].Layers)
	}
	pols[0].Status.ObservedGeneration = 2
	if rows := Rows(plan, pols); len(rows[0].Layers) != 1 {
		t.Fatalf("a current status is shown, got layers %+v", rows[0].Layers)
	}
}

func TestRows_RunningFlag(t *testing.T) {
	groups := []v1alpha1.WorkloadGroup{group("web", nil)}
	on := rulePolicy("on", v1alpha1.FWCategoryApplication, 10, []string{"web"},
		allowRule("live", "in", []v1alpha1.FWPeer{{Any: true}}), allowRule("off", "in", []v1alpha1.FWPeer{{Any: true}}))
	on.Spec.Rules[1].Disabled = true
	paused := rulePolicy("paused", v1alpha1.FWCategoryApplication, 30, []string{"web"}, allowRule("r", "in", []v1alpha1.FWPeer{{Any: true}}))
	paused.Spec.Suspended = true
	older := rulePolicy("older", v1alpha1.FWCategoryApplication, 20, []string{"web"}, allowRule("r", "in", []v1alpha1.FWPeer{{Any: true}}))
	newer := rulePolicy("newer", v1alpha1.FWCategoryApplication, 20, []string{"web"}, allowRule("r", "in", []v1alpha1.FWPeer{{Any: true}}))
	newer.CreationTimestamp = metav1.NewTime(older.CreationTimestamp.Add(time.Hour))
	pols := []v1alpha1.FirewallPolicy{on, paused, older, newer}
	rows := Rows(NewPlan(groups, pols, nil), pols)
	want := map[string]bool{"on/live": true, "on/off": false, "paused/r": false, "older/r": true, "newer/r": false}
	for _, r := range rows {
		if got := r.Running; got != want[r.Policy+"/"+r.Rule] {
			t.Errorf("%s/%s running = %v, want %v", r.Policy, r.Rule, got, !got)
		}
		if r.Policy == "older" && r.Problem == "" {
			t.Error("the older policy of a tie keeps its contested problem")
		}
	}
}

func TestRows_FaultyDefaultPolicyDenyStillRuns(t *testing.T) {
	vms := []v1alpha1.VPCVirtualMachine{vvm("a", "web", map[string]string{"tier": "web"}, [2]string{"vlan250", "10.0.0.5"})}
	groups := []v1alpha1.WorkloadGroup{group("web", map[string]string{"tier": "web"})}
	pol := denyAll("closed", "web")
	pol.Spec.Rules = []v1alpha1.FWRule{allowRule("typo", "in", []v1alpha1.FWPeer{{Group: "nope"}})}
	plan := NewPlan(groups, []v1alpha1.FirewallPolicy{pol}, WorkloadsFromVPCVMs(vms))
	rows := Rows(plan, []v1alpha1.FirewallPolicy{pol})
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	if rows[0].Rule != "typo" || rows[0].Running || rows[0].Problem == "" {
		t.Errorf("the faulty rule does not run and says why: %+v", rows[0])
	}
	if rows[1].Rule != "" || !rows[1].Running {
		t.Errorf("the default deny of a faulty Default policy still runs: %+v", rows[1])
	}
	e := EffectiveFor(plan, []v1alpha1.FirewallPolicy{pol}, "a", "web")
	if len(e.In) != 1 || e.In[0].Rule != "" || !e.In[0].Running {
		t.Fatalf("effective in = %+v", e.In)
	}
}

func TestAdmits_DefaultDenyBlocksAndAllowAdmits(t *testing.T) {
	vms := []v1alpha1.VPCVirtualMachine{
		vvm("a", "web", map[string]string{"tier": "web"}, [2]string{"vlan250", "10.0.0.5"}),
		vvm("a", "db", map[string]string{"tier": "db"}, [2]string{"vlan250", "10.0.0.9"}),
		vvm("a", "lone", nil, [2]string{"vlan250", "10.0.0.20"}),
	}
	groups := []v1alpha1.WorkloadGroup{
		group("web", map[string]string{"tier": "web"}),
		group("db", map[string]string{"tier": "db"}),
	}
	sql := rulePolicy("to-db", v1alpha1.FWCategoryApplication, 20, []string{"db"},
		allowRule("sql", "in", []v1alpha1.FWPeer{{Group: "web"}}, v1alpha1.FWService{Protocol: "TCP", Port: 5432}))
	policies := []v1alpha1.FirewallPolicy{sql, denyAll("closed", "db")}
	plan := NewPlan(groups, policies, WorkloadsFromVPCVMs(vms))

	if ok, governed := Admits(plan, "a", "db", "vlan250", "10.0.3.70", "TCP", 5432); ok || !governed {
		t.Errorf("default deny: ok %v governed %v; want blocked", ok, governed)
	}
	if ok, _ := Admits(plan, "a", "db", "vlan250", "10.0.0.5", "TCP", 5432); !ok {
		t.Error("web may reach db on 5432")
	}
	if ok, _ := Admits(plan, "a", "db", "vlan250", "10.0.0.5", "TCP", 5433); ok {
		t.Error("another port stays closed")
	}

	sql.Spec.Rules = append(sql.Spec.Rules, allowRule("lb", "in", []v1alpha1.FWPeer{{CIDR: "10.0.3.64/26"}}, v1alpha1.FWService{Protocol: "TCP", Port: 5432}))
	plan = NewPlan(groups, []v1alpha1.FirewallPolicy{sql, denyAll("closed", "db")}, WorkloadsFromVPCVMs(vms))
	if ok, governed := Admits(plan, "a", "db", "vlan250", "10.0.3.70", "TCP", 5432); !ok || !governed {
		t.Errorf("allow for the source: ok %v governed %v", ok, governed)
	}

	if ok, governed := Admits(plan, "a", "lone", "vlan250", "10.0.3.70", "TCP", 80); !ok || governed {
		t.Errorf("ungoverned VM: ok %v governed %v; want ok and not governed", ok, governed)
	}
}
