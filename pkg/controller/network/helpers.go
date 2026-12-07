package network

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	apiv1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	operatormetrics "github.com/IBM/rovs-vpc-cni-lite/pkg/metrics"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// EnsureVPCSubnet creates a VPC subnet for the network if one doesn't already exist.
// vpcID and zone are operator-level config (from VPC_ID and VPC_ZONE env vars).
// Returns true if a new subnet was created (annotations were updated).
func EnsureVPCSubnet(ctx context.Context, k8sClient client.Client, vpcClient vpc.Client, obj client.Object, clusterID, metricsLabel, vpcID, zone, defaultPublicGatewayID string) (bool, error) {
	logger := log.FromContext(ctx)
	annots := obj.GetAnnotations()
	if annots == nil {
		annots = map[string]string{}
	}

	if subnetID := annots[annotations.SubnetID]; subnetID != "" {
		// Self-heal: if the referenced subnet was deleted out-of-band, clear the
		// stale annotation and fall through to re-provision. Only a definitive
		// not-found triggers healing; transient errors keep the short-circuit so
		// we never delete a still-valid annotation on a flaky API call.
		if sub, err := vpcClient.GetSubnet(ctx, subnetID); err != nil && isNotFoundError(err) {
			logger.Info("subnet-id annotation references a deleted subnet, clearing to re-provision", "subnetID", subnetID)
			delete(annots, annotations.SubnetID)
			delete(annots, annotations.SubnetStatus)
			delete(annots, annotations.SubnetAdopted)
			obj.SetAnnotations(annots)
			if updateErr := k8sClient.Update(ctx, obj); updateErr != nil {
				return false, updateErr
			}
			// fall through to adopt/create below
		} else {
			changed := false
			// Refresh subnet-status from the live subnet: it is otherwise only
			// written once at create/adopt time (typically "pending") and would
			// mislead consumers like the BFF topology forever.
			if err == nil && sub != nil && sub.Status != "" && annots[annotations.SubnetStatus] != sub.Status {
				annots[annotations.SubnetStatus] = sub.Status
				changed = true
			}
			// Backfill subnet-name for CUDNs created before this annotation existed
			if annots[annotations.SubnetName] == "" {
				subnetName := NetworkSubnetName(clusterID, obj.GetNamespace(), obj.GetName())
				annots[annotations.SubnetName] = subnetName
				changed = true
				logger.Info("Backfilling subnet-name annotation", "subnetName", subnetName)
			}
			if changed {
				obj.SetAnnotations(annots)
				if err := k8sClient.Update(ctx, obj); err != nil {
					logger.Error(err, "Failed to update subnet annotations")
				}
			}
			return false, nil
		}
	}

	// Explicit adopt: an admin-provided existing subnet ID means adopt read-only.
	if existingID := strings.TrimSpace(annots[annotations.ExistingSubnetID]); existingID != "" {
		sub, err := vpcClient.GetSubnet(ctx, existingID)
		if err != nil {
			annots[annotations.SubnetStatus] = "error"
			annots[annotations.SubnetError] = fmt.Sprintf("GetSubnet(%s) failed: %v", existingID, err)
			obj.SetAnnotations(annots)
			_ = k8sClient.Update(ctx, obj)
			return false, err // requeue — it may appear shortly
		}
		if sub.VPCID != vpcID || sub.Zone != zone {
			annots[annotations.SubnetStatus] = "error"
			annots[annotations.SubnetError] = fmt.Sprintf("existing subnet %s is in VPC/zone %s/%s, expected %s/%s", existingID, sub.VPCID, sub.Zone, vpcID, zone)
			obj.SetAnnotations(annots)
			_ = k8sClient.Update(ctx, obj)
			return false, nil // config error — do not hot-loop
		}
		if reqCIDR := strings.TrimSpace(annots[annotations.CIDR]); reqCIDR != "" && reqCIDR != sub.CIDR {
			annots[annotations.SubnetStatus] = "error"
			annots[annotations.SubnetError] = fmt.Sprintf("existing subnet CIDR %s does not match annotation %s", sub.CIDR, reqCIDR)
			obj.SetAnnotations(annots)
			_ = k8sClient.Update(ctx, obj)
			return false, nil
		}
		delete(annots, annotations.SubnetError)
		annots[annotations.SubnetID] = sub.ID
		annots[annotations.SubnetName] = sub.Name
		annots[annotations.SubnetStatus] = sub.Status
		annots[annotations.SubnetAdopted] = "true"
		// Persist the adopted subnet's CIDR: downstream consumers (gateway
		// uplink prefix length + default route) derive routing from it.
		annots[annotations.CIDR] = sub.CIDR
		obj.SetAnnotations(annots)
		if err := k8sClient.Update(ctx, obj); err != nil {
			return false, err
		}
		operatormetrics.ReconcileOpsTotal.WithLabelValues(metricsLabel, "adopt_subnet", "success").Inc()
		logger.Info("Adopted existing VPC subnet by ID", "subnetID", sub.ID)
		return true, nil
	}

	// Clear any previous error annotation on retry
	delete(annots, annotations.SubnetError)

	cidr := strings.TrimSpace(annots[annotations.CIDR])

	subnetName := NetworkSubnetName(clusterID, obj.GetNamespace(), obj.GetName())

	// Idempotency: check if a subnet with this name already exists (e.g. from a
	// previous CUDN that was deleted without annotation cleanup, or a re-create).
	existing, listErr := vpcClient.ListSubnets(ctx, vpcID)
	if listErr == nil {
		for i := range existing {
			if existing[i].Name == subnetName {
				// ListSubnets can return stale ghost entries after out-of-band
				// deletion; only adopt a subnet GetSubnet confirms still exists,
				// otherwise fall through and create a fresh one.
				if _, getErr := vpcClient.GetSubnet(ctx, existing[i].ID); getErr != nil {
					logger.Info("listed subnet not verifiable, not adopting (will create)", "subnetID", existing[i].ID, "name", subnetName, "err", getErr.Error())
					continue
				}
				if existing[i].CIDR != cidr {
					errMsg := fmt.Sprintf("existing VPC subnet %s (%s) has CIDR %s but annotation specifies %s",
						subnetName, existing[i].ID, existing[i].CIDR, cidr)
					logger.Error(nil, "CIDR mismatch on subnet adoption", "subnetID", existing[i].ID, "existingCIDR", existing[i].CIDR, "expectedCIDR", cidr)
					annots[annotations.SubnetStatus] = "error"
					annots[annotations.SubnetError] = errMsg
					obj.SetAnnotations(annots)
					if updateErr := k8sClient.Update(ctx, obj); updateErr != nil {
						logger.Error(updateErr, "Failed to update error annotation")
					}
					operatormetrics.ReconcileOpsTotal.WithLabelValues(metricsLabel, "adopt_subnet", "error").Inc()
					return false, fmt.Errorf("%s", errMsg)
				}
				logger.Info("Found existing VPC subnet by name, adopting", "subnetID", existing[i].ID, "name", subnetName)
				annots[annotations.SubnetID] = existing[i].ID
				annots[annotations.SubnetName] = subnetName
				annots[annotations.SubnetStatus] = existing[i].Status
				obj.SetAnnotations(annots)
				if updateErr := k8sClient.Update(ctx, obj); updateErr != nil {
					return false, updateErr
				}
				operatormetrics.ReconcileOpsTotal.WithLabelValues(metricsLabel, "adopt_subnet", "success").Inc()
				return true, nil
			}
		}
	} else {
		// Creating without knowing whether the name is taken risks a duplicate
		// the VPC API rejects; fail so the reconcile is retried.
		logger.Error(listErr, "Failed to list subnets for idempotency check")
		return false, fmt.Errorf("list subnets in VPC %s: %w", vpcID, listErr)
	}

	// Auto-adopt: a foreign subnet already holds this exact CIDR in our zone.
	if listErr == nil {
		var matches []vpc.Subnet
		for i := range existing {
			if existing[i].CIDR == cidr && existing[i].Zone == zone {
				matches = append(matches, existing[i])
			}
		}
		if len(matches) > 1 {
			msg := fmt.Sprintf("ambiguous: %d subnets share CIDR %s in zone %s", len(matches), cidr, zone)
			annots[annotations.SubnetStatus] = "error"
			annots[annotations.SubnetError] = msg
			obj.SetAnnotations(annots)
			_ = k8sClient.Update(ctx, obj)
			return false, fmt.Errorf("%s", msg)
		}
		if len(matches) == 1 {
			if _, getErr := vpcClient.GetSubnet(ctx, matches[0].ID); getErr == nil {
				delete(annots, annotations.SubnetError)
				annots[annotations.SubnetID] = matches[0].ID
				annots[annotations.SubnetName] = matches[0].Name
				annots[annotations.SubnetStatus] = matches[0].Status
				annots[annotations.SubnetAdopted] = "true"
				obj.SetAnnotations(annots)
				if err := k8sClient.Update(ctx, obj); err != nil {
					return false, err
				}
				operatormetrics.ReconcileOpsTotal.WithLabelValues(metricsLabel, "adopt_subnet", "success").Inc()
				logger.Info("Adopted existing VPC subnet by CIDR", "subnetID", matches[0].ID, "cidr", cidr)
				return true, nil
			} else {
				logger.Info("listed subnet not verifiable, not adopting (will create)", "subnetID", matches[0].ID, "cidr", cidr, "err", getErr.Error())
			}
		}
	}

	subnetOwnerKind := "cudn"
	if obj.GetNamespace() != "" {
		subnetOwnerKind = "udn"
	}
	// PublicGatewayID: per-CUDN annotation wins; otherwise fall back to the
	// operator-level default (VPC_PUBLIC_GATEWAY_ID) so LocalNet subnets get
	// outbound internet egress without every CUDN author setting the annotation.
	publicGatewayID := annots[annotations.PublicGatewayID]
	if publicGatewayID == "" {
		publicGatewayID = defaultPublicGatewayID
	}
	subnet, err := vpcClient.CreateSubnet(ctx, vpc.CreateSubnetOptions{
		Name:            subnetName,
		VPCID:           vpcID,
		Zone:            zone,
		CIDR:            cidr,
		ACLID:           annots[annotations.ACLID],
		PublicGatewayID: publicGatewayID,
		ClusterID:       clusterID,
		CUDNName:        obj.GetName(),
		OwnerKind:       subnetOwnerKind,
		OwnerName:       obj.GetName(),
	})
	if err != nil {
		logger.Error(err, "Failed to create VPC subnet")
		annots[annotations.SubnetStatus] = "error"
		annots[annotations.SubnetError] = err.Error()
		obj.SetAnnotations(annots)
		if updateErr := k8sClient.Update(ctx, obj); updateErr != nil {
			logger.Error(updateErr, "Failed to update subnet error annotation")
		}
		operatormetrics.ReconcileOpsTotal.WithLabelValues(metricsLabel, "create_subnet", "error").Inc()
		return false, err
	}
	operatormetrics.ReconcileOpsTotal.WithLabelValues(metricsLabel, "create_subnet", "success").Inc()

	delete(annots, annotations.SubnetAdopted)
	annots[annotations.SubnetID] = subnet.ID
	annots[annotations.SubnetName] = subnetName
	annots[annotations.SubnetStatus] = subnet.Status
	obj.SetAnnotations(annots)
	if err := k8sClient.Update(ctx, obj); err != nil {
		return false, err
	}
	logger.Info("Created VPC subnet", "subnetID", subnet.ID)
	return true, nil
}

