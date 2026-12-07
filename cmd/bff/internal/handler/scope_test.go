package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const testVPC = "vpc-cluster"

func do(h http.HandlerFunc, method, target, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(method, target, strings.NewReader(body)))
	return rec
}

func TestCreateSubnet_IgnoresClientVPCID(t *testing.T) {
	mock := vpc.NewMockClient()
	var got string
	mock.CreateSubnetFn = func(_ context.Context, o vpc.CreateSubnetOptions) (*vpc.Subnet, error) {
		got = o.VPCID
		return &vpc.Subnet{ID: "s1", VPCID: o.VPCID}, nil
	}
	h := NewSubnetHandler(mock, testVPC)
	do(h.CreateSubnet, http.MethodPost, "/api/v1/subnets",
		`{"name":"n","vpc":{"id":"other"},"zone":{"name":"z"},"ipv4CidrBlock":"10.0.0.0/24"}`)
	if got != testVPC {
		t.Fatalf("CreateSubnet got VPC %q, want %q", got, testVPC)
	}
}

func TestCreateRoute_IgnoresClientVPCID(t *testing.T) {
	mock := vpc.NewMockClient()
	var got string
	mock.CreateRouteFn = func(_ context.Context, vpcID, _ string, _ vpc.CreateRouteOptions) (*vpc.Route, error) {
		got = vpcID
		return &vpc.Route{ID: "r1"}, nil
	}
	h := NewRouteHandler(mock, testVPC)
	do(h.CreateRoute, http.MethodPost, "/api/v1/routing-tables/rt1/routes?vpc_id=other",
		`{"destination":"10.0.0.0/8","action":"deliver","zone":"z"}`)
	if got != testVPC {
		t.Fatalf("CreateRoute got VPC %q, want %q", got, testVPC)
	}
}

func TestCreateAddressPrefix_RefusesClientVPCID(t *testing.T) {
	mock := vpc.NewMockClient()
	called := false
	mock.CreateVPCAddressPrefixFn = func(_ context.Context, o vpc.CreateAddressPrefixOptions) (*vpc.AddressPrefix, error) {
		called = true
		return &vpc.AddressPrefix{ID: "p1"}, nil
	}
	h := NewAddressPrefixHandler(mock, testVPC)
	rec := do(h.CreateAddressPrefix, http.MethodPost, "/api/v1/address-prefixes",
		`{"vpcId":"other","cidr":"10.0.0.0/16","zone":"z"}`)
	if rec.Code != http.StatusBadRequest || called {
		t.Fatalf("a body that names a VPC got status %d (VPC called: %v), want 400 and no call", rec.Code, called)
	}
}

func TestListSecurityGroups_IgnoresClientVPCID(t *testing.T) {
	mock := vpc.NewMockClient()
	var got string
	mock.ListSecurityGroupsFn = func(_ context.Context, vpcID string) ([]vpc.SecurityGroup, error) {
		got = vpcID
		return nil, nil
	}
	h := NewSecurityGroupHandler(mock, testVPC)
	do(h.ListSecurityGroups, http.MethodGet, "/api/v1/security-groups?vpc_id=other", "")
	if got != testVPC {
		t.Fatalf("ListSecurityGroups got VPC %q, want %q", got, testVPC)
	}
}

func TestGetVNI_OtherVPCIs404(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.GetVNIFn = func(context.Context, string) (*vpc.VNI, error) {
		return &vpc.VNI{ID: "v1", SubnetID: "s-other"}, nil
	}
	mock.GetSubnetFn = func(context.Context, string) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: "s-other", VPCID: "vpc-other"}, nil
	}
	rec := do(NewVNIHandler(mock, testVPC).GetVNI, http.MethodGet, "/api/v1/vnis/v1", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", rec.Code)
	}
}

func TestGetSecurityGroup_OtherVPCIs404(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.GetSecurityGroupFn = func(context.Context, string) (*vpc.SecurityGroup, error) {
		return &vpc.SecurityGroup{ID: "sg1", VPCID: "vpc-other"}, nil
	}
	rec := do(NewSecurityGroupHandler(mock, testVPC).GetSecurityGroup, http.MethodGet, "/api/v1/security-groups/sg1", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", rec.Code)
	}
}

