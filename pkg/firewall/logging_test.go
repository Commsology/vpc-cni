package firewall

import (
	"reflect"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func logged(p v1alpha1.FirewallPolicy, allow, deny string) v1alpha1.FirewallPolicy {
	p.Spec.Logging = &v1alpha1.FWLogging{Allow: allow, Deny: deny}
	return p
}

func TestNamespaceLogging_OneEntryPerNamespaceOfAppliedVMs(t *testing.T) {
	_, groups := world()
	got := NamespaceLogging([]v1alpha1.FirewallPolicy{
		logged(rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"db"}), "notice", "alert"),
	}, groups)
	want := map[string]string{"a": `{"allow":"notice","deny":"alert"}`}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestNamespaceLogging_OneLevelOnlyLeavesTheOtherOut(t *testing.T) {
	_, groups := world()
	got := NamespaceLogging([]v1alpha1.FirewallPolicy{
		logged(rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"db"}), "", "warning"),
	}, groups)
	if got["a"] != `{"deny":"warning"}` {
		t.Fatalf("got %q", got["a"])
	}
}

func TestNamespaceLogging_IgnoresSuspendedAndUnsetAndEmptyPolicies(t *testing.T) {
	_, groups := world()
	suspended := logged(rulePolicy("s", v1alpha1.FWCategoryApplication, 1, []string{"db"}), "notice", "alert")
	suspended.Spec.Suspended = true
	got := NamespaceLogging([]v1alpha1.FirewallPolicy{
		suspended,
		rulePolicy("plain", v1alpha1.FWCategoryApplication, 2, []string{"db"}),
		logged(rulePolicy("empty", v1alpha1.FWCategoryApplication, 3, []string{"db"}), "", ""),
	}, groups)
	if len(got) != 0 {
		t.Fatalf("want nothing, got %v", got)
	}
}

func TestNamespaceLogging_PoliciesAddUpAndTheMoreVerboseLevelWins(t *testing.T) {
	_, groups := world()
	got := NamespaceLogging([]v1alpha1.FirewallPolicy{
		logged(rulePolicy("p1", v1alpha1.FWCategoryApplication, 1, []string{"db"}), "alert", ""),
		logged(rulePolicy("p2", v1alpha1.FWCategoryApplication, 2, []string{"web"}), "debug", "notice"),
	}, groups)
	if got["a"] != `{"allow":"debug","deny":"notice"}` {
		t.Fatalf("got %q", got["a"])
	}
}

func TestCompile_NeverPutsALoggingAnnotationOnAnObject(t *testing.T) {
	vms, groups := world()
	web := []v1alpha1.FWPeer{{Group: "web"}}
	p := logged(rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"db"}, allowRule("r", "in", web)), "notice", "alert")
	got := Compile([]v1alpha1.FirewallPolicy{p, denyAll("default-deny", "db")}, groups, WorkloadsFromVPCVMs(vms))
	if len(got) != 1 {
		t.Fatalf("want one object, got %d", len(got))
	}
	if _, ok := got[0].Object.GetAnnotations()["k8s.ovn.org/acl-logging"]; ok {
		t.Fatal("OVN ignores the annotation on policy objects; it belongs on the Namespace")
	}
}