// OperatorNamespace is the namespace the operator runs in (POD_NAMESPACE, set
// from the downward API). VLANAttachment CRs for the console live there.
func OperatorNamespace() string {
	if ns := os.Getenv("POD_NAMESPACE"); ns != "" {
		return ns
	}
	return "rovs-vpc-cni-lite"
}

// EnsureVLANAttachments creates VLAN attachments on all bare metal nodes for a LocalNet network.
// vpcID is operator-level config (from VPC_ID env var).
// It also creates corresponding VLANAttachment CRs in operatorNamespace so the console UI can display them.
func EnsureVLANAttachments(ctx context.Context, k8sClient client.Client, vpcClient vpc.Client, obj client.Object, clusterID, metricsLabel, vpcID string) error {
	return ensureVLANAttachments(ctx, k8sClient, vpcClient, obj, clusterID, metricsLabel, vpcID, OperatorNamespace())
}

func ensureVLANAttachments(ctx context.Context, k8sClient client.Client, vpcClient vpc.Client, obj client.Object, clusterID, metricsLabel, vpcID, operatorNamespace string) error {
	logger := log.FromContext(ctx)
	annots := obj.GetAnnotations()
	if annots == nil {
		annots = map[string]string{}
	}

	subnetID := annots[annotations.SubnetID]
	if subnetID == "" {
		return nil
	}

	nodeList := &corev1.NodeList{}
	if err := k8sClient.List(ctx, nodeList); err != nil {
		return fmt.Errorf("failed to list nodes: %w", err)
	}

	// Build a BM server name→ID lookup map from VPC API so we can resolve
	// nodes that lack a providerID (e.g. unmanaged bare metal clusters).
	bmServerMap := buildBMServerMap(ctx, vpcClient, vpcID)

	existingAttachments := ParseAttachments(annots[annotations.VLANAttachments])
	vlanID, _ := strconv.ParseInt(annots[annotations.VLANID], 10, 64)

	for i := range nodeList.Items {
		node := &nodeList.Items[i]
		if _, exists := existingAttachments[node.Name]; exists {
			continue
		}

		// Try providerID first (ROVS clusters), then VPC API hostname lookup
		bmServerID := ExtractBMServerID(node.Spec.ProviderID)
		if bmServerID == "" {
			bmServerID = resolveBMServerIDByHostname(node.Name, bmServerMap)
		}
		if bmServerID == "" {
			// Not a bare metal node or not found in VPC — skip silently unless instance-type says metal
			if IsBareMetalNode(node) {
				logger.Info("Bare metal node has no providerID and not found in VPC BM servers", "node", node.Name)
			}
			continue
		}

		// Ensure the VLAN ID is in the PCI interface's allowed VLANs list
		if err := vpcClient.EnsurePCIAllowedVLAN(ctx, bmServerID, vlanID); err != nil {
			logger.Error(err, "Failed to ensure VLAN in PCI allowed list", "node", node.Name, "vlanID", vlanID)
			operatormetrics.ReconcileOpsTotal.WithLabelValues(metricsLabel, "ensure_pci_vlan", "error").Inc()
			continue
		}

		// Idempotency: the name is unique per bare metal server, so an
		// attachment already carrying it is ours from a create whose
		// annotation write was lost. Adopt it; create only when the lookup
		// succeeded empty.
		attName := NetworkAttachmentName(clusterID, obj.GetNamespace(), obj.GetName(), vlanID)
		att, err := vpc.FindVLANAttachmentByName(ctx, vpcClient, bmServerID, attName, vlanID)
		adopted := att != nil
		if err != nil {
			err = fmt.Errorf("look up VLAN attachment %q: %w", attName, err)
		} else if !adopted {
			att, err = vpcClient.CreateVLANAttachment(ctx, vpc.CreateVLANAttachmentOptions{
				BMServerID: bmServerID,
				Name:       attName,
				VLANID:     vlanID,
				SubnetID:   subnetID,
			})
		}
		if err != nil {
			logger.Error(err, "Failed to create VLAN attachment", "node", node.Name)
			operatormetrics.ReconcileOpsTotal.WithLabelValues(metricsLabel, "create_vlan_attachment", "error").Inc()
			continue
		}
		if adopted {
			logger.Info("Adopted existing VLAN attachment", "node", node.Name, "attachmentID", att.ID, "name", attName)
		} else {
			operatormetrics.ReconcileOpsTotal.WithLabelValues(metricsLabel, "create_vlan_attachment", "success").Inc()
			logger.Info("Created VLAN attachment", "node", node.Name, "attachmentID", att.ID)
		}
		existingAttachments[node.Name] = att.ID

		// Create a VLANAttachment CR so the console UI can display it
		vlaCR := &apiv1alpha1.VLANAttachment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      fmt.Sprintf("%s-%s-vlan%d", obj.GetName(), sanitizeName(node.Name), vlanID),
				Namespace: operatorNamespace,
				Labels: map[string]string{
					"vpc.rovs.ibm.com/network": obj.GetName(),
					"vpc.rovs.ibm.com/node":    sanitizeName(node.Name),
				},
			},
			Spec: apiv1alpha1.VLANAttachmentSpec{
				BMServerID:   bmServerID,
				VLANID:       vlanID,
				SubnetRef:    obj.GetName(),
				SubnetID:     subnetID,
				AllowToFloat: true,
				NodeName:     node.Name,
			},
		}
		if createErr := k8sClient.Create(ctx, vlaCR); createErr != nil {
			logger.Error(createErr, "Failed to create VLANAttachment CR (non-fatal)", "name", vlaCR.Name)
		} else {
			// Update status
			now := metav1.NewTime(time.Now())
			vlaCR.Status = apiv1alpha1.VLANAttachmentStatus{
				SyncStatus:       "Synced",
				AttachmentID:     att.ID,
				AttachmentStatus: "attached",
				LastSyncTime:     &now,
			}
			if statusErr := k8sClient.Status().Update(ctx, vlaCR); statusErr != nil {
				logger.Error(statusErr, "Failed to update VLANAttachment CR status (non-fatal)", "name", vlaCR.Name)
			}
		}
	}

	annots[annotations.VLANAttachments] = SerializeAttachments(existingAttachments)
	obj.SetAnnotations(annots)
	if err := k8sClient.Update(ctx, obj); err != nil {
		return err
	}

	// Ensure VLANAttachment CRs exist for all tracked attachments (idempotent)
	for nodeName, attID := range existingAttachments {
		crName := fmt.Sprintf("%s-%s-vlan%d", obj.GetName(), sanitizeName(nodeName), vlanID)
		existing := &apiv1alpha1.VLANAttachment{}
		if err := k8sClient.Get(ctx, client.ObjectKey{Namespace: operatorNamespace, Name: crName}, existing); err == nil {
			continue // CR already exists
		}
		// Resolve BM server ID for this node
		bmID := ExtractBMServerID(resolveNodeProviderID(ctx, k8sClient, nodeName))
		if bmID == "" {
			bmID = resolveBMServerIDByHostname(nodeName, bmServerMap)
		}
		vlaCR := &apiv1alpha1.VLANAttachment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      crName,
				Namespace: operatorNamespace,
				Labels: map[string]string{
					"vpc.rovs.ibm.com/network": obj.GetName(),
					"vpc.rovs.ibm.com/node":    sanitizeName(nodeName),
				},
			},
			Spec: apiv1alpha1.VLANAttachmentSpec{
				BMServerID:   bmID,
				VLANID:       vlanID,
				SubnetRef:    obj.GetName(),
				SubnetID:     subnetID,
				AllowToFloat: true,
				NodeName:     nodeName,
			},
		}
		if createErr := k8sClient.Create(ctx, vlaCR); createErr != nil {
			logger.Error(createErr, "Failed to backfill VLANAttachment CR (non-fatal)", "name", crName)
			continue
		}
		now := metav1.NewTime(time.Now())
		vlaCR.Status = apiv1alpha1.VLANAttachmentStatus{
			SyncStatus:       "Synced",
			AttachmentID:     attID,
			AttachmentStatus: "attached",
			LastSyncTime:     &now,
		}
		if statusErr := k8sClient.Status().Update(ctx, vlaCR); statusErr != nil {
			logger.Error(statusErr, "Failed to update backfilled VLANAttachment CR status (non-fatal)", "name", crName)
		} else {
			logger.Info("Backfilled VLANAttachment CR", "name", crName, "attachmentID", attID)
		}
	}

	return nil
}

