package vpc

import "testing"

func strptr(s string) *string { return &s }

func TestNextPageStart(t *testing.T) {
	tests := []struct {
		name string
		href *string
		want *string
	}{
		{
			name: "extracts start token from full next href",
			href: strptr("https://eu-de.iaas.cloud.ibm.com/v1/virtual_network_interfaces?limit=50&start=abc123"),
			want: strptr("abc123"),
		},
		{
			name: "nil when href has no start param",
			href: strptr("https://eu-de.iaas.cloud.ibm.com/v1/subnets?limit=50"),
			want: nil,
		},
		{
			name: "nil for nil href",
			href: nil,
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := nextPageStart(tt.href)
			if (got == nil) != (tt.want == nil) {
				t.Fatalf("nextPageStart() = %v, want %v", got, tt.want)
			}
			if got != nil && *got != *tt.want {
				t.Errorf("nextPageStart() = %q, want %q", *got, *tt.want)
			}
		})
	}
}
