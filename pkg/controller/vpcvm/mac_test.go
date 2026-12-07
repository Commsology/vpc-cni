package vpcvm

import (
	"regexp"
	"testing"
)

func TestGenerateMAC_LocallyAdministeredUnicast(t *testing.T) {
	re := regexp.MustCompile(`^02:[0-9a-f]{2}:[0-9a-f]{2}:[0-9a-f]{2}:[0-9a-f]{2}:[0-9a-f]{2}$`)
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		m := generateMAC()
		if !re.MatchString(m) {
			t.Fatalf("bad MAC %q", m)
		}
		seen[m] = true
	}
	if len(seen) < 40 {
		t.Fatalf("expected mostly-unique MACs, got %d/50", len(seen))
	}
}