func TestGetNetworkACL_OtherVPCIs404(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.GetNetworkACLFn = func(context.Context, string) (*vpc.NetworkACL, error) {
		return &vpc.NetworkACL{ID: "a1", VPCID: "vpc-other"}, nil
	}
	rec := do(NewNetworkACLHandler(mock, testVPC).GetNetworkACL, http.MethodGet, "/api/v1/network-acls/a1", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", rec.Code)
	}
}

func TestGetSubnet_OtherVPCIs404(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.GetSubnetFn = func(context.Context, string) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: "s1", VPCID: "vpc-other"}, nil
	}
	rec := do(NewSubnetHandler(mock, testVPC).GetSubnet, http.MethodGet, "/api/v1/subnets/s1", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", rec.Code)
	}
}

func TestListSubnetReservedIPs_OtherVPCSubnetIs404(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.GetSubnetFn = func(context.Context, string) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: "s1", VPCID: "vpc-other"}, nil
	}
	mock.ListSubnetReservedIPsFn = func(context.Context, string) ([]vpc.ReservedIP, error) {
		t.Error("reserved IPs of another VPC's subnet must not be listed")
		return nil, nil
	}
	rec := do(NewReservedIPHandler(mock, testVPC).ListSubnetReservedIPs, http.MethodGet, "/api/v1/subnets/s1/reserved-ips", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", rec.Code)
	}
}

func TestDeletePAR_OtherVPCIs404(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.GetPublicAddressRangeFn = func(context.Context, string) (*vpc.PublicAddressRange, error) {
		return &vpc.PublicAddressRange{ID: "p1", VPCID: "vpc-other"}, nil
	}
	mock.DeletePublicAddressRangeFn = func(context.Context, string) error {
		t.Error("PAR of another VPC must not be deleted")
		return nil
	}
	rec := do(NewPARHandler(mock, nil, testVPC, "abc").DeletePAR, http.MethodDelete, "/api/v1/pars/p1", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", rec.Code)
	}
}

func TestGetVPC_OtherVPCIs404(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.GetVPCFn = func(context.Context, string) (*vpc.VPC, error) {
		t.Error("another VPC must not be fetched")
		return &vpc.VPC{ID: "vpc-other"}, nil
	}
	rec := do(NewVPCHandler(mock, testVPC).GetVPC, http.MethodGet, "/api/v1/vpcs/vpc-other", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", rec.Code)
	}
}

func TestListVNIs_FilterErrorFailsClosed(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.ListVNIsFn = func(context.Context) ([]vpc.VNI, error) {
		return []vpc.VNI{{ID: "v1", SubnetID: "s1"}}, nil
	}
	mock.ListSubnetsFn = func(context.Context, string) ([]vpc.Subnet, error) { return nil, errors.New("boom") }
	rec := do(NewVNIHandler(mock, testVPC).ListVNIs, http.MethodGet, "/api/v1/vnis", "")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("got %d, want 502", rec.Code)
	}
}

func TestListFloatingIPs_FilterErrorFailsClosed(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.ListFloatingIPsFn = func(context.Context) ([]vpc.FloatingIP, error) {
		return []vpc.FloatingIP{{ID: "f1", Target: "v1"}}, nil
	}
	mock.ListSubnetsFn = func(context.Context, string) ([]vpc.Subnet, error) { return nil, errors.New("boom") }
	rec := do(NewFloatingIPHandler(mock, testVPC, "abc").ListFloatingIPs, http.MethodGet, "/api/v1/floating-ips", "")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("got %d, want 502", rec.Code)
	}
}

func TestGatewayMetrics_RejectsBadName(t *testing.T) {
	var recorded []string
	srv, client := fakeThanos(t, &recorded)
	defer srv.Close()
	h := NewNetworkGatewayMetricsHandler(client, allowAllMetrics{})

	for _, target := range []string{
		"/api/v1/network-gateways/a%22%7D/metrics/summary?namespace=team-a",
		"/api/v1/network-gateways/gw/metrics/summary?namespace=x%22%7D",
	} {
		rec := do(h.GetSummary, http.MethodGet, target, "")
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400", target, rec.Code)
		}
	}
	if len(recorded) != 0 {
		t.Fatalf("no query may be sent for a bad name, got %v", recorded)
	}
}

