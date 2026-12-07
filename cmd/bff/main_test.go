package main

import "testing"

func TestClusterModeFrom(t *testing.T) {
	cases := []struct {
		name, bffMode, clusterMode, detected, want string
	}{
		{"BFF override wins", "rovs", "unmanaged", "unmanaged", "rovs"},
		{"operator mode from the chart", "", "unmanaged", "rovs", "unmanaged"},
		{"operator mode rovs", "", "rovs", "unmanaged", "rovs"},
		{"auto-detect when neither is set", "", "", "rovs", "rovs"},
	}
	for _, c := range cases {
		env := map[string]string{"BFF_CLUSTER_MODE": c.bffMode, "CLUSTER_MODE": c.clusterMode}
		got := clusterModeFrom(func(k string) string { return env[k] }, func() string { return c.detected })
		if got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestMain_RequiresClusterID(t *testing.T) {
	if _, err := clusterIDFrom(func(string) string { return "" }); err == nil || err.Error() != "CLUSTER_ID is required" {
		t.Fatalf("got %v, want CLUSTER_ID is required", err)
	}
	got, err := clusterIDFrom(func(k string) string {
		if k == "CLUSTER_ID" {
			return "abc"
		}
		return ""
	})
	if err != nil || got != "abc" {
		t.Fatalf("got %q, %v", got, err)
	}
}