// SubnetHasActiveVNIs checks whether a VPC subnet has non-system reserved IPs,
// which indicates VNIs (from VMs) still exist on the subnet. The VPC API will
// reject subnet deletion if reserved IPs are present, so callers should check
// this before attempting to delete a network's VLAN attachments and subnet.
// Returns true and the count of active reserved IPs if any exist.
func SubnetHasActiveVNIs(ctx context.Context, vpcClient vpc.Client, subnetID string) (bool, int, error) {
	logger := log.FromContext(ctx)
	reservedIPs, err := vpcClient.ListSubnetReservedIPs(ctx, subnetID)
	if err != nil {
		if isNotFoundError(err) {
			logger.Info("VPC subnet not found when checking for active VNIs — treating as already deleted", "subnetID", subnetID)
			return false, 0, nil
		}
		return false, 0, fmt.Errorf("failed to list reserved IPs for subnet %s: %w", subnetID, err)
	}

	// Count non-system reserved IPs. Provider-owned IPs (gateway, broadcast)
	// are managed by VPC infrastructure and don't block subnet deletion.
	activeCount := 0
	for _, rip := range reservedIPs {
		if rip.Owner != "provider" {
			activeCount++
			logger.Info("Active reserved IP on subnet", "subnetID", subnetID, "ripID", rip.ID, "address", rip.Address, "target", rip.Target)
		}
	}
	return activeCount > 0, activeCount, nil
}

