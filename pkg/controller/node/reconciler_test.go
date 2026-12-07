package node

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func TestExtractBMServerID(t *testing.T) {
	tests := []struct {
		name       string
		providerID string
		want       string
	}{
		{
			name:       "valid IBM provider ID",
			providerID: "ibm://acct123/us-south/us-south-1/bm-server-abc",
			want:       "bm-server-abc",
		},
		{
			name:       "valid without prefix",
			providerID: "acct123/us-south/us-south-1/bm-server-xyz",
			want:       "bm-server-xyz",
		},
		{
			name:       "empty",
			providerID: "",
			want:       "",
		},
		{
			name:       "too few parts",
			providerID: "ibm://acct/region",
			want:       "",
		},
		{
			name:       "extra parts",
			providerID: "ibm://acct/us-south/us-south-1/bm-123/extra",
			want:       "bm-123",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractBMServerID(tt.providerID)
			if got != tt.want {
				t.Errorf("extractBMServerID(%q) = %q, want %q", tt.providerID, got, tt.want)
			}
		})
	}
}

func TestIsBareMetalNode(t *testing.T) {
	tests := []struct {
		name         string
		instanceType string
		want         bool
	}{
		{"bare metal", "bx2-metal-96x384", true},
		{"virtual", "bx2-4x16", false},
		{"empty", "", false},
		{"metal in name", "cx2d-metal-96x384", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := &corev1.Node{}
			node.Labels = map[string]string{}
			if tt.instanceType != "" {
				node.Labels["node.kubernetes.io/instance-type"] = tt.instanceType
			}
			got := isBareMetalNode(node)
			if got != tt.want {
				t.Errorf("isBareMetalNode(%q) = %v, want %v", tt.instanceType, got, tt.want)
			}
		})
	}
}

func TestIsNodeReady(t *testing.T) {
	tests := []struct {
		name string
		node *corev1.Node
		want bool
	}{
		{
			name: "ready node",
			node: &corev1.Node{
				Status: corev1.NodeStatus{
					Conditions: []corev1.NodeCondition{
						{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
					},
				},
			},
			want: true,
		},
		{
			name: "not ready node",
			node: &corev1.Node{
				Status: corev1.NodeStatus{
					Conditions: []corev1.NodeCondition{
						{Type: corev1.NodeReady, Status: corev1.ConditionFalse},
					},
				},
			},
			want: false,
		},
		{
			name: "no conditions",
			node: &corev1.Node{},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isNodeReady(tt.node)
			if got != tt.want {
				t.Errorf("isNodeReady() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestParseAttachments(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  map[string]string
	}{
		{"empty", "", map[string]string{}},
		{"single", "node1:att-1", map[string]string{"node1": "att-1"}},
		{"multiple", "node1:att-1,node2:att-2", map[string]string{"node1": "att-1", "node2": "att-2"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseAttachments(tt.input)
			if len(got) != len(tt.want) {
				t.Errorf("parseAttachments(%q) len = %d, want %d", tt.input, len(got), len(tt.want))
			}
			for k, v := range tt.want {
				if got[k] != v {
					t.Errorf("parseAttachments(%q)[%q] = %q, want %q", tt.input, k, got[k], v)
				}
			}
		})
	}
}

func readyBareMetalNode(name, providerID string) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: map[string]string{"node.kubernetes.io/instance-type": "bx2d-metal-96x384"},
		},
		Spec: corev1.NodeSpec{ProviderID: providerID},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}
}

func localnetCUDN() *unstructured.Unstructured {
	cudn := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"network": map[string]any{"topology": "Localnet"}},
	}}
	cudn.SetGroupVersionKind(cudnGVK)
	cudn.SetName("vlan250")
	cudn.SetAnnotations(map[string]string{
		annotations.SubnetID: "subnet-1",
		annotations.VLANID:   "250",
	})
	return cudn
}

func nodeReconcilerFor(mode rovs.ClusterMode, objs ...client.Object) (*Reconciler, *vpc.MockClient) {
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	scheme.AddKnownTypeWithName(cudnGVK, &unstructured.Unstructured{})
	scheme.AddKnownTypeWithName(cudnGVK.GroupVersion().WithKind("ClusterUserDefinedNetworkList"), &unstructured.UnstructuredList{})
	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVLANAttachmentFn = func(_ context.Context, opts vpc.CreateVLANAttachmentOptions) (*vpc.VLANAttachment, error) {
		return &vpc.VLANAttachment{ID: "vla-new"}, nil
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	return &Reconciler{Client: cl, Scheme: scheme, VPC: mockVPC, ClusterID: "c-1", Mode: mode}, mockVPC
}

func TestNodeReconciler_FindsLocalnetCUDN(t *testing.T) {
	node := readyBareMetalNode("bm-1", "ibm://acct/eu-de/eu-de-1/server-1")
	r, mockVPC := nodeReconcilerFor(rovs.ModeUnmanaged, node, localnetCUDN())

	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "bm-1"}}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if got := mockVPC.CallCount("CreateVLANAttachment"); got != 1 {
		t.Errorf("CreateVLANAttachment called %d times, want 1: a new node must get an attachment for a Localnet CUDN", got)
	}
}

func TestNodeReconciler_NoopInROVSMode(t *testing.T) {
	node := readyBareMetalNode("bm-1", "ibm://acct/eu-de/eu-de-1/server-1")
	r, mockVPC := nodeReconcilerFor(rovs.ModeROVS, node, localnetCUDN())

	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "bm-1"}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if res.RequeueAfter != 0 {
		t.Errorf("RequeueAfter = %v, want 0", res.RequeueAfter)
	}
	for _, call := range []string{"CreateVLANAttachment", "ListVLANAttachments"} {
		if got := mockVPC.CallCount(call); got != 0 {
			t.Errorf("%s called %d times in ROVS mode, want 0: ROVS attaches VNIs through the containers API", call, got)
		}
	}
}
