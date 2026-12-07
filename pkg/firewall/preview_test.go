package firewall

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func previewWorld() ([]v1alpha1.WorkloadGroup, []v1alpha1.VPCVirtualMachine) {
	vms := []v1alpha1.VPCVirtualMachine{
		vvm("a", "web1", map[string]string{"tier": "web"}, [2]string{"vlan250", "10.0.0.5"}),
		vvm("a", "web2", map[string]string{"tier": "web"}, [2]string{"vlan250", "10.0.0.6"}),
		vvm("a", "db1", map[string]string{"tier": "db"}, [2]string{"vlan250", "10.0.0.9"}),
	}
	groups := []v1alpha1.WorkloadGroup{
		group("web", map[string]string{"tier": "web"}),
		group("db", map[string]string{"tier": "db"}),
	}
	return groups, vms
}

func layerOf(r PreviewRule, layer string) (PreviewLayer, bool) {
	for _, l := range r.Layers {
		if l.Layer == layer {
			return l, true
		}
	}
	return PreviewLayer{}, false
}

func TestPreviewPolicy_OVNExpandsGroup(t *testing.T) {
	groups, vms := previewWorld()
	cand := rulePolicy("to-db", v1alpha1.FWCategoryApplication, 10, []string{"db"},
		allowRule("sql", "in", []v1alpha1.FWPeer{{Group: "web"}}, v1alpha1.FWService{Protocol: "TCP", Port: 5432}))
	p := PreviewPolicy("c1", groups, nil, WorkloadsFromVPCVMs(vms), cand, vlan250Kinds)
	if p.Error != "" || len(p.Rules) != 1 {
		t.Fatalf("preview = %+v", p)
	}
	l, ok := layerOf(p.Rules[0], v1alpha1.FWLayerOVN)
	if !ok || l.Network != "vlan250" || l.Why != "Group web is expanded to 2 addresses" {
		t.Fatalf("layers = %+v", p.Rules[0].Layers)
	}
	if _, ok := layerOf(p.Rules[0], v1alpha1.FWLayerVPCSG); ok {
		t.Errorf("an Auto rule must not get a VPC SG layer: %+v", p.Rules[0].Layers)
	}
}

func TestPreviewPolicy_PerimeterAddsSG(t *testing.T) {
	groups, vms := previewWorld()
	rule := allowRule("sql", "in", []v1alpha1.FWPeer{{Group: "web"}}, v1alpha1.FWService{Protocol: "TCP", Port: 5432})
	rule.Enforce = v1alpha1.FWEnforcePerimeter
	cand := rulePolicy("to-db", v1alpha1.FWCategoryApplication, 10, []string{"db"}, rule)
	p := PreviewPolicy("c1", groups, nil, WorkloadsFromVPCVMs(vms), cand, vlan250Kinds)
	l, ok := layerOf(p.Rules[0], v1alpha1.FWLayerVPCSG)
	if !ok || l.Network != "vlan250" || l.Why == "" {
		t.Fatalf("layers = %+v", p.Rules[0].Layers)
	}
	if _, ok := layerOf(p.Rules[0], v1alpha1.FWLayerOVN); !ok {
		t.Errorf("PerimeterToo keeps the OVN layer: %+v", p.Rules[0].Layers)
	}
}

func TestPreviewPolicy_NonLocalNetSaysOVNAloneEnforces(t *testing.T) {
	groups, vms := previewWorld()
	rule := allowRule("sql", "in", []v1alpha1.FWPeer{{Group: "web"}}, v1alpha1.FWService{Protocol: "TCP", Port: 5432})
	rule.Enforce = v1alpha1.FWEnforcePerimeter
	cand := rulePolicy("to-db", v1alpha1.FWCategoryApplication, 10, []string{"db"}, rule)
	p := PreviewPolicy("c1", groups, nil, WorkloadsFromVPCVMs(vms), cand, NetworkKinds{"vlan250": "Layer2"})
	l, ok := layerOf(p.Rules[0], v1alpha1.FWLayerVPCSG)
	if !ok || !strings.Contains(l.Why, "vlan250 is Layer2") || strings.Contains(l.Why, "Security group") {
		t.Fatalf("layers = %+v", p.Rules[0].Layers)
	}
}

func TestPreviewPolicy_UnknownGroupGivesOperatorError(t *testing.T) {
	groups, vms := previewWorld()
	cand := rulePolicy("bad", v1alpha1.FWCategoryApplication, 10, []string{"nope"},
		allowRule("r", "in", []v1alpha1.FWPeer{{Any: true}}))
	want := ValidatePolicy(cand, ResolveGroups(groups, WorkloadsFromVPCVMs(vms))).Error()
	p := PreviewPolicy("c1", groups, nil, WorkloadsFromVPCVMs(vms), cand, vlan250Kinds)
	if p.Error != want || want == "" {
		t.Fatalf("Error = %q, want %q", p.Error, want)
	}
	if p.Rules == nil || len(p.Rules) != 0 {
		t.Errorf("an invalid policy previews no rules, got %#v", p.Rules)
	}
}