// MaxSubnetDeleteAttempts bounds how many times CUDN/UDN teardown requeues waiting
// for a subnet's active reserved IPs to clear before giving up and preserving it.
const MaxSubnetDeleteAttempts = 8

// SubnetTeardownAction is the decision for a CUDN/UDN's VPC subnet during deletion.
type SubnetTeardownAction int

const (
	// SubnetDelete: the subnet has no active reserved IPs and is safe to delete now.
	SubnetDelete SubnetTeardownAction = iota
	// SubnetRequeue: the subnet still has active reserved IPs (e.g. the network's
	// own VM VNIs are still releasing); keep the finalizer and retry so we don't
	// orphan the subnet by giving up too early.
	SubnetRequeue
	// SubnetGiveUp: retries are exhausted (a genuinely external resource holds the
	// subnet); preserve the subnet for manual cleanup and release the finalizer so
	// the CUDN is not stuck Terminating forever.
	SubnetGiveUp
)

// DecideSubnetTeardown chooses how to handle a subnet during CUDN/UDN deletion.
// It requeues while the subnet still has active reserved IPs (up to maxAttempts)
// so transient VNI releases don't leave an orphaned subnet, then gives up so a
// truly external holder can't wedge the CUDN in Terminating indefinitely.
func DecideSubnetTeardown(hasActiveVNIs bool, attempts, maxAttempts int) SubnetTeardownAction {
	if !hasActiveVNIs {
		return SubnetDelete
	}
	if attempts < maxAttempts {
		return SubnetRequeue
	}
	return SubnetGiveUp
}

