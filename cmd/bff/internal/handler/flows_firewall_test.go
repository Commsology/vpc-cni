package handler

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
)

// fwFlowPlan: db1 on vlan250 accepts TCP 5432 from the web group and denies the rest.
func fwFlowPlan() firewall.Plan {
	vm := func(name, tier, ip string) v1alpha1.VPCVirtualMachine {
		v := v1alpha1.VPCVirtualMachine{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: name, Labels: map[string]string{"tier": tier}}}
		v.Status.VirtualMachineName = name
		v.Spec.Networks = []v1alpha1.VPCVMNetwork{{Name: "n0", CUDNRef: "vlan250"}}
		v.Status.Networks = []v1alpha1.VPCVMNetworkStatus{{Name: "n0", IP: ip}}
		return v
	}
	vms := []v1alpha1.VPCVirtualMachine{vm("web1", "web", "10.0.0.5"), vm("db1", "db", "10.0.0.9")}
	grp := func(name, tier string) v1alpha1.WorkloadGroup {
		g := v1alpha1.WorkloadGroup{ObjectMeta: metav1.ObjectMeta{Name: name}}
		g.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"tier": tier}}
		return g
	}
	pol := func(name, category string, seq int32) v1alpha1.FirewallPolicy {
		return v1alpha1.FirewallPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(time.Unix(1700000000, 0))},
			Spec:       v1alpha1.FirewallPolicySpec{Category: category, Sequence: seq, AppliedTo: []string{"db"}},
		}
	}
	app := pol("app", v1alpha1.FWCategoryApplication, 1)
	app.Spec.Rules = []v1alpha1.FWRule{{Name: "web-to-db", Action: "allow", Direction: "in",
		Peers: []v1alpha1.FWPeer{{Group: "web"}}, Services: []v1alpha1.FWService{{Protocol: "TCP", Port: 5432}}}}
	def := pol("default-deny", v1alpha1.FWCategoryDefault, 0)
	def.Spec.DefaultAction, def.Spec.Acknowledge = "deny", true
	return firewall.NewPlan([]v1alpha1.WorkloadGroup{grp("web", "web"), grp("db", "db")},
		[]v1alpha1.FirewallPolicy{app, def}, firewall.WorkloadsFromVPCVMs(vms))
}

