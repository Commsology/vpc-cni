package network

import (
	"context"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// vlaTestSetup builds a CUDN "test-cudn" with one attachment vla-1 on
// bm-node-1 (server-1), and a mock whose server-1 lists the given attachments.
func vlaTestSetup(t *testing.T, vlanAnnotation string, listed []vpc.VLANAttachment) (*vpc.MockClient, func() ([]LeftAttachment, error)) {
	t.Helper()
	annots := map[string]string{annotations.VLANAttachments: "bm-node-1:vla-1"}
	if vlanAnnotation != "" {
		annots[annotations.VLANID] = vlanAnnotation
	}
	obj := makeTestObj("test-cudn", annots)
	node1 := makeBareMetalNode("bm-node-1", "ibm://acct/us-south/us-south-1/server-1")
	fakeClient := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(obj, node1).Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.ListVLANAttachmentsFn = func(_ context.Context, bmServerID string) ([]vpc.VLANAttachment, error) {
		if bmServerID != "server-1" {
			t.Errorf("ListVLANAttachments(%q), want server-1", bmServerID)
		}
		return listed, nil
	}
	mockVPC.DeleteVLANAttachmentFn = func(_ context.Context, _, _ string) error { return nil }
	return mockVPC, func() ([]LeftAttachment, error) {
		return DeleteVLANAttachments(context.Background(), fakeClient, mockVPC, obj, "vpc-123", "cluster-abc")
	}
}

func TestDeleteVLANAttachments_ForeignNameLeft(t *testing.T) {
	mockVPC, run := vlaTestSetup(t, "100", []vpc.VLANAttachment{{ID: "vla-1", Name: "team-b-vla", VLANID: 100}})

	left, err := run()
	if err != nil {
		t.Fatalf("DeleteVLANAttachments() error = %v", err)
	}
	if n := mockVPC.CallCount("DeleteVLANAttachment"); n != 0 {
		t.Errorf("DeleteVLANAttachment called %d times, want 0", n)
	}
	want := LeftAttachment{Name: "team-b-vla", BMServerID: "server-1"}
	if len(left) != 1 || left[0] != want {
		t.Errorf("left = %+v, want [%+v]", left, want)
	}
}

func TestDeleteVLANAttachments_OldVLANIDLeft(t *testing.T) {
	oldName := NetworkAttachmentName("cluster-abc", "", "test-cudn", 100)
	mockVPC, run := vlaTestSetup(t, "200", []vpc.VLANAttachment{{ID: "vla-1", Name: oldName, VLANID: 100}})

	left, err := run()
	if err != nil {
		t.Fatalf("DeleteVLANAttachments() error = %v", err)
	}
	if n := mockVPC.CallCount("DeleteVLANAttachment"); n != 0 {
		t.Errorf("DeleteVLANAttachment called %d times, want 0", n)
	}
	if len(left) != 1 || left[0].Name != oldName {
		t.Errorf("left = %+v, want one entry named %q", left, oldName)
	}
}

func TestDeleteVLANAttachments_MissingVLANAnnotationLeavesAll(t *testing.T) {
	name := NetworkAttachmentName("cluster-abc", "", "test-cudn", 100)
	mockVPC, run := vlaTestSetup(t, "", []vpc.VLANAttachment{{ID: "vla-1", Name: name, VLANID: 100}})

	left, err := run()
	if err != nil {
		t.Fatalf("DeleteVLANAttachments() error = %v", err)
	}
	if n := mockVPC.CallCount("DeleteVLANAttachment"); n != 0 {
		t.Errorf("DeleteVLANAttachment called %d times, want 0", n)
	}
	if len(left) != 1 {
		t.Errorf("left = %+v, want one entry", left)
	}
}

func TestDeleteVLANAttachments_NonNumericVLANAnnotationLeavesAll(t *testing.T) {
	name := NetworkAttachmentName("cluster-abc", "", "test-cudn", 100)
	mockVPC, run := vlaTestSetup(t, "abc", []vpc.VLANAttachment{{ID: "vla-1", Name: name, VLANID: 100}})

	left, err := run()
	if err != nil {
		t.Fatalf("DeleteVLANAttachments() error = %v", err)
	}
	if n := mockVPC.CallCount("DeleteVLANAttachment"); n != 0 {
		t.Errorf("DeleteVLANAttachment called %d times, want 0", n)
	}
	if len(left) != 1 {
		t.Errorf("left = %+v, want one entry", left)
	}
}

// Attachments created before #3 (a6b860f) carry the old names: the network
// path built rovs-<cluster>-<name>-vlan<N>, the node reconciler rovs-<name>-vlan<N>.
func TestDeleteVLANAttachments_LegacyNameDeleted(t *testing.T) {
	for _, legacy := range []string{"rovs-cluster-abc-test-cudn-vlan100", "rovs-test-cudn-vlan100"} {
		t.Run(legacy, func(t *testing.T) {
			mockVPC, run := vlaTestSetup(t, "100", []vpc.VLANAttachment{{ID: "vla-1", Name: legacy, VLANID: 100}})

			left, err := run()
			if err != nil {
				t.Fatalf("DeleteVLANAttachments() error = %v", err)
			}
			if n := mockVPC.CallCount("DeleteVLANAttachment"); n != 1 {
				t.Errorf("DeleteVLANAttachment called %d times, want 1", n)
			}
			if len(left) != 0 {
				t.Errorf("left = %+v, want none", left)
			}
		})
	}
}

func TestDeleteVLANAttachments_LegacyNameOtherClusterLeft(t *testing.T) {
	mockVPC, run := vlaTestSetup(t, "100", []vpc.VLANAttachment{{ID: "vla-1", Name: "rovs-sno1-test-cudn-vlan100", VLANID: 100}})

	left, err := run()
	if err != nil {
		t.Fatalf("DeleteVLANAttachments() error = %v", err)
	}
	if n := mockVPC.CallCount("DeleteVLANAttachment"); n != 0 {
		t.Errorf("DeleteVLANAttachment called %d times, want 0", n)
	}
	if len(left) != 1 {
		t.Errorf("left = %+v, want one entry", left)
	}
}

func TestDeleteVLANAttachments_OwnDeleted(t *testing.T) {
	name := NetworkAttachmentName("cluster-abc", "", "test-cudn", 100)
	mockVPC, run := vlaTestSetup(t, "100", []vpc.VLANAttachment{{ID: "vla-1", Name: name, VLANID: 100}})
	var deleted string
	mockVPC.DeleteVLANAttachmentFn = func(_ context.Context, bmServerID, id string) error {
		deleted = bmServerID + "/" + id
		return nil
	}

	left, err := run()
	if err != nil {
		t.Fatalf("DeleteVLANAttachments() error = %v", err)
	}
	if deleted != "server-1/vla-1" {
		t.Errorf("deleted %q, want server-1/vla-1", deleted)
	}
	if len(left) != 0 {
		t.Errorf("left = %+v, want none", left)
	}
}

func TestDeleteVLANAttachments_AlreadyGoneIsOK(t *testing.T) {
	other := NetworkAttachmentName("cluster-abc", "", "other", 100)
	mockVPC, run := vlaTestSetup(t, "100", []vpc.VLANAttachment{{ID: "vla-other", Name: other, VLANID: 100}})

	left, err := run()
	if err != nil {
		t.Fatalf("DeleteVLANAttachments() error = %v", err)
	}
	if n := mockVPC.CallCount("DeleteVLANAttachment"); n != 0 {
		t.Errorf("DeleteVLANAttachment called %d times, want 0", n)
	}
	if len(left) != 0 {
		t.Errorf("left = %+v, want none", left)
	}
}

func TestDeleteVLANAttachments_ListsEachServerOnce(t *testing.T) {
	annots := map[string]string{
		annotations.VLANAttachments: "bm-node-1:vla-1,bm-node-1b:vla-2",
		annotations.VLANID:          "100",
	}
	obj := makeTestObj("test-cudn", annots)
	// Two node names that resolve to the same bare metal server.
	n1 := makeBareMetalNode("bm-node-1", "ibm://acct/us-south/us-south-1/server-1")
	n2 := makeBareMetalNode("bm-node-1b", "ibm://acct/us-south/us-south-1/server-1")
	fakeClient := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(obj, n1, n2).Build()
	name := NetworkAttachmentName("cluster-abc", "", "test-cudn", 100)
	mockVPC := vpc.NewMockClient()
	mockVPC.ListVLANAttachmentsFn = func(_ context.Context, _ string) ([]vpc.VLANAttachment, error) {
		return []vpc.VLANAttachment{{ID: "vla-1", Name: name}, {ID: "vla-2", Name: name}}, nil
	}
	mockVPC.DeleteVLANAttachmentFn = func(_ context.Context, _, _ string) error { return nil }

	if _, err := DeleteVLANAttachments(context.Background(), fakeClient, mockVPC, obj, "vpc-123", "cluster-abc"); err != nil {
		t.Fatalf("DeleteVLANAttachments() error = %v", err)
	}
	if n := mockVPC.CallCount("ListVLANAttachments"); n != 1 {
		t.Errorf("ListVLANAttachments called %d times, want 1", n)
	}
	if n := mockVPC.CallCount("DeleteVLANAttachment"); n != 2 {
		t.Errorf("DeleteVLANAttachment called %d times, want 2", n)
	}
}

func TestOwnedNetworkSubnet(t *testing.T) {
	cudn := func() client.Object {
		return makeTestObj("test-cudn", map[string]string{annotations.SubnetID: "sub-1"})
	}
	udn := func() client.Object {
		return makeNamespacedTestObj("tenant-a", "test-udn", map[string]string{annotations.SubnetID: "sub-1"})
	}
	cases := []struct {
		name      string
		obj       func() client.Object
		subnet    *vpc.Subnet
		getErr    error
		wantNil   bool
		wantOwned bool
		wantErr   bool
	}{
		{name: "own", obj: cudn, subnet: &vpc.Subnet{ID: "sub-1", Name: NetworkSubnetName("cluster-abc", "", "test-cudn")}, wantOwned: true},
		{name: "own udn", obj: udn, subnet: &vpc.Subnet{ID: "sub-1", Name: NetworkSubnetName("cluster-abc", "tenant-a", "test-udn")}, wantOwned: true},
		// Names built before #3 (a6b860f); EnsureVPCSubnet never renames them.
		{name: "legacy cudn", obj: cudn, subnet: &vpc.Subnet{ID: "sub-1", Name: "rovs-cluster-abc-test-cudn"}, wantOwned: true},
		// The legacy UDN name can collide across namespaces (a + b-c vs a-b + c),
		// so only a cluster-scoped network accepts its legacy name.
		{name: "legacy udn name not owned", obj: udn, subnet: &vpc.Subnet{ID: "sub-1", Name: "rovs-cluster-abc-tenant-a-test-udn"}},
		{name: "legacy truncated", obj: func() client.Object {
			return makeTestObj("a-very-long-network-name-that-pushes-past-the-limit-of-the-vpc-api", map[string]string{annotations.SubnetID: "sub-1"})
		}, subnet: &vpc.Subnet{ID: "sub-1", Name: TruncateVPCName("rovs-cluster-abc-a-very-long-network-name-that-pushes-past-the-limit-of-the-vpc-api")}, wantOwned: true},
		{name: "legacy other cluster", obj: cudn, subnet: &vpc.Subnet{ID: "sub-1", Name: "rovs-sno1-test-cudn"}},
		{name: "foreign", obj: cudn, subnet: &vpc.Subnet{ID: "sub-1", Name: "team-b-subnet"}},
		{name: "gone", obj: cudn, getErr: errString("subnet not found"), wantNil: true},
		{name: "nil without error", obj: cudn, wantNil: true},
		{name: "read error", obj: cudn, getErr: errString("500 internal error"), wantNil: true, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mockVPC := vpc.NewMockClient()
			mockVPC.GetSubnetFn = func(_ context.Context, id string) (*vpc.Subnet, error) {
				if id != "sub-1" {
					t.Errorf("GetSubnet(%q), want sub-1", id)
				}
				return tc.subnet, tc.getErr
			}
			sub, owned, err := OwnedNetworkSubnet(context.Background(), mockVPC, "cluster-abc", tc.obj())
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if (sub == nil) != tc.wantNil {
				t.Errorf("subnet = %+v, wantNil %v", sub, tc.wantNil)
			}
			if owned != tc.wantOwned {
				t.Errorf("owned = %v, want %v", owned, tc.wantOwned)
			}
		})
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func TestDeleteVLANAttachments_ListErrorReturnsError(t *testing.T) {
	mockVPC, run := vlaTestSetup(t, "100", nil)
	mockVPC.ListVLANAttachmentsFn = func(_ context.Context, _ string) ([]vpc.VLANAttachment, error) {
		return nil, errString("500 internal error")
	}

	if _, err := run(); err == nil {
		t.Fatal("DeleteVLANAttachments() = nil, want the list error")
	}
	if n := mockVPC.CallCount("DeleteVLANAttachment"); n != 0 {
		t.Errorf("DeleteVLANAttachment called %d times, want 0", n)
	}
}