// LeftAttachment is an annotated VLAN attachment that network delete left in
// place because this operator did not create it.
type LeftAttachment struct{ Name, BMServerID string }

// DeleteVLANAttachments removes the VLAN attachments tracked in the object's
// annotations that this operator created: an attachment is deleted only when
// its name is NetworkAttachmentName (or a pre-#3 legacy name) for the
// network's current VLAN ID. Any
// other annotated attachment is left and returned. A missing or non-numeric
// VLAN ID annotation leaves every attachment. An attachment no longer listed
// on its bare metal server is already gone.
// vpcID is operator-level config (from VPC_ID env var) used for BM server hostname resolution.
func DeleteVLANAttachments(ctx context.Context, k8sClient client.Client, vpcClient vpc.Client, obj client.Object, vpcID, clusterID string) ([]LeftAttachment, error) {
	logger := log.FromContext(ctx)
	annots := obj.GetAnnotations()
	if annots == nil {
		return nil, nil
	}

	attachmentsStr := annots[annotations.VLANAttachments]
	if attachmentsStr == "" {
		return nil, nil
	}

	ownNames := map[string]bool{}
	if vlanID, err := strconv.ParseInt(annots[annotations.VLANID], 10, 64); err == nil {
		ownNames[NetworkAttachmentName(clusterID, obj.GetNamespace(), obj.GetName(), vlanID)] = true
		for _, n := range legacyNetworkAttachmentNames(clusterID, obj.GetName(), vlanID) {
			ownNames[n] = true
		}
	}

	// Build BM server map for hostname fallback resolution
	bmServerMap := buildBMServerMap(ctx, vpcClient, vpcID)

	attachments := ParseAttachments(attachmentsStr)
	nodeNames := make([]string, 0, len(attachments))
	for nodeName := range attachments {
		nodeNames = append(nodeNames, nodeName)
	}
	sort.Strings(nodeNames)

	listed := map[string]map[string]vpc.VLANAttachment{}
	var left []LeftAttachment
	var unmapped []string
	for _, nodeName := range nodeNames {
		attachmentID := attachments[nodeName]
		bmServerID := resolveNodeBMServerID(ctx, k8sClient, nodeName)
		if bmServerID == "" {
			bmServerID = resolveBMServerIDByHostname(nodeName, bmServerMap)
		}
		if bmServerID == "" {
			// Skipping would let the network's delete succeed while the
			// attachment stays in the VPC, still holding the subnet.
			logger.Info("Could not resolve BM server ID for node", "node", nodeName, "attachmentID", attachmentID)
			unmapped = append(unmapped, nodeName)
			continue
		}
		onServer, ok := listed[bmServerID]
		if !ok {
			atts, err := vpcClient.ListVLANAttachments(ctx, bmServerID)
			if err != nil {
				return left, fmt.Errorf("list VLAN attachments on bare metal server %s: %w", bmServerID, err)
			}
			onServer = make(map[string]vpc.VLANAttachment, len(atts))
			for _, a := range atts {
				onServer[a.ID] = a
			}
			listed[bmServerID] = onServer
		}
		att, ok := onServer[attachmentID]
		if !ok {
			logger.Info("VLAN attachment already deleted (out-of-band)", "attachmentID", attachmentID, "node", nodeName)
			continue
		}
		if !ownNames[att.Name] {
			logger.Info("Leaving VLAN attachment this operator did not create", "attachmentID", attachmentID, "name", att.Name, "node", nodeName)
			left = append(left, LeftAttachment{Name: att.Name, BMServerID: bmServerID})
			continue
		}
		if err := vpcClient.DeleteVLANAttachment(ctx, bmServerID, attachmentID); err != nil {
			if isNotFoundError(err) {
				logger.Info("VLAN attachment already deleted (out-of-band)", "attachmentID", attachmentID, "node", nodeName)
				continue
			}
			logger.Error(err, "Failed to delete VLAN attachment", "attachmentID", attachmentID)
			return left, err
		}
		logger.Info("Deleted VLAN attachment", "node", nodeName, "attachmentID", attachmentID)
	}
	if len(unmapped) > 0 {
		return left, fmt.Errorf("cannot map nodes %s to a bare metal server; their VLAN attachments were not deleted", strings.Join(unmapped, ", "))
	}

	// Delete VLANAttachment CRs created for this network.
	// The CRs carry a finalizer (vpc.rovs.ibm.com/vlan-protection). Correct order: call Delete first
	// (which sets DeletionTimestamp, preventing reconcileNormal from re-adding the finalizer), then
	// patch away the finalizer so GC collects it immediately without waiting for the reconciler loop.
	vla := &apiv1alpha1.VLANAttachmentList{}
	if err := k8sClient.List(ctx, vla,
		client.InNamespace(OperatorNamespace()),
		client.MatchingLabels{"vpc.rovs.ibm.com/network": obj.GetName()},
	); err != nil {
		logger.Error(err, "Failed to list VLANAttachment CRs for cleanup")
	} else {
		logger.Info("Cleaning up VLANAttachment CRs", "count", len(vla.Items), "network", obj.GetName())
		for i := range vla.Items {
			item := &vla.Items[i]
			// Step 1: set DeletionTimestamp — reconcileNormal won't add the finalizer back after this
			if delErr := k8sClient.Delete(ctx, item); delErr != nil && !apierrors.IsNotFound(delErr) {
				logger.Error(delErr, "Failed to delete VLANAttachment CR", "name", item.Name)
				continue
			}
			// Step 2: patch away the finalizer so GC collects it without waiting for reconcileDelete
			if len(item.Finalizers) > 0 {
				patch := client.MergeFrom(item.DeepCopy())
				item.Finalizers = nil
				if patchErr := k8sClient.Patch(ctx, item, patch); patchErr != nil && !apierrors.IsNotFound(patchErr) {
					logger.Error(patchErr, "Failed to remove finalizer from VLANAttachment CR", "name", item.Name)
				}
			}
			logger.Info("Deleted VLANAttachment CR", "name", item.Name)
		}
	}
	return left, nil
}

