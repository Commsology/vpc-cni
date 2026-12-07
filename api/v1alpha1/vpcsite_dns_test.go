package v1alpha1

import (
	"os"
	"strings"
	"testing"
)

// The DNS rules live in the generated CRD; this checks they were generated.
func TestVPCSiteCRD_DNSRules(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/helm/rovs-vpc-cni-lite/crds/vpc.rovs.ibm.com_vpcsites.yaml")
	if err != nil {
		t.Fatal(err)
	}
	crd := string(raw)
	for _, want := range []string{
		"set exactly one of address and gateway",
		"a gateway target needs type A",
		"cisInstanceCRN:",
		"publicAddresses:",
		"- A\n",
		"- CNAME\n",
		"maximum: 86400",
		"minimum: 60",
		"default: 60",
	} {
		if !strings.Contains(crd, want) {
			t.Errorf("the vpcsites CRD lacks %q", want)
		}
	}
}
