package annotations

import "testing"

func TestHasAny(t *testing.T) {
	tests := []struct {
		name   string
		annots map[string]string
		want   bool
	}{
		{"nil map", nil, false},
		{"empty map", map[string]string{}, false},
		{"foreign annotations only", map[string]string{"k8s.ovn.org/foo": "bar", "example.com/x": "y"}, false},
		{"one vpc.rovs annotation", map[string]string{"vpc.rovs.ibm.com/vlan-id": "100"}, true},
		{"vpc.rovs among others", map[string]string{"other": "z", CIDR: "10.0.0.0/24"}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := HasAny(tc.annots); got != tc.want {
				t.Errorf("HasAny(%v) = %v, want %v", tc.annots, got, tc.want)
			}
		})
	}
}
