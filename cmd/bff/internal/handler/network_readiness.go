package handler

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

var readinessVPCSubnetGVR = schema.GroupVersionResource{Group: "vpc.rovs.ibm.com", Version: "v1alpha1", Resource: "vpcsubnets"}
var readinessVLANAttachmentGVR = schema.GroupVersionResource{Group: "vpc.rovs.ibm.com", Version: "v1alpha1", Resource: "vlanattachments"}

// NetworkReadinessResolver computes readiness for LocalNet networks from the
// CUDN's own vpc.rovs.ibm.com/* annotations (subnet-id, subnet-status,
// vlan-attachments) — the source of truth the operator records directly on the
// CUDN. CUDN-managed subnets are created via the VPC API (no VPCSubnet CR), and
// the VLANAttachment CR can lag or be removed by other controllers, so the
// annotations are the reliable signal. The expected bare-metal node count is
// still derived from VLANAttachment CRs across the cluster.
type NetworkReadinessResolver struct {
	dynamicClient dynamic.Interface
}

// NewNetworkReadinessResolver creates a new resolver.
func NewNetworkReadinessResolver(dynamicClient dynamic.Interface) *NetworkReadinessResolver {
	return &NetworkReadinessResolver{dynamicClient: dynamicClient}
}

// Resolve computes readiness for a slice of networks, returning a map keyed by network name.
func (r *NetworkReadinessResolver) Resolve(ctx context.Context, networks []model.NetworkDefinition) map[string]*model.NetworkReadiness {
	result := make(map[string]*model.NetworkReadiness)

	hasLocalNet := false
	for _, n := range networks {
		if n.Topology == "LocalNet" && n.Management != ManagementNotManaged {
			hasLocalNet = true
			break
		}
	}
	if !hasLocalNet {
		return result
	}

	bmNodeCount := r.bareMetalNodeCount(ctx)

	for _, net := range networks {
		if net.Topology != "LocalNet" || net.Management == ManagementNotManaged {
			continue
		}

		components := []model.NetworkComponentStatus{}
		allCoreReady := true

		// 1. VPC Subnet — from the CUDN's annotations. CUDN-managed subnets are
		// created via the VPC API and recorded as vpc.rovs.ibm.com/subnet-id;
		// there is no VPCSubnet CR to inspect.
		hasSubnet := net.SubnetID != ""
		subnetReady := hasSubnet
		subnetMsg := ""
		// A failed subnet-create is recorded by the operator as
		// subnet-status=error and/or a non-empty subnet-error message.
		subnetErrored := net.SubnetStatus == "error" || net.SubnetError != ""
		if subnetErrored {
			subnetReady = false
			subnetMsg = net.SubnetError
			if subnetMsg == "" {
				subnetMsg = "Subnet provisioning error"
			}
		} else if !hasSubnet {
			subnetMsg = "VPC subnet not yet created"
		} else if net.SubnetStatus != "" && net.SubnetStatus != "available" {
			subnetReady = false
			subnetMsg = "Subnet status: " + net.SubnetStatus
		}
		if !subnetReady {
			allCoreReady = false
		}
		components = append(components, model.NetworkComponentStatus{
			Type: "subnet", Ready: subnetReady, Expected: 1, Actual: boolToInt(subnetReady),
			Message: subnetMsg,
		})

		// 2. VLAN Attachments — counted from the CUDN's vlan-attachments
		// annotation (node:attachmentID pairs the operator records per BM node).
		if !hasSubnet {
			if bmNodeCount > 0 {
				allCoreReady = false
				components = append(components, model.NetworkComponentStatus{
					Type: "vlanAttachments", Ready: false, Expected: bmNodeCount, Actual: 0,
					Message: "Waiting for VPC subnet",
				})
			} else {
				components = append(components, model.NetworkComponentStatus{
					Type: "vlanAttachments", Ready: true, Expected: 0, Actual: 0,
				})
			}
		} else {
			actual := len(parseAttachmentNodes(net.VLANAttachments))
			if bmNodeCount == 0 {
				components = append(components, model.NetworkComponentStatus{
					Type: "vlanAttachments", Ready: true, Expected: 0, Actual: actual,
				})
			} else {
				ready := actual >= bmNodeCount
				msg := ""
				if !ready {
					msg = fmt.Sprintf("%d/%d synced", actual, bmNodeCount)
					allCoreReady = false
				}
				components = append(components, model.NetworkComponentStatus{
					Type: "vlanAttachments", Ready: ready, Expected: bmNodeCount, Actual: actual,
					Message: msg,
				})
			}
		}

		state := "provisioning"
		if subnetErrored {
			state = "error"
		} else if allCoreReady {
			state = "ready"
		}

		result[net.Name] = &model.NetworkReadiness{
			Ready:      allCoreReady,
			State:      state,
			Components: components,
		}
	}

	return result
}

// ResolveOne computes readiness for a single network definition.
func (r *NetworkReadinessResolver) ResolveOne(ctx context.Context, network model.NetworkDefinition) *model.NetworkReadiness {
	m := r.Resolve(ctx, []model.NetworkDefinition{network})
	return m[network.Name]
}

// bareMetalNodeCount returns the number of distinct nodes that have any
// VLANAttachment CR — used as the expected per-network attachment count.
func (r *NetworkReadinessResolver) bareMetalNodeCount(ctx context.Context) int {
	if r.dynamicClient == nil {
		return 0
	}
	attachments, err := r.dynamicClient.Resource(readinessVLANAttachmentGVR).Namespace("").List(ctx, metav1.ListOptions{})
	if err != nil {
		slog.WarnContext(ctx, "failed to list VLANAttachments for readiness node count", "error", err)
		return 0
	}
	bmNodeSet := map[string]bool{}
	for i := range attachments.Items {
		nodeName, _, _ := unstructured.NestedString(attachments.Items[i].Object, "spec", "nodeName")
		if nodeName != "" {
			bmNodeSet[nodeName] = true
		}
	}
	return len(bmNodeSet)
}

// parseAttachmentNodes returns the node names from a serialized vlan-attachments
// annotation ("node1:attachmentID,node2:attachmentID").
func parseAttachmentNodes(s string) []string {
	var nodes []string
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		kv := strings.SplitN(part, ":", 2)
		if len(kv) == 2 && kv[0] != "" {
			nodes = append(nodes, kv[0])
		}
	}
	return nodes
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