func rowsOf(t *testing.T, body []byte) []map[string]json.RawMessage {
	t.Helper()
	var out struct {
		Rows []map[string]json.RawMessage `json:"rows"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	return out.Rows
}

const fwFlowRows = `{"gaps":[],"rows":[
 {"vm":{"namespace":"a","name":"db1","network":"a/vlan250"},"peer":"10.0.0.5","servicePort":5432,"proto":6,"initiator":"peer"},
 {"vm":{"namespace":"a","name":"db1","network":"a/vlan250"},"peer":"10.0.0.5","servicePort":22,"proto":6,"initiator":"peer"},
 {"vm":{"namespace":"a","name":"nope","network":"a/vlan250"},"peer":"10.0.0.5","servicePort":22,"proto":6,"initiator":"peer"}
]}`

func TestAnnotateFirewall_NamesTheRuleThatDecidesEachRow(t *testing.T) {
	rows := rowsOf(t, annotateFirewall([]byte(fwFlowRows), fwFlowPlan()))
	if len(rows) != 3 {
		t.Fatalf("rows = %d", len(rows))
	}
	var v struct {
		Rule    string `json:"rule"`
		Allowed bool   `json:"allowed"`
	}
	if err := json.Unmarshal(rows[0]["firewall"], &v); err != nil || v.Rule != "app/web-to-db" || !v.Allowed {
		t.Fatalf("allowed row = %s (%v)", rows[0]["firewall"], err)
	}
	if err := json.Unmarshal(rows[1]["firewall"], &v); err != nil || v.Rule != "default deny" || v.Allowed {
		t.Fatalf("denied row = %s (%v)", rows[1]["firewall"], err)
	}
	if _, ok := rows[2]["firewall"]; ok {
		t.Fatal("a VM no policy governs must get no firewall field")
	}
}

func TestAnnotateFirewall_KeepsEveryOtherFieldAndLeavesUnknownBodiesAlone(t *testing.T) {
	rows := rowsOf(t, annotateFirewall([]byte(fwFlowRows), fwFlowPlan()))
	if string(rows[0]["peer"]) != `"10.0.0.5"` || string(rows[0]["servicePort"]) != "5432" {
		t.Fatalf("fields changed: %v", rows[0])
	}
	for _, in := range []string{`not json`, `{"talkers":[]}`, `{"rows":"x"}`} {
		if got := string(annotateFirewall([]byte(in), fwFlowPlan())); got != in {
			t.Fatalf("body %q changed to %q", in, got)
		}
	}
}

func TestFlowsHandler_VMRowsCarryTheRuleWhenPoliciesAreReadable(t *testing.T) {
	stub := newFlowsStub(t, fwFlowRows)
	h := newTestFlows(stub.srv.URL)
	h.plan = func(context.Context) (firewall.Plan, error) { return fwFlowPlan(), nil }
	rec := flowsGet(h, "/api/v1/flows/vm?namespace=a&name=db1&window=live")
	if rec.Code != 200 {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if _, ok := rowsOf(t, rec.Body.Bytes())[0]["firewall"]; !ok {
		t.Fatalf("no firewall field: %s", rec.Body)
	}
}

func TestFlowsHandler_ACallerWhoCannotReadPoliciesStillGetsTheFlows(t *testing.T) {
	stub := newFlowsStub(t, fwFlowRows)
	h := newTestFlows(stub.srv.URL)
	h.plan = func(context.Context) (firewall.Plan, error) { return firewall.Plan{}, errors.New("forbidden") }
	rec := flowsGet(h, "/api/v1/flows/vm?namespace=a&name=db1&window=live")
	if rec.Code != 200 {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	for _, r := range rowsOf(t, rec.Body.Bytes()) {
		if _, ok := r["firewall"]; ok {
			t.Fatal("rule shown to a caller who cannot read the policies")
		}
	}
}

func TestFlowsHandler_TopTalkersAreNotAnnotated(t *testing.T) {
	stub := newFlowsStub(t, `{"talkers":[{"x":1}]}`)
	h := newTestFlows(stub.srv.URL)
	called := false
	h.plan = func(context.Context) (firewall.Plan, error) { called = true; return fwFlowPlan(), nil }
	_ = flowsGet(h, "/api/v1/flows/top?window=live")
	if called {
		t.Fatal("policies were read for a call that has no rows")
	}
}

func TestAnnotateFirewall_ARuleThatIsNotEnforcedIsNotShownAsDenying(t *testing.T) {
	plan := fwFlowPlan()
	for i := range plan.Valid {
		if plan.Valid[i].Name == "app" {
			plan.Valid[i].Status.Rules = []v1alpha1.FWRuleStatus{{Name: "web-to-db", Layers: []v1alpha1.FWLayerStatus{
				{Layer: v1alpha1.FWLayerOVN, State: v1alpha1.FWStateNotEnforceable, Reason: "multi-network policy is off"}}}}
		}
	}
	// A deny rule that is not enforced must not read as a denial.
	for i := range plan.Valid {
		if plan.Valid[i].Name == "app" {
			plan.Valid[i].Spec.Rules[0].Action = "deny"
		}
	}
	rows := rowsOf(t, annotateFirewall([]byte(fwFlowRows), plan))
	var v struct {
		Rule        string `json:"rule"`
		Allowed     bool   `json:"allowed"`
		NotEnforced bool   `json:"notEnforced"`
		Reason      string `json:"reason"`
	}
	if err := json.Unmarshal(rows[0]["firewall"], &v); err != nil {
		t.Fatal(err)
	}
	if v.Rule != "app/web-to-db" || !v.Allowed || !v.NotEnforced || v.Reason != "multi-network policy is off" {
		t.Fatalf("unenforced deny row = %s", rows[0]["firewall"])
	}
}

func TestAnnotateFirewall_ADefaultDenyThatIsNotEnforcedIsNotShownAsDenying(t *testing.T) {
	plan := fwFlowPlan()
	for i := range plan.Valid {
		if plan.Valid[i].Name == "default-deny" {
			plan.Valid[i].Status.DefaultAction = &v1alpha1.FWLayerStatus{Layer: v1alpha1.FWLayerOVN,
				State: v1alpha1.FWStateNotEnforceable, Reason: "multi-network policy is off"}
		}
	}
	rows := rowsOf(t, annotateFirewall([]byte(fwFlowRows), plan))
	var v struct {
		Rule        string `json:"rule"`
		Allowed     bool   `json:"allowed"`
		NotEnforced bool   `json:"notEnforced"`
		Reason      string `json:"reason"`
	}
	if err := json.Unmarshal(rows[1]["firewall"], &v); err != nil {
		t.Fatal(err)
	}
	if v.Rule != "default deny" || !v.Allowed || !v.NotEnforced || v.Reason != "multi-network policy is off" {
		t.Fatalf("unenforced default deny row = %s", rows[1]["firewall"])
	}
}