// DeleteVPCSubnet removes the VPC subnet tracked in the object's annotations.
// Already-deleted subnets (404) are tolerated — this handles out-of-band deletion via IBM Cloud console.
func DeleteVPCSubnet(ctx context.Context, vpcClient vpc.Client, obj client.Object) error {
	logger := log.FromContext(ctx)
	annots := obj.GetAnnotations()
	if annots == nil {
		return nil
	}

	subnetID := annots[annotations.SubnetID]
	if subnetID == "" {
		return nil
	}

	if err := vpcClient.DeleteSubnet(ctx, subnetID); err != nil {
		if isNotFoundError(err) {
			logger.Info("VPC subnet already deleted (out-of-band)", "subnetID", subnetID)
			return nil
		}
		logger.Error(err, "Failed to delete VPC subnet", "subnetID", subnetID)
		return err
	}
	logger.Info("Deleted VPC subnet", "subnetID", subnetID)
	return nil
}

// isNotFoundError checks if a VPC API error indicates the resource was not found.
func isNotFoundError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "not found")
}

// resolveNodeBMServerID looks up a node by name and extracts its BM server ID.
func resolveNodeBMServerID(ctx context.Context, k8sClient client.Client, nodeName string) string {
	node := &corev1.Node{}
	if err := k8sClient.Get(ctx, client.ObjectKey{Name: nodeName}, node); err != nil {
		return ""
	}
	return ExtractBMServerID(node.Spec.ProviderID)
}

// resolveNodeProviderID looks up a node by name and returns its provider ID.
func resolveNodeProviderID(ctx context.Context, k8sClient client.Client, nodeName string) string {
	node := &corev1.Node{}
	if err := k8sClient.Get(ctx, client.ObjectKey{Name: nodeName}, node); err != nil {
		return ""
	}
	return node.Spec.ProviderID
}

// IsBareMetalNode checks if a node is a bare metal worker.
func IsBareMetalNode(node *corev1.Node) bool {
	instanceType := node.Labels["node.kubernetes.io/instance-type"]
	return strings.Contains(instanceType, "metal")
}

// ExtractBMServerID extracts the bare metal server ID from a node's provider ID.
// Expected format: "ibm://<account>/<region>/<zone>/<server-id>"
func ExtractBMServerID(providerID string) string {
	if providerID == "" {
		return ""
	}
	trimmed := strings.TrimPrefix(providerID, "ibm://")
	parts := strings.Split(trimmed, "/")
	if len(parts) < 4 {
		return ""
	}
	return parts[3]
}

// ParseAttachments parses "node1:att-id-1,node2:att-id-2" into a map.
func ParseAttachments(s string) map[string]string {
	result := map[string]string{}
	if s == "" {
		return result
	}
	for _, entry := range strings.Split(s, ",") {
		parts := strings.SplitN(entry, ":", 2)
		if len(parts) == 2 {
			result[strings.TrimSpace(parts[0])] = strings.TrimSpace(parts[1])
		}
	}
	return result
}

