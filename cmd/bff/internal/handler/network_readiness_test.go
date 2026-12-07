package handler

import (
	"context"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakedynamic "k8s.io/client-go/dynamic/fake"
)

// newReadinessFakeClient creates a fake dynamic client with readiness-related GVRs registered.
func newReadinessFakeClient() *fakedynamic.FakeDynamicClient {
	scheme := runtime.NewScheme()
	gvrToListKind := map[schema.GroupVersionResource]string{
		readinessVPCSubnetGVR:      "VPCSubnetList",
		readinessVLANAttachmentGVR: "VLANAttachmentList",
	}
	return fakedynamic.NewSimpleDynamicClientWithCustomListKinds(scheme, gvrToListKind)
}

func createReadinessObj(t *testing.T, client *fakedynamic.FakeDynamicClient, gvr schema.GroupVersionResource, obj *unstructured.Unstructured) {
	t.Helper()
	if _, err := client.Resource(gvr).Namespace(obj.GetNamespace()).Create(context.Background(), obj, metav1.CreateOptions{}); err != nil {
		t.Fatalf("failed to create test object %s/%s: %v", obj.GetKind(), obj.GetName(), err)
	}
}

// makeVLANAttachment builds a VLANAttachment CR — only its spec.nodeName is used
// by the resolver, to count distinct bare-metal nodes.
func makeVLANAttachment(name, nodeName string) *unstructured.Unstructured {
	return &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "vpc.rovs.ibm.com/v1alpha1",
			"kind":       "VLANAttachment",
			"metadata": map[string]interface{}{
				"name":      name,
				"namespace": "roks-vpc-network-operator",
			},
			"spec": map[string]interface{}{"nodeName": nodeName},
		},
	}
}

// localNet builds a LocalNet NetworkDefinition with the CUDN annotations the
// resolver reads.
func localNet(name, subnetID, subnetStatus, vlanAttachments string) model.NetworkDefinition {
	return model.NetworkDefinition{
		Name:            name,
		Kind:            "ClusterUserDefinedNetwork",
		Topology:        "LocalNet",
		SubnetID:        subnetID,
		SubnetStatus:    subnetStatus,
		VLANAttachments: vlanAttachments,
	}
}

func TestResolve_AllSynced(t *testing.T) {
	client := newReadinessFakeClient()
	// 3 BM nodes have attachments cluster-wide → expected = 3.
	createReadinessObj(t, client, readinessVLANAttachmentGVR, makeVLANAttachment("vla-node1", "node1"))
	createReadinessObj(t, client, readinessVLANAttachmentGVR, makeVLANAttachment("vla-node2", "node2"))
	createReadinessObj(t, client, readinessVLANAttachmentGVR, makeVLANAttachment("vla-node3", "node3"))

	resolver := NewNetworkReadinessResolver(client)
	networks := []model.NetworkDefinition{
		localNet("localnet-1", "02b7-subnet", "available", "node1:a1,node2:a2,node3:a3"),
	}

	r := resolver.Resolve(context.Background(), networks)["localnet-1"]
	if r == nil {
		t.Fatal("expected readiness for localnet-1")
	}
	if !r.Ready {
		t.Errorf("expected ready=true, got false")
	}
	if r.Components[0].Type != "subnet" || !r.Components[0].Ready {
		t.Errorf("subnet component: type=%s ready=%v", r.Components[0].Type, r.Components[0].Ready)
	}
	if r.Components[1].Type != "vlanAttachments" || !r.Components[1].Ready {
		t.Errorf("vlanAttachments component: type=%s ready=%v", r.Components[1].Type, r.Components[1].Ready)
	}
	if r.Components[1].Expected != 3 || r.Components[1].Actual != 3 {
		t.Errorf("vlanAttachments expected=3 actual=3, got expected=%d actual=%d", r.Components[1].Expected, r.Components[1].Actual)
	}
}

func TestResolve_SubnetNotCreated(t *testing.T) {
	client := newReadinessFakeClient()
	createReadinessObj(t, client, readinessVLANAttachmentGVR, makeVLANAttachment("vla-node1", "node1"))

	resolver := NewNetworkReadinessResolver(client)
	// No subnet-id annotation → subnet not created yet.
	networks := []model.NetworkDefinition{localNet("localnet-1", "", "", "")}

	r := resolver.Resolve(context.Background(), networks)["localnet-1"]
	if r == nil {
		t.Fatal("expected readiness for localnet-1")
	}
	if r.Ready {
		t.Error("expected ready=false when subnet not created")
	}
	if r.Components[0].Type != "subnet" || r.Components[0].Ready || r.Components[0].Message != "VPC subnet not yet created" {
		t.Errorf("subnet component: ready=%v msg=%q", r.Components[0].Ready, r.Components[0].Message)
	}
	if r.Components[1].Message != "Waiting for VPC subnet" {
		t.Errorf("vlan component message = %q, want 'Waiting for VPC subnet'", r.Components[1].Message)
	}
}

func TestResolve_SubnetPending(t *testing.T) {
	client := newReadinessFakeClient()
	createReadinessObj(t, client, readinessVLANAttachmentGVR, makeVLANAttachment("vla-node1", "node1"))

	resolver := NewNetworkReadinessResolver(client)
	// subnet-id present but status not "available" → not ready.
	networks := []model.NetworkDefinition{localNet("localnet-1", "02b7-subnet", "pending", "node1:a1")}

	r := resolver.Resolve(context.Background(), networks)["localnet-1"]
	if r == nil {
		t.Fatal("expected readiness for localnet-1")
	}
	if r.Ready {
		t.Error("expected ready=false for pending subnet")
	}
	if r.Components[0].Ready || r.Components[0].Message != "Subnet status: pending" {
		t.Errorf("subnet component: ready=%v msg=%q", r.Components[0].Ready, r.Components[0].Message)
	}
}

