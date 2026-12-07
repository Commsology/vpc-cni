package loadbalancer

import (
	"regexp"
	"strings"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func TestGeneratedName_DiffersByNamespaceAndFits(t *testing.T) {
	if GeneratedName("c1", "a", "web") == GeneratedName("c1", "b", "web") {
		t.Error("a/web and b/web must differ")
	}
	if GeneratedName("c1", "a", "web-x") == GeneratedName("c1", "a-web", "x") {
		t.Error("a/web-x and a-web/x must differ")
	}
	long := GeneratedName("c1", "ns", strings.Repeat("n", 100))
	if len(long) > 63 || !strings.HasPrefix(long, "rovs-c1-lb-") {
		t.Errorf("long name %q (%d chars)", long, len(long))
	}
	if !vpc.HasGeneratedName(long, "c1") {
		t.Error("the name must count as generated")
	}
	if GeneratedName("c1", "ns", strings.Repeat("n", 100)) == GeneratedName("c1", "ns", strings.Repeat("n", 99)) {
		t.Error("two cut names must still differ by their hash")
	}
}

func TestGeneratedName_EndsWithA64BitHash(t *testing.T) {
	// Names whose segments collapse to the same text are kept apart only by
	// the hash, so it must be too long to find a collision by trying names.
	for _, n := range []string{GeneratedName("c1", "a", "web"), GeneratedName("c1", "ns", strings.Repeat("n", 100))} {
		if !regexp.MustCompile(`-[0-9a-f]{16}$`).MatchString(n) {
			t.Errorf("%q does not end in a 16-character hash", n)
		}
	}
}
