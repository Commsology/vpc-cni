package sitevpn

import (
	"fmt"
	"strings"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func conn(name, peer string, nets ...string) v1alpha1.VPNConnectionSpec {
	return v1alpha1.VPNConnectionSpec{
		Name:         name,
		PeerAddress:  peer,
		PeerNetworks: nets,
		PSKRef:       &v1alpha1.SecretKeyRef{Name: "psk", Key: "key"},
	}
}

func validVPN() *v1alpha1.VPCSiteVPN {
	return &v1alpha1.VPCSiteVPN{Spec: v1alpha1.VPCSiteVPNSpec{
		Provider:      "vpc",
		Mode:          "route",
		SubnetRef:     "vpn-subnet",
		LocalNetworks: []string{"10.10.0.0/24"},
		Connections:   []v1alpha1.VPNConnectionSpec{conn("hq", "203.0.113.10", "192.168.0.0/24")},
	}}
}

func subnetOf(cidr string) *v1alpha1.VPCSubnet {
	return &v1alpha1.VPCSubnet{Spec: v1alpha1.VPCSubnetSpec{IPv4CIDRBlock: cidr}}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*v1alpha1.VPCSiteVPN)
		subnet  *v1alpha1.VPCSubnet
		wantErr string
	}{
		{name: "valid route", subnet: subnetOf("10.20.0.0/28")},
		{name: "valid policy", subnet: subnetOf("10.20.0.0/26"),
			mutate: func(v *v1alpha1.VPCSiteVPN) { v.Spec.Mode = "policy" }},
		{name: "subnet longer than /28", subnet: subnetOf("10.20.0.0/29"), wantErr: "at least /28"},
		{name: "no subnet", subnet: nil, wantErr: "subnetRef"},
		{name: "duplicate connection names", subnet: subnetOf("10.20.0.0/28"), wantErr: "duplicate",
			mutate: func(v *v1alpha1.VPCSiteVPN) {
				v.Spec.Connections = append(v.Spec.Connections, conn("hq", "203.0.113.11", "192.168.1.0/24"))
			}},
		{name: "more than 10 connections", subnet: subnetOf("10.20.0.0/28"), wantErr: "10 connections",
			mutate: func(v *v1alpha1.VPCSiteVPN) {
				v.Spec.Connections = nil
				for i := 0; i < 11; i++ {
					v.Spec.Connections = append(v.Spec.Connections,
						conn(fmt.Sprintf("c%d", i), "203.0.113.10", fmt.Sprintf("192.168.%d.0/24", i)))
				}
			}},
		{name: "peer networks overlap each other", subnet: subnetOf("10.20.0.0/28"), wantErr: "overlap",
			mutate: func(v *v1alpha1.VPCSiteVPN) {
				v.Spec.Connections = append(v.Spec.Connections, conn("branch", "203.0.113.11", "192.168.0.128/25"))
			}},
		{name: "peer network overlaps local network", subnet: subnetOf("10.20.0.0/28"), wantErr: "overlap",
			mutate: func(v *v1alpha1.VPCSiteVPN) { v.Spec.Connections[0].PeerNetworks = []string{"10.10.0.0/16"} }},
		{name: "local network not a CIDR", subnet: subnetOf("10.20.0.0/28"), wantErr: "CIDR",
			mutate: func(v *v1alpha1.VPCSiteVPN) { v.Spec.LocalNetworks = []string{"10.10.0.1"} }},
		{name: "default route as peer network", subnet: subnetOf("10.20.0.0/28"), wantErr: "default route",
			mutate: func(v *v1alpha1.VPCSiteVPN) { v.Spec.Connections[0].PeerNetworks = []string{"0.0.0.0/0"} }},
		{name: "empty peerNetworks", subnet: subnetOf("10.20.0.0/28"), wantErr: "peerNetworks",
			mutate: func(v *v1alpha1.VPCSiteVPN) { v.Spec.Connections[0].PeerNetworks = nil }},
		{name: "pskRef missing", subnet: subnetOf("10.20.0.0/28"), wantErr: "provider vpc needs pskRef on every connection",
			mutate: func(v *v1alpha1.VPCSiteVPN) { v.Spec.Connections[0].PSKRef = nil }},
		{name: "bad peer address", subnet: subnetOf("10.20.0.0/28"), wantErr: "peerAddress",
			mutate: func(v *v1alpha1.VPCSiteVPN) { v.Spec.Connections[0].PeerAddress = "not an address!" }},
		{name: "peer host name is allowed", subnet: subnetOf("10.20.0.0/28"),
			mutate: func(v *v1alpha1.VPCSiteVPN) { v.Spec.Connections[0].PeerAddress = "vpn.example.com" }},
		{name: "policy with no local networks", subnet: subnetOf("10.20.0.0/28"), wantErr: "localNetworks",
			mutate: func(v *v1alpha1.VPCSiteVPN) {
				v.Spec.Mode = "policy"
				v.Spec.LocalNetworks = nil
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vpn := validVPN()
			if tt.mutate != nil {
				tt.mutate(vpn)
			}
			err := Validate(vpn, tt.subnet)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("want no error, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("want error containing %q, got %v", tt.wantErr, err)
			}
		})
	}
}
