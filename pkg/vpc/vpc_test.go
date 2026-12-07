package vpc

import (
	"testing"

	"github.com/IBM/vpc-go-sdk/vpcv1"
)

func strPtr(s string) *string { return &s }

// A VPC advertises the resolvers its instances should use. Which pair it hands
// out depends on configuration — 161.26.0.10/.11 for default resolution, but
// 161.26.0.7/.8 when DNS Services private DNS is in play — so the servers must
// be read from the VPC rather than hardcoded, or guests silently lose the
// ability to resolve private zones.
func TestVPCFromSDK_ReadsDNSServers(t *testing.T) {
	v := vpcFromSDK(&vpcv1.VPC{
		ID: strPtr("vpc-1"),
		Dns: &vpcv1.Vpcdns{
			Resolver: &vpcv1.VpcdnsResolver{
				Servers: []vpcv1.DnsServer{
					{Address: strPtr("161.26.0.7")},
					{Address: strPtr("161.26.0.8")},
				},
			},
		},
	})

	want := []string{"161.26.0.7", "161.26.0.8"}
	if len(v.DNSServers) != len(want) {
		t.Fatalf("DNSServers = %v, want %v", v.DNSServers, want)
	}
	for i := range want {
		if v.DNSServers[i] != want[i] {
			t.Errorf("DNSServers[%d] = %q, want %q", i, v.DNSServers[i], want[i])
		}
	}
}

// The resolver is an SDK interface with several concrete shapes (system,
// manual, delegated). Parsing must not depend on which one came back.
func TestVPCFromSDK_ReadsDNSServersFromSystemResolver(t *testing.T) {
	v := vpcFromSDK(&vpcv1.VPC{
		ID: strPtr("vpc-1"),
		Dns: &vpcv1.Vpcdns{
			Resolver: &vpcv1.VpcdnsResolverTypeSystem{
				Servers: []vpcv1.DnsServer{{Address: strPtr("161.26.0.10")}},
			},
		},
	})

	if len(v.DNSServers) != 1 || v.DNSServers[0] != "161.26.0.10" {
		t.Errorf("DNSServers = %v, want [161.26.0.10]", v.DNSServers)
	}
}

func TestVPCFromSDK_NoDNSYieldsNoServers(t *testing.T) {
	v := vpcFromSDK(&vpcv1.VPC{ID: strPtr("vpc-1")})
	if len(v.DNSServers) != 0 {
		t.Errorf("DNSServers = %v, want empty", v.DNSServers)
	}
}
