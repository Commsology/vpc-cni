package firewall

import (
	"reflect"
	"strings"
	"testing"
)

func mustSet(t *testing.T, cidrs ...string) IPSet {
	t.Helper()
	s := IPSet{}
	for _, c := range cidrs {
		p, err := ParseCIDR(c)
		if err != nil {
			t.Fatal(err)
		}
		s = s.Union(p)
	}
	return s
}

func TestIPSet_UnionSubtractIntersect(t *testing.T) {
	whole := mustSet(t, "10.0.0.0/24")
	one := mustSet(t, "10.0.0.5/32")

	got := whole.Subtract(one).CIDRs()
	want := []string{
		"10.0.0.0/30", "10.0.0.4/32", "10.0.0.6/31", "10.0.0.8/29",
		"10.0.0.16/28", "10.0.0.32/27", "10.0.0.64/26", "10.0.0.128/25",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("/24 minus .5 = %v, want %v", got, want)
	}

	if u := mustSet(t, "10.0.0.0/25").Union(mustSet(t, "10.0.0.128/25")).CIDRs(); !reflect.DeepEqual(u, []string{"10.0.0.0/24"}) {
		t.Errorf("two halves = %v, want the whole /24", u)
	}
	if i := whole.Intersect(mustSet(t, "10.0.0.0/30", "10.0.1.0/24")).CIDRs(); !reflect.DeepEqual(i, []string{"10.0.0.0/30"}) {
		t.Errorf("intersect = %v", i)
	}
	if !whole.Subtract(whole).Empty() {
		t.Error("a set minus itself must be empty")
	}
	if !whole.Equal(mustSet(t, "10.0.0.0/25", "10.0.0.128/25")) {
		t.Error("the same addresses must be equal however they were built")
	}
}

func TestIPSet_CIDRsOfFullIsZeroSlashZero(t *testing.T) {
	if got := Full().CIDRs(); !reflect.DeepEqual(got, []string{"0.0.0.0/0"}) {
		t.Errorf("Full().CIDRs() = %v", got)
	}
	if got := (IPSet{}).CIDRs(); len(got) != 0 {
		t.Errorf("an empty set has no CIDRs, got %v", got)
	}
}

func TestIPSet_RejectsIPv6AndJunk(t *testing.T) {
	for _, in := range []string{"fd00::/8", "10.0.0.0", "10.0.0.0/33", "banana"} {
		_, err := ParseCIDR(in)
		if err == nil || !strings.Contains(err.Error(), "is not an IPv4 CIDR") {
			t.Errorf("ParseCIDR(%q) error = %v, want a message saying it is not an IPv4 CIDR", in, err)
		}
	}
}

func TestIPSet_ParseCIDRMasksHostBits(t *testing.T) {
	// A rule that says 10.0.0.5/24 means the whole 10.0.0.0/24, as in NetworkPolicy.
	if got := mustSet(t, "10.0.0.5/24").CIDRs(); !reflect.DeepEqual(got, []string{"10.0.0.0/24"}) {
		t.Errorf("10.0.0.5/24 = %v", got)
	}
}