func TestPreviewPolicy_DuplicateSequence(t *testing.T) {
	groups, vms := previewWorld()
	existing := rulePolicy("a-old", v1alpha1.FWCategoryApplication, 10, []string{"web"}, allowRule("r", "in", []v1alpha1.FWPeer{{Any: true}}))
	cand := rulePolicy("b-new", v1alpha1.FWCategoryApplication, 10, []string{"db"}, allowRule("r", "in", []v1alpha1.FWPeer{{Any: true}}))
	p := PreviewPolicy("c1", groups, []v1alpha1.FirewallPolicy{existing}, WorkloadsFromVPCVMs(vms), cand, vlan250Kinds)
	if !strings.Contains(p.Error, `"a-old"`) {
		t.Fatalf("Error = %q, want it to name the other policy", p.Error)
	}
}

func TestPreviewPolicy_NewCandidateIsYoungerInATie(t *testing.T) {
	groups, vms := previewWorld()
	// The candidate sorts first by name, so only its age can put it second.
	existing := rulePolicy("z-existing", v1alpha1.FWCategoryApplication, 10, []string{"web"}, allowRule("r", "in", []v1alpha1.FWPeer{{Any: true}}))
	cand := rulePolicy("a-new", v1alpha1.FWCategoryApplication, 10, []string{"db"}, allowRule("r", "in", []v1alpha1.FWPeer{{Any: true}}))
	cand.CreationTimestamp = metav1.Time{}
	p := PreviewPolicy("c1", groups, []v1alpha1.FirewallPolicy{existing}, WorkloadsFromVPCVMs(vms), cand, vlan250Kinds)
	if !strings.Contains(p.Error, `"z-existing"`) {
		t.Fatalf("Error = %q, want it to name the existing policy", p.Error)
	}
}

func TestPreviewPolicy_WaitingMember(t *testing.T) {
	groups, vms := previewWorld()
	vms = append(vms, vvm("a", "web3", map[string]string{"tier": "web"}, [2]string{"vlan250", ""}))
	cand := rulePolicy("to-db", v1alpha1.FWCategoryApplication, 10, []string{"db"},
		allowRule("sql", "in", []v1alpha1.FWPeer{{Group: "web"}}))
	p := PreviewPolicy("c1", groups, nil, WorkloadsFromVPCVMs(vms), cand, vlan250Kinds)
	if len(p.Rules[0].Waiting) != 1 || p.Rules[0].Waiting[0] != "a/web3" {
		t.Fatalf("waiting = %v", p.Rules[0].Waiting)
	}
}

func TestPreviewPolicy_ObjectCounts(t *testing.T) {
	groups, vms := previewWorld()
	existing := rulePolicy("to-db", v1alpha1.FWCategoryApplication, 10, []string{"db"},
		allowRule("sql", "in", []v1alpha1.FWPeer{{Group: "web"}}, v1alpha1.FWService{Protocol: "TCP", Port: 5432}))
	deny := rulePolicy("block", v1alpha1.FWCategoryEmergency, 1, []string{"db"},
		v1alpha1.FWRule{Name: "no-sql", Action: "deny", Direction: "in", Peers: []v1alpha1.FWPeer{{Any: true}},
			Services: []v1alpha1.FWService{{Protocol: "TCP", Port: 5432}}})
	p := PreviewPolicy("c1", groups, []v1alpha1.FirewallPolicy{existing, denyAll("closed", "db")}, WorkloadsFromVPCVMs(vms), deny, vlan250Kinds)
	if p.Error != "" || p.Objects.Changed == 0 || p.Objects.Added != 0 || p.Objects.Removed != 0 {
		t.Fatalf("preview = %+v", p)
	}
	// The same policy again changes nothing.
	same := PreviewPolicy("c1", groups, []v1alpha1.FirewallPolicy{existing, denyAll("closed", "db")}, WorkloadsFromVPCVMs(vms), existing, vlan250Kinds)
	if same.Objects.Added+same.Objects.Changed+same.Objects.Removed != 0 {
		t.Errorf("unchanged policy gave %+v", same.Objects)
	}
}

func TestPreviewPolicy_JSONHasNoNulls(t *testing.T) {
	groups, vms := previewWorld()
	cand := rulePolicy("to-db", v1alpha1.FWCategoryApplication, 10, []string{"db"},
		allowRule("sql", "in", []v1alpha1.FWPeer{{Group: "web"}}))
	raw, err := json.Marshal(PreviewPolicy("c1", groups, nil, WorkloadsFromVPCVMs(vms), cand, vlan250Kinds))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if strings.Contains(s, "null") || !strings.Contains(s, `"waiting":[]`) || !strings.Contains(s, `"objects":{"added":`) {
		t.Fatalf("json = %s", s)
	}
}

