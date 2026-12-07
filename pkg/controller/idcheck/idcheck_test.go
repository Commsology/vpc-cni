package idcheck

import (
	"context"
	"errors"
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const (
	ourVPC  = "r010-ours"
	ourZone = "eu-de-1"
)

func newChecker(m *vpc.MockClient, nodes ...*corev1.Node) *Checker {
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	b := fake.NewClientBuilder().WithScheme(s)
	for _, n := range nodes {
		b = b.WithObjects(n)
	}
	return &Checker{VPC: m, Nodes: b.Build(), VPCID: ourVPC, Zone: ourZone, ResourceGroupID: "rg-ours", ClusterID: "cluster-abc"}
}

func notFound() error { return fmt.Errorf("VPC API GetX: Not Found") }

// transient is a 500-shaped error: not a refusal.
func transient() error { return fmt.Errorf("VPC API: 500 Internal Server Error") }

func wantRefused(t *testing.T, err error, msg string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected refusal %q, got nil", msg)
	}
	if !IsRefused(err) {
		t.Fatalf("expected a refusal, got %T: %v", err, err)
	}
	if err.Error() != msg {
		t.Errorf("message:\n got  %s\n want %s", err.Error(), msg)
	}
}

func wantTransient(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected a transient error, got nil")
	}
	if IsRefused(err) {
		t.Fatalf("transient error must not be a refusal: %v", err)
	}
}

func TestRefusedError(t *testing.T) {
	err := error(&RefusedError{Field: "spec.x", Reason: "bad"})
	if err.Error() != "spec.x: bad" {
		t.Errorf("Error() = %q", err.Error())
	}
	if !IsRefused(fmt.Errorf("wrapped: %w", err)) {
		t.Error("IsRefused must see through wrapping")
	}
	if IsRefused(errors.New("other")) || IsRefused(nil) {
		t.Error("IsRefused must be false for other errors and nil")
	}
}

// A refusal whose text is a whole sentence carries no field: Error() is the
// reason alone, with no leading ": ".
func TestRefusedError_NoFieldIsReasonOnly(t *testing.T) {
	err := error(&RefusedError{Reason: "Floating IP `fip-1` is not tagged for this cluster."})
	if err.Error() != "Floating IP `fip-1` is not tagged for this cluster." {
		t.Errorf("Error() = %q", err.Error())
	}
}

func TestVPCIs(t *testing.T) {
	c := newChecker(vpc.NewMockClient())
	if err := c.VPCIs("spec.vpcID", ourVPC); err != nil {
		t.Errorf("own VPC refused: %v", err)
	}
	wantRefused(t, c.VPCIs("spec.vpcID", "r010-other"), `spec.vpcID: "r010-other" is not this cluster's VPC`)
	wantRefused(t, c.VPCIs("spec.vpcID", ""), `spec.vpcID: "" is not this cluster's VPC`)
}

func TestEmptyOrEqual(t *testing.T) {
	c := newChecker(vpc.NewMockClient())
	if err := c.EmptyOrEqual("spec.clusterID", "", "cluster-abc", "cluster ID"); err != nil {
		t.Errorf("empty refused: %v", err)
	}
	if err := c.EmptyOrEqual("spec.clusterID", "cluster-abc", "cluster-abc", "cluster ID"); err != nil {
		t.Errorf("equal refused: %v", err)
	}
	wantRefused(t, c.EmptyOrEqual("spec.resourceGroupID", "rg-other", "rg-ours", "resource group"),
		`spec.resourceGroupID: "rg-other" is not this cluster's resource group ("rg-ours")`)
	wantRefused(t, c.EmptyOrEqual("spec.clusterID", "cluster-x", "cluster-abc", "cluster ID"),
		`spec.clusterID: "cluster-x" is not this cluster's cluster ID ("cluster-abc")`)
}