func TestResolve_PartialVLANAttachments(t *testing.T) {
	client := newReadinessFakeClient()
	// 3 BM nodes exist cluster-wide → expected = 3.
	createReadinessObj(t, client, readinessVLANAttachmentGVR, makeVLANAttachment("vla-node1", "node1"))
	createReadinessObj(t, client, readinessVLANAttachmentGVR, makeVLANAttachment("vla-node2", "node2"))
	createReadinessObj(t, client, readinessVLANAttachmentGVR, makeVLANAttachment("vla-node3", "node3"))

	resolver := NewNetworkReadinessResolver(client)
	// CUDN only attached to 2 of the 3 nodes.
	networks := []model.NetworkDefinition{localNet("localnet-1", "02b7-subnet", "available", "node1:a1,node2:a2")}

	r := resolver.Resolve(context.Background(), networks)["localnet-1"]
	if r == nil {
		t.Fatal("expected readiness")
	}
	if r.Ready {
		t.Error("expected ready=false with partial VLAN attachments")
	}
	vla := r.Components[1]
	if vla.Expected != 3 || vla.Actual != 2 || vla.Ready {
		t.Errorf("expected 3/2 not-ready, got expected=%d actual=%d ready=%v", vla.Expected, vla.Actual, vla.Ready)
	}
}

func TestResolve_Layer2_NoReadiness(t *testing.T) {
	resolver := NewNetworkReadinessResolver(newReadinessFakeClient())
	networks := []model.NetworkDefinition{
		{Name: "layer2-net", Kind: "ClusterUserDefinedNetwork", Topology: "Layer2"},
	}
	if _, ok := resolver.Resolve(context.Background(), networks)["layer2-net"]; ok {
		t.Error("Layer2 network should not have readiness computed")
	}
}

func TestResolve_ZeroBMNodes(t *testing.T) {
	// No VLANAttachment CRs → bmNodeCount 0 → VLAN vacuously ready.
	resolver := NewNetworkReadinessResolver(newReadinessFakeClient())
	networks := []model.NetworkDefinition{localNet("localnet-1", "02b7-subnet", "available", "")}

	r := resolver.Resolve(context.Background(), networks)["localnet-1"]
	if r == nil {
		t.Fatal("expected readiness")
	}
	if !r.Ready {
		t.Error("expected ready=true (vacuously ready with 0 BM nodes)")
	}
	vla := r.Components[1]
	if !vla.Ready || vla.Expected != 0 {
		t.Errorf("vlanAttachments: ready=%v expected=%d", vla.Ready, vla.Expected)
	}
}

func TestResolveOne(t *testing.T) {
	client := newReadinessFakeClient()
	createReadinessObj(t, client, readinessVLANAttachmentGVR, makeVLANAttachment("vla-node1", "node1"))

	resolver := NewNetworkReadinessResolver(client)
	r := resolver.ResolveOne(context.Background(), localNet("localnet-1", "02b7-subnet", "available", "node1:a1"))
	if r == nil {
		t.Fatal("expected readiness")
	}
	if !r.Ready {
		t.Error("expected ready=true")
	}
}

func TestResolve_ErrorStateFromSubnetError(t *testing.T) {
	r := NewNetworkReadinessResolver(nil) // nil dynamic client → bmNodeCount 0
	net := model.NetworkDefinition{
		Name:         "localnet-err",
		Topology:     "LocalNet",
		SubnetStatus: "error",
		SubnetError:  "Subnet CIDR 172.16.10.0/24 conflicts with existing subnet: subnet-xyz",
	}
	got := r.ResolveOne(context.Background(), net)
	if got == nil {
		t.Fatal("expected readiness, got nil")
	}
	if got.State != "error" {
		t.Errorf("expected State='error', got %q", got.State)
	}
	if got.Ready {
		t.Error("expected Ready=false in error state")
	}
	if got.Components[0].Type != "subnet" || got.Components[0].Message == "" {
		t.Errorf("expected subnet component to carry the error message, got %+v", got.Components[0])
	}
}

func TestResolve_ErrorStateFromSubnetErrorMessageOnly(t *testing.T) {
	// The operator normally writes both subnet-status=error and subnet-error,
	// but a non-empty subnet-error alone must still classify as error.
	r := NewNetworkReadinessResolver(nil)
	net := model.NetworkDefinition{
		Name:        "localnet-msg-only",
		Topology:    "LocalNet",
		SubnetError: "CreateSubnet failed: quota exceeded",
	}
	got := r.ResolveOne(context.Background(), net)
	if got == nil {
		t.Fatal("expected readiness, got nil")
	}
	if got.State != "error" {
		t.Errorf("expected State='error' from subnet-error alone, got %q", got.State)
	}
	if got.Ready {
		t.Error("expected Ready=false in error state")
	}
}

func TestResolve_ProvisioningAndReadyStates(t *testing.T) {
	r := NewNetworkReadinessResolver(nil)

	// No subnet yet → provisioning.
	prov := r.ResolveOne(context.Background(), model.NetworkDefinition{Name: "p", Topology: "LocalNet"})
	if prov.State != "provisioning" {
		t.Errorf("expected State='provisioning', got %q", prov.State)
	}

	// Subnet available, 0 BM nodes → ready.
	rdy := r.ResolveOne(context.Background(), model.NetworkDefinition{
		Name: "r", Topology: "LocalNet", SubnetID: "subnet-1", SubnetStatus: "available",
	})
	if rdy.State != "ready" || !rdy.Ready {
		t.Errorf("expected ready state, got State=%q Ready=%v", rdy.State, rdy.Ready)
	}
}