func TestPreviewGroup_SelectorAndLimits(t *testing.T) {
	vms := []v1alpha1.VPCVirtualMachine{
		vvm("a", "web1", map[string]string{"tier": "web"}, [2]string{"vlan250", "10.0.0.5"}),
		vvm("a", "web2", map[string]string{"tier": "web"}, [2]string{"vlan251", "10.0.1.5"}),
		vvm("b", "web3", map[string]string{"tier": "web"}, [2]string{"vlan250", "10.0.0.6"}),
		vvm("a", "web4", map[string]string{"tier": "web"}, [2]string{"vlan250", ""}),
		vvm("a", "db1", map[string]string{"tier": "db"}, [2]string{"vlan250", "10.0.0.9"}),
	}
	g := group("web-a-250", map[string]string{"tier": "web"}, func(g *v1alpha1.WorkloadGroup) {
		g.Spec.Namespaces = []string{"a"}
		g.Spec.Networks = []string{"vlan250"}
	})
	got := PreviewGroup(g, WorkloadsFromVPCVMs(vms))
	if len(got) != 2 || got[0].VM != "web1" || got[0].Pending || got[1].VM != "web4" || !got[1].Pending {
		t.Fatalf("members = %+v", got)
	}
	if none := PreviewGroup(group("empty", nil), WorkloadsFromVPCVMs(vms)); none == nil || len(none) != 0 {
		t.Errorf("a group with no members gives an empty slice, got %#v", none)
	}
}

func TestPreviewPolicy_ReportsDisplacedPolicy(t *testing.T) {
	groups, vms := previewWorld()
	// The edited policy is older than the one already at Application 20, so
	// moving it there takes the newer one out of enforcement.
	old := rulePolicy("old", v1alpha1.FWCategoryApplication, 10, []string{"web"}, allowRule("r", "in", []v1alpha1.FWPeer{{Any: true}}))
	old.CreationTimestamp = metav1.NewTime(old.CreationTimestamp.Add(-time.Hour))
	holder := rulePolicy("holder", v1alpha1.FWCategoryApplication, 20, []string{"db"}, allowRule("r", "in", []v1alpha1.FWPeer{{Any: true}}))
	moved := *old.DeepCopy()
	moved.Spec.Sequence = 20
	p := PreviewPolicy("c1", groups, []v1alpha1.FirewallPolicy{old, holder}, WorkloadsFromVPCVMs(vms), moved, vlan250Kinds)
	if p.Error != "" {
		t.Fatalf("the candidate wins the tie, got Error %q", p.Error)
	}
	if len(p.Displaced) != 1 || p.Displaced[0] != "holder" {
		t.Fatalf("Displaced = %v, want [holder]", p.Displaced)
	}
}

func TestPreviewPolicy_DisplacedIgnoresConflictsThatAlreadyExist(t *testing.T) {
	groups, vms := previewWorld()
	a := rulePolicy("a", v1alpha1.FWCategoryApplication, 20, []string{"web"}, allowRule("r", "in", []v1alpha1.FWPeer{{Any: true}}))
	b := rulePolicy("b", v1alpha1.FWCategoryApplication, 20, []string{"db"}, allowRule("r", "in", []v1alpha1.FWPeer{{Any: true}}))
	cand := rulePolicy("c", v1alpha1.FWCategoryApplication, 30, []string{"db"}, allowRule("r", "in", []v1alpha1.FWPeer{{Any: true}}))
	p := PreviewPolicy("c1", groups, []v1alpha1.FirewallPolicy{a, b}, WorkloadsFromVPCVMs(vms), cand, vlan250Kinds)
	if p.Displaced == nil || len(p.Displaced) != 0 {
		t.Fatalf("Displaced = %#v, want an empty slice", p.Displaced)
	}
	raw, _ := json.Marshal(p)
	if !strings.Contains(string(raw), `"displaced":[]`) {
		t.Errorf("json = %s", raw)
	}
}

func TestPreviewPolicy_OVNWhyMakesNoClaimAboutTheNetworkType(t *testing.T) {
	groups, vms := previewWorld()
	cand := rulePolicy("open-db", v1alpha1.FWCategoryApplication, 10, []string{"db"},
		allowRule("any-in", "in", []v1alpha1.FWPeer{{Any: true}}))
	p := PreviewPolicy("c1", groups, nil, WorkloadsFromVPCVMs(vms), cand, vlan250Kinds)
	l, ok := layerOf(p.Rules[0], v1alpha1.FWLayerOVN)
	if !ok || l.Why != "The rule is enforced on the port of each VM it applies to" {
		t.Fatalf("layers = %+v", p.Rules[0].Layers)
	}
}
