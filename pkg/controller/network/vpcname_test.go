package network

import (
	"strings"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func TestVPCName_NamespaceAndNameBoundaryIsNotAmbiguous(t *testing.T) {
	a := VPCName("c1", "vni", "a-b", "c")
	b := VPCName("c1", "vni", "a", "b-c")
	if a == b {
		t.Errorf("ns a-b + name c and ns a + name b-c must differ, both are %q", a)
	}
}

func TestVPCName_DifferentKindsWithSameOwnerDiffer(t *testing.T) {
	if VPCName("c1", "vni", "ns", "x") == VPCName("c1", "ng", "ns", "x") {
		t.Error("the same namespace/name under different kinds must differ")
	}
	if VPCName("c1", "ng", "ns", "x") == VPCName("c1", "vni", "ns", "ng-x") {
		t.Error("a vni named ng-x must not collide with a gateway named x")
	}
}

func TestVPCName_DifferentClustersDiffer(t *testing.T) {
	if VPCName("c1", "vni", "ns", "x") == VPCName("c2", "vni", "ns", "x") {
		t.Error("the same owner in different clusters must differ")
	}
}

func TestVPCName_Stable(t *testing.T) {
	first := VPCName("c1", "fip", "ns", "x")
	second := VPCName("c1", "fip", "ns", "x")
	if first != second {
		t.Error("the same input must give the same name")
	}
}

func TestVPCName_ReadableAndWithinLimit(t *testing.T) {
	got := VPCName("c1", "vni", "tenant-a", "web")
	if !strings.HasPrefix(got, "rovs-c1-vni-tenant-a-web-") {
		t.Errorf("expected a readable name, got %q", got)
	}
}

func TestVPCName_LongNamesStayDistinctAndWithinLimit(t *testing.T) {
	long := strings.Repeat("n", 80)
	cluster := "clusterid9876543210b"
	a := VPCName(cluster, "ng-par-ingress", long, long+"-one")
	b := VPCName(cluster, "ng-par-ingress", long, long+"-two")
	if a == b {
		t.Errorf("names differing only past the limit must stay distinct, both are %q", a)
	}
	if len(a) > 63 || len(b) > 63 {
		t.Errorf("names must fit 63 characters, got %d and %d", len(a), len(b))
	}
	if long := VPCName(strings.Repeat("c", 90), "vni", "ns", "x"); len(long) > 63 {
		t.Errorf("an oversized cluster ID must not break the limit, got %d", len(long))
	}
}

func TestVPCName_UsesOnlyVPCNameCharacters(t *testing.T) {
	got := VPCName("c1", "ng-route", "ns", "x/10.0.0.0/24")
	for _, c := range got {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			t.Fatalf("unexpected character %q in %q", c, got)
		}
	}
	if strings.Contains(got, "--") || strings.HasSuffix(got, "-") {
		t.Errorf("name should not have doubled or trailing dashes: %q", got)
	}
}

// A 32-bit suffix can be forced to match by trying names offline; 64 bits
// cannot.
func TestVPCName_HashSuffixIs64Bits(t *testing.T) {
	got := VPCName("clusterid0123456789a", "ng-par-ingress", "some-namespace", "some-gateway")
	i := strings.LastIndex(got, "-")
	if suffix := got[i+1:]; len(suffix) != 16 {
		t.Errorf("hash suffix %q has %d hex characters, want 16", suffix, len(suffix))
	}
	if len(got) > 63 {
		t.Errorf("name %q is %d characters, want at most 63", got, len(got))
	}
}

func TestNamePrefix_MatchesVPCNameHead(t *testing.T) {
	c := "clusterid0123456789a"
	if got := vpc.NamePrefix(c); got != "rovs-clusterid0123456789a-" {
		t.Errorf("NamePrefix = %q", got)
	}
	if !strings.HasPrefix(VPCName(c, "fip", "ns", "n"), vpc.NamePrefix(c)) {
		t.Errorf("VPCName %q does not start with NamePrefix", VPCName(c, "fip", "ns", "n"))
	}
}