func TestSubnetInVPCZone(t *testing.T) {
	m := vpc.NewMockClient()
	m.GetSubnetFn = func(_ context.Context, id string) (*vpc.Subnet, error) {
		switch id {
		case "sn-ok":
			return &vpc.Subnet{ID: id, VPCID: ourVPC, Zone: ourZone}, nil
		case "sn-vpc":
			return &vpc.Subnet{ID: id, VPCID: "r010-other", Zone: ourZone}, nil
		case "sn-zone":
			return &vpc.Subnet{ID: id, VPCID: ourVPC, Zone: "eu-de-2"}, nil
		case "sn-gone":
			return nil, notFound()
		}
		return nil, transient()
	}
	c := newChecker(m)
	ctx := context.Background()
	if err := c.SubnetInVPCZone(ctx, "spec.subnetID", "sn-ok"); err != nil {
		t.Errorf("own subnet refused: %v", err)
	}
	wantRefused(t, c.SubnetInVPCZone(ctx, "spec.subnetID", "sn-vpc"), `spec.subnetID: subnet "sn-vpc" is not in this cluster's VPC`)
	wantRefused(t, c.SubnetInVPCZone(ctx, "spec.subnetID", "sn-zone"), `spec.subnetID: subnet "sn-zone" is in zone eu-de-2, not eu-de-1`)
	wantRefused(t, c.SubnetInVPCZone(ctx, "spec.subnetRef", "sn-gone"), `spec.subnetRef: subnet "sn-gone" does not exist`)
	wantTransient(t, c.SubnetInVPCZone(ctx, "spec.subnetID", "sn-500"))
}

func TestSecurityGroupsInVPC(t *testing.T) {
	m := vpc.NewMockClient()
	m.GetSecurityGroupFn = func(_ context.Context, id string) (*vpc.SecurityGroup, error) {
		switch id {
		case "sg-ok":
			return &vpc.SecurityGroup{ID: id, VPCID: ourVPC}, nil
		case "sg-x":
			return &vpc.SecurityGroup{ID: id, VPCID: "r010-other"}, nil
		case "sg-gone":
			return nil, notFound()
		}
		return nil, transient()
	}
	c := newChecker(m)
	ctx := context.Background()
	if err := c.SecurityGroupsInVPC(ctx, "spec.securityGroupIDs", nil); err != nil {
		t.Errorf("no groups refused: %v", err)
	}
	if err := c.SecurityGroupsInVPC(ctx, "spec.securityGroupIDs", []string{"sg-ok"}); err != nil {
		t.Errorf("own group refused: %v", err)
	}
	wantRefused(t, c.SecurityGroupsInVPC(ctx, "spec.securityGroupIDs", []string{"sg-ok", "sg-x"}),
		`spec.securityGroupIDs[1]: security group "sg-x" is not in this cluster's VPC`)
	wantRefused(t, c.SecurityGroupsInVPC(ctx, "spec.securityGroupIDs", []string{"sg-gone"}),
		`spec.securityGroupIDs[0]: security group "sg-gone" does not exist`)
	wantTransient(t, c.SecurityGroupsInVPC(ctx, "spec.securityGroupIDs", []string{"sg-500"}))
}

func TestACLInVPC(t *testing.T) {
	m := vpc.NewMockClient()
	m.GetNetworkACLFn = func(_ context.Context, id string) (*vpc.NetworkACL, error) {
		switch id {
		case "acl-ok":
			return &vpc.NetworkACL{ID: id, VPCID: ourVPC}, nil
		case "acl-x":
			return &vpc.NetworkACL{ID: id, VPCID: "r010-other"}, nil
		case "acl-gone":
			return nil, notFound()
		}
		return nil, transient()
	}
	c := newChecker(m)
	ctx := context.Background()
	if err := c.ACLInVPC(ctx, "spec.aclID", "acl-ok"); err != nil {
		t.Errorf("own ACL refused: %v", err)
	}
	wantRefused(t, c.ACLInVPC(ctx, "spec.aclID", "acl-x"), `spec.aclID: network ACL "acl-x" is not in this cluster's VPC`)
	wantRefused(t, c.ACLInVPC(ctx, "spec.aclID", "acl-gone"), `spec.aclID: network ACL "acl-gone" does not exist`)
	wantTransient(t, c.ACLInVPC(ctx, "spec.aclID", "acl-500"))
}

