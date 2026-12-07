package sitevpn

import (
	"context"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/types"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// vpcWithTables is vpcWithSubnet plus the given subnet CIDRs and routing tables.
func vpcWithTables(cidrs []string, tables ...vpc.RoutingTable) *vpc.MockClient {
	m := vpcWithSubnet()
	m.ListSubnetsFn = func(context.Context, string) ([]vpc.Subnet, error) {
		out := []vpc.Subnet{{ID: "subnet-1", CIDR: "10.20.0.0/28", Zone: "z1"}}
		for i, c := range cidrs {
			out = append(out, vpc.Subnet{ID: "other-" + string(rune('a'+i)), Name: "tenant-" + string(rune('a'+i)), CIDR: c, Zone: "z1"})
		}
		return out, nil
	}
	m.ListRoutingTablesFn = func(context.Context, string) ([]vpc.RoutingTable, error) { return tables, nil }
	m.CreateVPNGatewayFn = func(_ context.Context, o vpc.CreateVPNGatewayOptions) (*vpc.VPNGateway, error) {
		return &vpc.VPNGateway{ID: "gw-1", Name: o.Name, Mode: o.Mode, Status: "pending", Zone: "z1"}, nil
	}
	return m
}

func reconciledStatus(t *testing.T, vpn *v1alpha1.VPCSiteVPN, m *vpc.MockClient, allowedTables ...string) v1alpha1.VPCSiteVPNStatus {
	t.Helper()
	r := newReconciler(m, vpn)
	r.AllowedRoutingTableIDs = allowedTables
	if err := r.Create(context.Background(), syncedSubnet()); err != nil {
		t.Fatal(err)
	}
	reconcileOnce(t, r)
	got := &v1alpha1.VPCSiteVPN{}
	if err := r.Get(context.Background(), types.NamespacedName{Namespace: "ns", Name: "hq"}, got); err != nil {
		t.Fatal(err)
	}
	return got.Status
}

func TestReconcile_RefusesAPeerNetworkInsideASubnetOfTheVPC(t *testing.T) {
	vpn := siteVPN()
	vpn.Spec.Connections[0].PeerNetworks = []string{"10.250.3.64/26"}
	m := vpcWithTables([]string{"10.250.3.0/24"}, vpc.RoutingTable{ID: "rt-1", IsDefault: true})

	st := reconciledStatus(t, vpn, m)

	if st.Phase != "Failed" || !strings.Contains(st.Message, "10.250.3.64/26") || !strings.Contains(st.Message, "tenant-a") {
		t.Fatalf("want Failed naming the peer network and the subnet it overlaps, got %q %q", st.Phase, st.Message)
	}
	if m.CallCount("CreateVPNGateway") != 0 {
		t.Fatal("a refused spec must not create a billed VPN gateway")
	}
}

func TestReconcile_RefusesAPeerNetworkThatContainsASubnetOfTheVPC(t *testing.T) {
	vpn := siteVPN()
	vpn.Spec.Connections[0].PeerNetworks = []string{"10.128.0.0/9"}
	m := vpcWithTables([]string{"10.250.3.0/24"}, vpc.RoutingTable{ID: "rt-1", IsDefault: true})

	st := reconciledStatus(t, vpn, m)

	if st.Phase != "Failed" || !strings.Contains(st.Message, "tenant-a") {
		t.Fatalf("want Failed naming the subnet, got %q %q", st.Phase, st.Message)
	}
}

func TestReconcile_AllowsAPeerNetworkOutsideEverySubnet(t *testing.T) {
	vpn := siteVPN()
	m := vpcWithTables([]string{"10.250.3.0/24"}, vpc.RoutingTable{ID: "rt-1", IsDefault: true})

	st := reconciledStatus(t, vpn, m)

	if st.Phase == "Failed" {
		t.Fatalf("a peer network outside the VPC must be accepted, got Failed %q", st.Message)
	}
	if m.CallCount("CreateVPNGateway") != 1 {
		t.Fatal("the gateway should be created")
	}
}

func TestReconcile_RefusesARoutingTableThatIsNotInTheVPC(t *testing.T) {
	vpn := siteVPN()
	vpn.Spec.RoutingTableID = "rt-of-another-vpc"
	m := vpcWithTables(nil, vpc.RoutingTable{ID: "rt-1", IsDefault: true})

	st := reconciledStatus(t, vpn, m)

	if st.Phase != "Failed" || !strings.Contains(st.Message, "rt-of-another-vpc") {
		t.Fatalf("want Failed naming the table, got %q %q", st.Phase, st.Message)
	}
	if m.CallCount("CreateVPNGateway") != 0 {
		t.Fatal("a refused spec must not create a billed VPN gateway")
	}
}

func TestReconcile_RefusesTheInternetIngressRoutingTable(t *testing.T) {
	vpn := siteVPN()
	vpn.Spec.RoutingTableID = "rt-ingress"
	m := vpcWithTables(nil,
		vpc.RoutingTable{ID: "rt-1", IsDefault: true},
		vpc.RoutingTable{ID: "rt-ingress", RouteInternetIngress: true})

	st := reconciledStatus(t, vpn, m)

	if st.Phase != "Failed" || !strings.Contains(st.Message, "rt-ingress") {
		t.Fatalf("want Failed naming the table, got %q %q", st.Phase, st.Message)
	}
}

func TestReconcile_AcceptsANamedRoutingTableOnTheAllowList(t *testing.T) {
	vpn := siteVPN()
	vpn.Spec.RoutingTableID = "rt-egress"
	m := vpcWithTables(nil,
		vpc.RoutingTable{ID: "rt-1", IsDefault: true},
		vpc.RoutingTable{ID: "rt-egress"})

	st := reconciledStatus(t, vpn, m, "rt-other", "rt-egress")

	if st.Phase == "Failed" {
		t.Fatalf("a routing table on the allow-list must be accepted, got Failed %q", st.Message)
	}
}

func TestReconcile_RefusesANamedRoutingTableThatIsNotOnTheAllowList(t *testing.T) {
	for name, allowed := range map[string][]string{"empty list": nil, "other table listed": {"rt-other"}} {
		t.Run(name, func(t *testing.T) {
			vpn := siteVPN()
			vpn.Spec.RoutingTableID = "rt-egress"
			m := vpcWithTables(nil,
				vpc.RoutingTable{ID: "rt-1", IsDefault: true},
				vpc.RoutingTable{ID: "rt-egress"})

			st := reconciledStatus(t, vpn, m, allowed...)

			if st.Phase != "Failed" || !strings.Contains(st.Message, "rt-egress") || !strings.Contains(st.Message, "allow") {
				t.Fatalf("want Failed naming the table and the allow-list, got %q %q", st.Phase, st.Message)
			}
			if m.CallCount("CreateVPNGateway") != 0 {
				t.Fatal("a refused spec must not create a billed VPN gateway")
			}
		})
	}
}

func TestReconcile_AcceptsNoNamedTableWithAnEmptyAllowList(t *testing.T) {
	vpn := siteVPN()
	m := vpcWithTables(nil, vpc.RoutingTable{ID: "rt-1", IsDefault: true})

	st := reconciledStatus(t, vpn, m)

	if st.Phase == "Failed" {
		t.Fatalf("the default routing table needs no allow-list, got Failed %q", st.Message)
	}
}

func TestReconcile_RefusesAPeerNetworkInsideAnAddressPrefixOfTheVPC(t *testing.T) {
	vpn := siteVPN()
	vpn.Spec.Connections[0].PeerNetworks = []string{"10.240.9.0/24"}
	m := vpcWithTables([]string{"10.250.3.0/24"}, vpc.RoutingTable{ID: "rt-1", IsDefault: true})
	m.ListVPCAddressPrefixesFn = func(context.Context, string) ([]vpc.AddressPrefix, error) {
		return []vpc.AddressPrefix{{Name: "prefix-z1", CIDR: "10.240.0.0/18"}}, nil
	}

	st := reconciledStatus(t, vpn, m)

	if st.Phase != "Failed" || !strings.Contains(st.Message, "prefix-z1") {
		t.Fatalf("want Failed naming the address prefix, got %q %q", st.Phase, st.Message)
	}
	if m.CallCount("CreateVPNGateway") != 0 {
		t.Fatal("a refused spec must not create a billed VPN gateway")
	}
}

func TestReconcile_RefusesAPeerNetworkInsideAnIBMServiceRange(t *testing.T) {
	for _, cidr := range []string{"161.26.1.0/24", "166.9.0.0/16"} {
		vpn := siteVPN()
		vpn.Spec.Connections[0].PeerNetworks = []string{cidr}
		m := vpcWithTables(nil, vpc.RoutingTable{ID: "rt-1", IsDefault: true})

		st := reconciledStatus(t, vpn, m)

		if st.Phase != "Failed" || !strings.Contains(st.Message, "IBM") {
			t.Fatalf("%s: want Failed naming the IBM service range, got %q %q", cidr, st.Phase, st.Message)
		}
	}
}

func TestReconcile_FailsClosedOnASubnetWithoutAReadableRange(t *testing.T) {
	vpn := siteVPN()
	m := vpcWithTables([]string{"not-a-cidr"}, vpc.RoutingTable{ID: "rt-1", IsDefault: true})

	st := reconciledStatus(t, vpn, m)

	if st.Phase != "Failed" || !strings.Contains(st.Message, "tenant-a") {
		t.Fatalf("want Failed naming the subnet, got %q %q", st.Phase, st.Message)
	}
	if m.CallCount("CreateVPNGateway") != 0 {
		t.Fatal("a check that cannot be done must not let the spec through")
	}
}