// SerializeAttachments converts a map to "node1:att-id-1,node2:att-id-2".
func SerializeAttachments(m map[string]string) string {
	var entries []string
	for node, attID := range m {
		entries = append(entries, fmt.Sprintf("%s:%s", node, attID))
	}
	return strings.Join(entries, ",")
}

// sanitizeName converts a string to a valid K8s resource name component
// by replacing dots with dashes and truncating to 63 chars.
func sanitizeName(s string) string {
	s = strings.ReplaceAll(s, ".", "-")
	if len(s) > 63 {
		s = s[:63]
	}
	return strings.TrimRight(s, "-")
}

// buildBMServerMap calls the VPC API to list bare metal servers and returns a
// map of server name → server ID. This allows resolving nodes that lack a
// providerID (unmanaged bare metal clusters).
func buildBMServerMap(ctx context.Context, vpcClient vpc.Client, vpcID string) map[string]string {
	logger := log.FromContext(ctx)
	if vpcID == "" {
		return nil
	}
	servers, err := vpcClient.ListBareMetalServers(ctx, vpcID)
	if err != nil {
		logger.Error(err, "Failed to list VPC bare metal servers for hostname resolution")
		return nil
	}
	m := make(map[string]string, len(servers))
	for _, s := range servers {
		m[s.Name] = s.ID
	}
	logger.Info("Built BM server map from VPC API", "count", len(m))
	return m
}

// NetworkSubnetName is the VPC subnet name for a CUDN (namespace "") or UDN.
func NetworkSubnetName(clusterID, namespace, name string) string {
	kind := "cudn-subnet"
	if namespace != "" {
		kind = "udn-subnet"
	}
	return VPCName(clusterID, kind, namespace, name)
}

// legacyCUDNSubnetName is the CUDN subnet name the operator built before #3
// (a6b860f) renamed it to NetworkSubnetName. EnsureVPCSubnet never renames a
// subnet, so subnets created before #3 still carry it; delete treats it as
// ours. The pre-#3 UDN name (rovs-<cluster>-<ns>-<name>) is not accepted: it
// collides across namespaces (a + b-c vs a-b + c).
func legacyCUDNSubnetName(clusterID, name string) string {
	return TruncateVPCName(fmt.Sprintf("rovs-%s-%s", clusterID, name))
}