func TestGatewayMetrics_SelectorHasNamespace(t *testing.T) {
	var recorded []string
	srv, client := fakeThanos(t, &recorded)
	defer srv.Close()
	h := NewNetworkGatewayMetricsHandler(client, allowAllMetrics{})

	rec := do(h.GetSummary, http.MethodGet, "/api/v1/network-gateways/gw/metrics/summary?namespace=team-a", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200", rec.Code)
	}
	if len(recorded) == 0 {
		t.Fatal("no queries sent")
	}
	for _, q := range recorded {
		if !strings.Contains(q, `namespace="team-a"`) {
			t.Errorf("query lacks namespace matcher: %s", q)
		}
		// The router pod is named vng-<gateway>; see networkgateway.vngPodName.
		if !strings.Contains(q, `pod="vng-gw"`) {
			t.Errorf("query does not select the router pod vng-gw: %s", q)
		}
	}
}

func TestClampRange(t *testing.T) {
	if _, _, err := clampRange("30d", "1m"); err == nil {
		t.Error("range=30d must be rejected")
	}
	if _, _, err := clampRange("bogus", "1m"); err == nil {
		t.Error("unparseable range must be rejected")
	}
	rng, step, err := clampRange("1h", "1s")
	if err != nil {
		t.Fatal(err)
	}
	if rng != time.Hour || step != 15*time.Second {
		t.Errorf("got range %v step %v, want 1h and 15s", rng, step)
	}
	rng, step, err = clampRange("", "")
	if err != nil || rng != time.Hour || step != time.Minute {
		t.Errorf("defaults: got %v %v %v, want 1h 1m nil", rng, step, err)
	}
	if rng, _, err = clampRange("7d", "1m"); err != nil || rng != 7*24*time.Hour {
		t.Errorf("7d must be allowed, got %v %v", rng, err)
	}
}

func TestBodyLimit(t *testing.T) {
	called := false
	h := LimitBody(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/subnets", strings.NewReader(strings.Repeat("x", 2<<20)))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("got %d, want 413", rec.Code)
	}
	if called {
		t.Fatal("handler must not run for an oversized body")
	}

	small := httptest.NewRecorder()
	h.ServeHTTP(small, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}")))
	if !called || small.Code != http.StatusOK {
		t.Fatalf("small body: called=%v code=%d", called, small.Code)
	}
}

func TestErrorResponsesAreGeneric(t *testing.T) {
	const secret = "SDK-detail-token-abc123"
	mock := vpc.NewMockClient()
	mock.CreateSubnetFn = func(context.Context, vpc.CreateSubnetOptions) (*vpc.Subnet, error) {
		return nil, errors.New(secret)
	}
	mock.ListVPCAddressPrefixesFn = func(context.Context, string) ([]vpc.AddressPrefix, error) {
		return nil, errors.New(secret)
	}
	mock.CreateVPCAddressPrefixFn = func(context.Context, vpc.CreateAddressPrefixOptions) (*vpc.AddressPrefix, error) {
		return nil, errors.New(secret)
	}
	subnets := NewSubnetHandler(mock, testVPC)
	prefixes := NewAddressPrefixHandler(mock, testVPC)

	for name, rec := range map[string]*httptest.ResponseRecorder{
		"create subnet": do(subnets.CreateSubnet, http.MethodPost, "/api/v1/subnets",
			`{"name":"n","zone":{"name":"z"},"ipv4CidrBlock":"10.0.0.0/24"}`),
		"list prefixes": do(prefixes.ListAddressPrefixes, http.MethodGet, "/api/v1/address-prefixes", ""),
		"create prefix": do(prefixes.CreateAddressPrefix, http.MethodPost, "/api/v1/address-prefixes",
			`{"cidr":"10.0.0.0/16","zone":"z"}`),
	} {
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("%s: got %d, want 500", name, rec.Code)
		}
		if strings.Contains(rec.Body.String(), secret) {
			t.Errorf("%s: response leaks the underlying error: %s", name, rec.Body.String())
		}
	}
}

