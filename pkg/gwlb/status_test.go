package gwlb

import "testing"

func TestParseRouterLB(t *testing.T) {
	r, err := ParseRouterLB([]byte(`{"segments":{},"lb":{"rejected":"line 3: bad\u0007","lbs":{"web":{"pools":{"api":[{"name":"web1","address":"10.1.0.20","port":8080,"health":"ok"}]}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.Rejected != "line 3: bad" {
		t.Errorf("rejected %q: control characters must go", r.Rejected)
	}
	if m := r.LBs["web"]["api"]; len(m) != 1 || m[0] != (MemberHealth{Name: "web1", Address: "10.1.0.20", Port: 8080, Health: "ok"}) {
		t.Errorf("got %+v", r.LBs)
	}
	if _, err := ParseRouterLB([]byte(`{"segments":{}}`)); err != nil {
		t.Errorf("a router with no lb key reports nothing, not an error: %v", err)
	}
}