func TestVNIInVPC(t *testing.T) {
	m := vpc.NewMockClient()
	m.GetVNIFn = func(_ context.Context, id string) (*vpc.VNI, error) {
		switch id {
		case "vni-ok":
			return &vpc.VNI{ID: id, SubnetID: "sn-ours"}, nil
		case "vni-x":
			return &vpc.VNI{ID: id, SubnetID: "sn-other"}, nil
		case "vni-nosubnet":
			return &vpc.VNI{ID: id}, nil
		case "vni-gone":
			return nil, notFound()
		}
		return nil, transient()
	}
	m.GetSubnetFn = func(_ context.Context, id string) (*vpc.Subnet, error) {
		if id == "sn-ours" {
			return &vpc.Subnet{ID: id, VPCID: ourVPC, Zone: ourZone}, nil
		}
		return &vpc.Subnet{ID: id, VPCID: "r010-other", Zone: ourZone}, nil
	}
	c := newChecker(m)
	ctx := context.Background()
	if err := c.VNIInVPC(ctx, "spec.vniID", "vni-ok"); err != nil {
		t.Errorf("own VNI refused: %v", err)
	}
	wantRefused(t, c.VNIInVPC(ctx, "spec.vniID", "vni-x"), `spec.vniID: network interface "vni-x" is not in this cluster's VPC`)
	wantRefused(t, c.VNIInVPC(ctx, "spec.vniID", "vni-nosubnet"), `spec.vniID: network interface "vni-nosubnet" is not in this cluster's VPC`)
	wantRefused(t, c.VNIInVPC(ctx, "spec.vniID", "vni-gone"), `spec.vniID: network interface "vni-gone" does not exist`)
	wantTransient(t, c.VNIInVPC(ctx, "spec.vniID", "vni-500"))
}

func node(name string, labels map[string]string) *corev1.Node {
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels}}
}

func TestWorkerInCluster_NodeName(t *testing.T) {
	c := newChecker(vpc.NewMockClient(), node("10.0.0.5", nil))
	if err := c.WorkerInCluster(context.Background(), "spec.workerID", "10.0.0.5"); err != nil {
		t.Errorf("node name refused: %v", err)
	}
}

func TestWorkerInCluster_WorkerIDLabel(t *testing.T) {
	c := newChecker(vpc.NewMockClient(), node("10.0.0.5", map[string]string{WorkerIDLabel: "kube-abc-w1"}))
	if WorkerIDLabel != "ibm-cloud.kubernetes.io/worker-id" {
		t.Errorf("WorkerIDLabel = %q", WorkerIDLabel)
	}
	if err := c.WorkerInCluster(context.Background(), "spec.workerID", "kube-abc-w1"); err != nil {
		t.Errorf("worker-ID label refused: %v", err)
	}
}

func TestWorkerInCluster_Unknown(t *testing.T) {
	c := newChecker(vpc.NewMockClient(), node("10.0.0.5", map[string]string{WorkerIDLabel: "kube-abc-w1"}))
	wantRefused(t, c.WorkerInCluster(context.Background(), "spec.workerID", "kube-other-w9"),
		`spec.workerID: "kube-other-w9" is not a node in this cluster`)
}

func TestWrap(t *testing.T) {
	if Wrap("spec.aclID", nil) != nil {
		t.Error("Wrap(nil) must be nil")
	}
	refused := &RefusedError{Field: "spec.aclID", Reason: "x"}
	if Wrap("spec.aclID", refused) != error(refused) {
		t.Error("Wrap must return a refusal unchanged")
	}
	got := Wrap("spec.aclID", transient())
	if got.Error() != "could not check spec.aclID: VPC API: 500 Internal Server Error" || IsRefused(got) {
		t.Errorf("Wrap(transient) = %v", got)
	}
}