// fakeVPCWithFIP wires a mock where VNI "vni-ours" is on a subnet of the
// configured VPC and "vni-theirs" is on a subnet of another VPC.
func fakeVPCForFIP() *vpc.MockClient {
	mock := vpc.NewMockClient()
	mock.GetVNIFn = func(_ context.Context, id string) (*vpc.VNI, error) {
		if id == "vni-ours" {
			return &vpc.VNI{ID: id, SubnetID: "sub-ours"}, nil
		}
		return &vpc.VNI{ID: id, SubnetID: "sub-theirs"}, nil
	}
	mock.GetSubnetFn = func(_ context.Context, id string) (*vpc.Subnet, error) {
		if id == "sub-ours" {
			return &vpc.Subnet{ID: id, VPCID: testVPC}, nil
		}
		return &vpc.Subnet{ID: id, VPCID: "vpc-other"}, nil
	}
	return mock
}

func TestGetFloatingIP_TargetInOtherVPCIs404(t *testing.T) {
	mock := fakeVPCForFIP()
	mock.GetFloatingIPFn = func(context.Context, string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: "f1", Target: "vni-theirs"}, nil
	}
	rec := do(NewFloatingIPHandler(mock, testVPC, "abc").GetFloatingIP, http.MethodGet, "/api/v1/floating-ips/f1", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", rec.Code)
	}
}

func TestGetFloatingIP_UnboundAndOwnPass(t *testing.T) {
	for name, target := range map[string]string{"unbound": "", "own": "vni-ours"} {
		mock := fakeVPCForFIP()
		mock.GetFloatingIPFn = func(context.Context, string) (*vpc.FloatingIP, error) {
			return &vpc.FloatingIP{ID: "f1", CRN: "crn:f1", Name: "console-a", Target: target}, nil
		}
		mock.ListAttachedTagsFn = func(context.Context, string) ([]string, error) {
			return []string{"rovs-cluster:abc"}, nil
		}
		rec := do(NewFloatingIPHandler(mock, testVPC, "abc").GetFloatingIP, http.MethodGet, "/api/v1/floating-ips/f1", "")
		if rec.Code != http.StatusOK {
			t.Errorf("%s: got %d, want 200", name, rec.Code)
		}
	}
}

func TestUpdateFloatingIP_RejectsFIPInOtherVPC(t *testing.T) {
	mock := fakeVPCForFIP()
	mock.GetFloatingIPFn = func(context.Context, string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: "f1", Target: "vni-theirs"}, nil
	}
	mock.UpdateFloatingIPFn = func(context.Context, string, vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		t.Error("a floating IP of another VPC must not be updated")
		return &vpc.FloatingIP{}, nil
	}
	rec := do(NewFloatingIPHandler(mock, testVPC, "abc").UpdateFloatingIP, http.MethodPatch, "/api/v1/floating-ips/f1", `{"target_id":"vni-ours"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", rec.Code)
	}
}

func TestUpdateFloatingIP_RejectsTargetInOtherVPC(t *testing.T) {
	mock := fakeVPCForFIP()
	mock.GetFloatingIPFn = func(context.Context, string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: "f1", Name: "rovs-abc-fip-x"}, nil
	}
	mock.UpdateFloatingIPFn = func(context.Context, string, vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		t.Error("a floating IP must not be bound to a VNI of another VPC")
		return &vpc.FloatingIP{}, nil
	}
	rec := do(NewFloatingIPHandler(mock, testVPC, "abc").UpdateFloatingIP, http.MethodPatch, "/api/v1/floating-ips/f1", `{"target_id":"vni-theirs"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", rec.Code)
	}
}

