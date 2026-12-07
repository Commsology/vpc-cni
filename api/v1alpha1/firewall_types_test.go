package v1alpha1

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

const crdDir = "../../deploy/helm/rovs-vpc-cni-lite/crds/"

func loadCRD(t *testing.T, file string) map[string]interface{} {
	t.Helper()
	raw, err := os.ReadFile(crdDir + file)
	if err != nil {
		t.Fatalf("the generated CRD is missing: %v", err)
	}
	var crd map[string]interface{}
	if err := yaml.Unmarshal(raw, &crd); err != nil {
		t.Fatal(err)
	}
	return crd
}

// dig walks a decoded CRD by map keys.
func dig(t *testing.T, v interface{}, path ...string) interface{} {
	t.Helper()
	for _, k := range path {
		m, ok := v.(map[string]interface{})
		if !ok {
			t.Fatalf("no map at %q (path %v)", k, path)
		}
		v = m[k]
	}
	return v
}

func schemaRoot(t *testing.T, crd map[string]interface{}) map[string]interface{} {
	t.Helper()
	versions := dig(t, crd, "spec", "versions").([]interface{})
	return dig(t, versions[0], "schema", "openAPIV3Schema").(map[string]interface{})
}

func enumOf(t *testing.T, schema interface{}, path ...string) []string {
	t.Helper()
	var out []string
	for _, e := range dig(t, schema, append(path, "enum")...).([]interface{}) {
		out = append(out, e.(string))
	}
	return out
}

func sameSet(a, b []string) bool {
	return strings.Join(a, ",") == strings.Join(b, ",")
}

func TestFirewallPolicyCRD_RejectsBadSpecs(t *testing.T) {
	crd := loadCRD(t, "vpc.rovs.ibm.com_firewallpolicies.yaml")
	root := schemaRoot(t, crd)
	spec := dig(t, root, "properties", "spec")

	if got := enumOf(t, spec, "properties", "category"); !sameSet(got, []string{"Emergency", "Infrastructure", "Environment", "Application", "Default"}) {
		t.Errorf("category enum = %v", got)
	}
	rule := dig(t, spec, "properties", "rules", "items")
	if got := enumOf(t, rule, "properties", "action"); !sameSet(got, []string{"allow", "deny"}) {
		t.Errorf("action enum = %v", got)
	}
	if got := enumOf(t, rule, "properties", "direction"); !sameSet(got, []string{"in", "out", "both"}) {
		t.Errorf("direction enum = %v", got)
	}
	if got := enumOf(t, rule, "properties", "services", "items", "properties", "protocol"); !sameSet(got, []string{"TCP", "UDP", "SCTP"}) {
		t.Errorf("protocol enum = %v", got)
	}

	var messages []string
	for _, r := range dig(t, spec, "x-kubernetes-validations").([]interface{}) {
		messages = append(messages, dig(t, r, "message").(string))
	}
	joined := strings.Join(messages, "\n")
	for _, want := range []string{"defaultAction", "acknowledge"} {
		if !strings.Contains(joined, want) {
			t.Errorf("no validation rule mentions %q; have %q", want, joined)
		}
	}
}

func TestFirewallCRDs_AreClusterScopedWithShortNames(t *testing.T) {
	for file, short := range map[string]string{
		"vpc.rovs.ibm.com_workloadgroups.yaml":   "wlg",
		"vpc.rovs.ibm.com_firewallpolicies.yaml": "fwp",
	} {
		crd := loadCRD(t, file)
		if got := dig(t, crd, "spec", "scope"); got != "Cluster" {
			t.Errorf("%s scope = %v, want Cluster", file, got)
		}
		names := dig(t, crd, "spec", "names", "shortNames").([]interface{})
		if len(names) != 1 || names[0] != short {
			t.Errorf("%s shortNames = %v, want [%s]", file, names, short)
		}
	}
}

func TestFirewallCRDs_CIDRsMustBeIPv4(t *testing.T) {
	group := schemaRoot(t, loadCRD(t, "vpc.rovs.ibm.com_workloadgroups.yaml"))
	policy := schemaRoot(t, loadCRD(t, "vpc.rovs.ibm.com_firewallpolicies.yaml"))
	for what, node := range map[string]interface{}{
		"group cidrs item": dig(t, group, "properties", "spec", "properties", "cidrs", "items"),
		"peer cidr":        dig(t, policy, "properties", "spec", "properties", "rules", "items", "properties", "peers", "items", "properties", "cidr"),
	} {
		pattern, _ := dig(t, node, "pattern").(string)
		re := regexp.MustCompile(pattern)
		if pattern == "" {
			t.Errorf("%s has no pattern", what)
			continue
		}
		for _, ok := range []string{"10.0.0.0/24", "0.0.0.0/0", "192.168.1.5/32"} {
			if !re.MatchString(ok) {
				t.Errorf("%s pattern rejects the valid %q", what, ok)
			}
		}
		for _, bad := range []string{"10.0.0.0", "10.0.0.0/33", "256.0.0.0/8", "fd00::/8", "banana"} {
			if re.MatchString(bad) {
				t.Errorf("%s pattern accepts the invalid %q", what, bad)
			}
		}
	}
}

func TestFirewallPolicyCRD_RefusesAReversedPortRange(t *testing.T) {
	root := schemaRoot(t, loadCRD(t, "vpc.rovs.ibm.com_firewallpolicies.yaml"))
	svc := dig(t, root, "properties", "spec", "properties", "rules", "items", "properties", "services", "items")
	var messages []string
	for _, r := range dig(t, svc, "x-kubernetes-validations").([]interface{}) {
		messages = append(messages, dig(t, r, "message").(string))
	}
	if !strings.Contains(strings.Join(messages, "\n"), "endPort") {
		t.Errorf("no validation rule on a service mentions endPort: %v", messages)
	}
}

func TestFirewallPolicyCRD_DefaultActionIsOnlyForTheDefaultCategory(t *testing.T) {
	root := schemaRoot(t, loadCRD(t, "vpc.rovs.ibm.com_firewallpolicies.yaml"))
	var messages []string
	for _, r := range dig(t, root, "properties", "spec", "x-kubernetes-validations").([]interface{}) {
		messages = append(messages, dig(t, r, "message").(string))
	}
	if !strings.Contains(strings.Join(messages, "\n"), "only for the Default category") {
		t.Errorf("a defaultAction on another category is silently ignored; no rule refuses it: %v", messages)
	}
}