// OwnedNetworkSubnet reads the subnet the object's subnet-id annotation names
// and reports whether this operator created it: its name is the one
// NetworkSubnetName generates for this cluster and network. A subnet that no
// longer exists returns nil, false, nil.
func OwnedNetworkSubnet(ctx context.Context, c vpc.Client, clusterID string, obj client.Object) (*vpc.Subnet, bool, error) {
	subnetID := obj.GetAnnotations()[annotations.SubnetID]
	if subnetID == "" {
		return nil, false, nil
	}
	subnet, err := c.GetSubnet(ctx, subnetID)
	if err != nil {
		if vpc.IsNotFoundError(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("get subnet %s: %w", subnetID, err)
	}
	if subnet == nil {
		return nil, false, nil
	}
	owned := subnet.Name == NetworkSubnetName(clusterID, obj.GetNamespace(), obj.GetName()) ||
		(obj.GetNamespace() == "" && subnet.Name == legacyCUDNSubnetName(clusterID, obj.GetName()))
	return subnet, owned, nil
}

// NetworkAttachmentName is the VPC VLAN attachment name for a CUDN (namespace
// "") or UDN on one VLAN. It is unique per bare metal server.
func NetworkAttachmentName(clusterID, namespace, name string, vlanID int64) string {
	kind := "cudn-vla"
	if namespace != "" {
		kind = "udn-vla"
	}
	return VPCName(clusterID, kind, namespace, fmt.Sprintf("%s/vlan%d", name, vlanID))
}

// legacyNetworkAttachmentNames are the VLAN attachment names the operator
// built before #3 (a6b860f) renamed them to NetworkAttachmentName: the network
// path used rovs-<cluster>-<name>-vlan<N>, and the node reconciler used
// rovs-<name>-vlan<N>. Attachments are never renamed, so delete treats both as ours.
func legacyNetworkAttachmentNames(clusterID, name string, vlanID int64) []string {
	return []string{
		TruncateVPCName(fmt.Sprintf("rovs-%s-%s-vlan%d", clusterID, name, vlanID)),
		fmt.Sprintf("rovs-%s-vlan%d", name, vlanID),
	}
}

// TruncateVPCName truncates a VPC resource name to the 63-character API limit.
// If the name fits, it is returned as-is. Otherwise, the first 55 characters are
// kept followed by a dash and a 7-character SHA-256 hash of the full name to
// ensure uniqueness.
func TruncateVPCName(name string) string {
	const maxLen = 63
	if len(name) <= maxLen {
		return name
	}
	hash := sha256.Sum256([]byte(name))
	suffix := hex.EncodeToString(hash[:])[:7]
	return name[:55] + "-" + suffix
}

// PickBMServer returns the BM server ID of any bare metal node in the cluster.
// Since allow_to_float: true is set on VLAN attachments, it doesn't matter which
// BM server is chosen. Tries providerID first, then falls back to VPC API
// hostname resolution for unmanaged clusters.
func PickBMServer(ctx context.Context, k8sClient client.Client, vpcClient vpc.Client, vpcID string) (string, error) {
	nodeList := &corev1.NodeList{}
	if err := k8sClient.List(ctx, nodeList); err != nil {
		return "", fmt.Errorf("failed to list nodes: %w", err)
	}

	// Try providerID first (ROVS clusters)
	for i := range nodeList.Items {
		bmServerID := ExtractBMServerID(nodeList.Items[i].Spec.ProviderID)
		if bmServerID != "" {
			return bmServerID, nil
		}
	}

	// Fallback: resolve via VPC API hostname lookup (unmanaged BM clusters)
	bmServerMap := buildBMServerMap(ctx, vpcClient, vpcID)
	for i := range nodeList.Items {
		bmServerID := resolveBMServerIDByHostname(nodeList.Items[i].Name, bmServerMap)
		if bmServerID != "" {
			return bmServerID, nil
		}
	}

	return "", fmt.Errorf("no bare metal server found in cluster")
}

// ResolvedNetwork describes a CUDN or UDN referenced by a VPCVirtualMachine network attachment.
type ResolvedNetwork struct {
	Topology string // "LocalNet" | "Layer2"
	SubnetID string // LocalNet only
	VLANID   int64  // LocalNet only
	VPCID    string // LocalNet only
	CIDR     string // LocalNet only (for cloud-init prefix + gateway)
	IPAMMode string // Layer2: "Enabled" | "Disabled"
}

// NewCUDNAnnotationResolver returns a resolver that reads a cluster-scoped
// ClusterUserDefinedNetwork or a namespaced UserDefinedNetwork and reports its
// topology. LocalNet networks additionally require the subnet/vlan annotations;
// Layer2 networks do not.
func NewCUDNAnnotationResolver(c client.Client) func(ctx context.Context, ref, namespace string) (ResolvedNetwork, error) {
	return func(ctx context.Context, ref, namespace string) (ResolvedNetwork, error) {
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(schema.GroupVersionKind{Group: "k8s.ovn.org", Version: "v1", Kind: "ClusterUserDefinedNetwork"})
		err := c.Get(ctx, client.ObjectKey{Name: ref}, obj)
		udn := false
		if apierrors.IsNotFound(err) {
			obj.SetGroupVersionKind(schema.GroupVersionKind{Group: "k8s.ovn.org", Version: "v1", Kind: "UserDefinedNetwork"})
			err = c.Get(ctx, client.ObjectKey{Name: ref, Namespace: namespace}, obj)
			udn = true
		}
		if err != nil {
			return ResolvedNetwork{}, fmt.Errorf("network %q not found: %w", ref, err)
		}

		// CUDN: spec.network.<topology>; UDN: spec.<topology>
		base := []string{"spec", "network"}
		if udn {
			base = []string{"spec"}
		}
		rawTopo, _, _ := unstructured.NestedString(obj.Object, append(base, "topology")...)
		lc := strings.ToLower(rawTopo)
		out := ResolvedNetwork{Topology: rawTopo}
		if strings.EqualFold(rawTopo, "localnet") {
			out.Topology = "LocalNet"
			annots := obj.GetAnnotations()
			out.SubnetID = annots[annotations.SubnetID]
			out.VPCID = annots[annotations.VPCID]
			out.CIDR = annots[annotations.CIDR]
			if out.SubnetID == "" {
				return ResolvedNetwork{}, fmt.Errorf("CUDN %q missing annotation %s", ref, annotations.SubnetID)
			}
			vlanStr := annots[annotations.VLANID]
			if vlanStr == "" {
				return ResolvedNetwork{}, fmt.Errorf("CUDN %q missing annotation %s", ref, annotations.VLANID)
			}
			v, perr := strconv.ParseInt(vlanStr, 10, 64)
			if perr != nil {
				return ResolvedNetwork{}, fmt.Errorf("CUDN %q annotation %s invalid: %w", ref, annotations.VLANID, perr)
			}
			out.VLANID = v
			return out, nil
		}
		// Layer2 (or Layer3): no VPC requirements; capture IPAM mode.
		out.IPAMMode, _, _ = unstructured.NestedString(obj.Object, append(append([]string{}, base...), lc, "ipam", "mode")...)
		return out, nil
	}
}

// resolveBMServerIDByHostname matches a K8s node name against the VPC BM server
// name map. It tries exact match first, then matches the hostname prefix (the
// part before the first dot) against the BM server name.
func resolveBMServerIDByHostname(nodeName string, bmServerMap map[string]string) string {
	if bmServerMap == nil {
		return ""
	}
	// Exact match
	if id, ok := bmServerMap[nodeName]; ok {
		return id
	}
	// Hostname prefix match: "sno1-host1.sno1.demo1.cloud" → "sno1-host1"
	hostname := nodeName
	if idx := strings.IndexByte(nodeName, '.'); idx > 0 {
		hostname = nodeName[:idx]
	}
	if id, ok := bmServerMap[hostname]; ok {
		return id
	}
	return ""
}

// TopologyOf returns the lower-cased topology of a CUDN or UDN. OVN stores it
// at spec.network.topology on a ClusterUserDefinedNetwork and at spec.topology
// on a UserDefinedNetwork; the value's case differs between releases.
func TopologyOf(obj *unstructured.Unstructured) string {
	topology, _, _ := unstructured.NestedString(obj.Object, "spec", "network", "topology")
	if topology == "" {
		topology, _, _ = unstructured.NestedString(obj.Object, "spec", "topology")
	}
	return strings.ToLower(topology)
}