func TestUpdateFloatingIP_OwnTargetWorks(t *testing.T) {
	mock := fakeVPCForFIP()
	mock.GetFloatingIPFn = func(context.Context, string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: "f1", Name: "rovs-abc-fip-x"}, nil
	}
	mock.UpdateFloatingIPFn = func(_ context.Context, _ string, o vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: "f1", Target: o.TargetID}, nil
	}
	rec := do(NewFloatingIPHandler(mock, testVPC, "abc").UpdateFloatingIP, http.MethodPatch, "/api/v1/floating-ips/f1", `{"target_id":"vni-ours"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

func TestSetVPCAnnotations_IgnoresClientVPCID(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]interface{}{}}
	setVPCAnnotations(obj, model.CreateNetworkRequest{VPCID: "other"}, testVPC)
	if got := obj.GetAnnotations()["vpc.rovs.ibm.com/vpc-id"]; got != testVPC {
		t.Fatalf("vpc-id annotation %q, want %q", got, testVPC)
	}
}

const localnetBody = `{"name":"n1","topology":"LocalNet","role":"Secondary","vlan_id":"100","zone":"z","cidr":"10.0.0.0/24","target_namespaces":["team-a"],%s}`

func createLocalnet(mock *vpc.MockClient, refs string) (*httptest.ResponseRecorder, *fakeDynamic) {
	dyn := newFakeDynClient()
	h := NewNetworkHandler(nil, dyn, mock, ClusterInfo{Mode: "unmanaged", VPCID: testVPC})
	return do(h.CreateCUDN, http.MethodPost, "/api/v1/cudns", fmt.Sprintf(localnetBody, refs)), dyn
}

func cudnCount(t *testing.T, dyn *fakeDynamic) int {
	t.Helper()
	list, err := dyn.Resource(cudnGVR).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return len(list.Items)
}

func TestCreateCUDN_RejectsForeignSubnet(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.GetSubnetFn = func(context.Context, string) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: "s", VPCID: "vpc-other"}, nil
	}
	rec, dyn := createLocalnet(mock, `"existing_subnet_id":"s"`)
	if rec.Code != http.StatusBadRequest || cudnCount(t, dyn) != 0 {
		t.Fatalf("got %d with %d CUDNs, want 400 and none", rec.Code, cudnCount(t, dyn))
	}
}

func TestCreateCUDN_RejectsForeignSecurityGroup(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.GetSecurityGroupFn = func(_ context.Context, id string) (*vpc.SecurityGroup, error) {
		if id == "sg-b" {
			return &vpc.SecurityGroup{ID: id, VPCID: "vpc-other"}, nil
		}
		return &vpc.SecurityGroup{ID: id, VPCID: testVPC}, nil
	}
	rec, dyn := createLocalnet(mock, `"security_group_ids":"sg-a,sg-b"`)
	if rec.Code != http.StatusBadRequest || cudnCount(t, dyn) != 0 {
		t.Fatalf("got %d with %d CUDNs, want 400 and none", rec.Code, cudnCount(t, dyn))
	}
}

func TestCreateCUDN_AcceptsOwnRefsAndWritesConfiguredVPC(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.GetSubnetFn = func(context.Context, string) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: "s", VPCID: testVPC}, nil
	}
	mock.GetSecurityGroupFn = func(_ context.Context, id string) (*vpc.SecurityGroup, error) {
		return &vpc.SecurityGroup{ID: id, VPCID: testVPC}, nil
	}
	rec, dyn := createLocalnet(mock, `"vpc_id":"other","existing_subnet_id":"s","security_group_ids":"sg-a,sg-b"`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("got %d, want 201: %s", rec.Code, rec.Body.String())
	}
	list, _ := dyn.Resource(cudnGVR).List(context.Background(), metav1.ListOptions{})
	if got := list.Items[0].GetAnnotations()["vpc.rovs.ibm.com/vpc-id"]; got != testVPC {
		t.Fatalf("vpc-id annotation %q, want %q", got, testVPC)
	}
}

func TestListZones_IgnoresClientRegion(t *testing.T) {
	mock := vpc.NewMockClient()
	var got string
	mock.ListZonesFn = func(_ context.Context, region string) ([]vpc.Zone, error) {
		got = region
		return nil, nil
	}
	do(NewZoneHandler(mock, "eu-de").ListZones, http.MethodGet, "/api/v1/zones?region=us-south", "")
	if got != "eu-de" {
		t.Fatalf("ListZones got region %q, want eu-de", got)
	}
}
