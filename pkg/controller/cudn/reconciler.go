package cudn

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/finalizers"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

var cudnGVK = schema.GroupVersionKind{
	Group:   "k8s.ovn.org",
	Version: "v1",
	Kind:    "ClusterUserDefinedNetwork",
}

// Reconciler reconciles ClusterUserDefinedNetwork objects.
// maxSubnetDeleteAttempts bounds teardown requeues (see network.MaxSubnetDeleteAttempts).
const maxSubnetDeleteAttempts = network.MaxSubnetDeleteAttempts

// LocalNet CUDNs get VPC subnet + VLAN attachments; Layer2 CUDNs are tracked with no VPC resources.
type Reconciler struct {
	client.Client
	Scheme    *runtime.Scheme
	VPC       vpc.Client
	ClusterID string
	VPCID     string
	Zone      string
	// PublicGatewayID is the operator-level default public gateway attached to new
	// LocalNet subnets (VPC_PUBLIC_GATEWAY_ID) when the CUDN sets no public-gateway-id.
	PublicGatewayID string
	NNCPConfig      network.NNCPConfig
	// Mode selects the cluster model. In ROVS mode the VLAN is a field on the
	// ROVS network attachment rather than a standalone VPC resource, so the VPC
	// VLAN-attachment API is not used at all.
	Mode     rovs.ClusterMode
	Recorder record.EventRecorder
}

// Reconcile handles CUDN create/update/delete events.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	logger.Info("Reconciling CUDN", "name", req.Name)

	// Fetch the ClusterUserDefinedNetwork via unstructured (avoids OVN type import)
	cudn := &unstructured.Unstructured{}
	cudn.SetGroupVersionKind(cudnGVK)
	if err := r.Get(ctx, req.NamespacedName, cudn); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// OVN stores topology at spec.network.topology with values "Localnet", "Layer2", "Layer3"
	topology, _, _ := unstructured.NestedString(cudn.Object, "spec", "network", "topology")
	normalizedTopology := strings.ToLower(topology)

	// Handle deletion
	if !cudn.GetDeletionTimestamp().IsZero() {
		switch normalizedTopology {
		case "localnet":
			return r.reconcileDeleteLocalNet(ctx, cudn)
		case "layer2":
			return r.reconcileDeleteLayer2(ctx, cudn)
		default:
			return ctrl.Result{}, nil
		}
	}

	// Handle create/update based on topology
	switch normalizedTopology {
	case "localnet":
		return r.reconcileLocalNet(ctx, cudn)
	case "layer2":
		return r.reconcileLayer2(ctx, cudn)
	default:
		// Unknown topology — skip
		logger.Info("skipping CUDN with unknown topology", "topology", topology)
		return ctrl.Result{}, nil
	}
}

// reconcileLocalNet handles LocalNet CUDN creation: validate annotations, create VPC subnet, create VLAN attachments.
func (r *Reconciler) reconcileLocalNet(ctx context.Context, cudn client.Object) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	annots := cudn.GetAnnotations()
	if annots == nil {
		annots = map[string]string{}
	}

	// Only manage LocalNet CUDNs that opt into VPC provisioning via our
	// annotations. On shared/multi-tenant clusters most LocalNet CUDNs belong to
	// other tenants and carry none of our annotations — skip them silently rather
	// than error-and-requeue on every reconcile.
	if !annotations.HasAny(annots) {
		logger.V(1).Info("Skipping LocalNet CUDN without VPC annotations", "name", cudn.GetName())
		return ctrl.Result{}, nil
	}

	// Validate required annotations for LocalNet.
	// In adopt mode (existing-subnet-id set) only vlan-id is required;
	// CIDR/SG/ACL are derived from the adopted subnet.
	required := annotations.RequiredLocalNetAnnotations
	if strings.TrimSpace(annots[annotations.ExistingSubnetID]) != "" {
		required = []string{annotations.VLANID}
	}
	for _, key := range required {
		if annots[key] == "" {
			// Opted in (has some of our annotations) but incomplete. Don't return
			// an error — that drives exponential-backoff requeue churn. Record a
			// warning event and stop; the annotation-change watch predicate
			// re-triggers reconcile once the missing annotation is added.
			logger.Error(nil, "LocalNet CUDN missing required annotation; waiting for it to be set", "annotation", key, "name", cudn.GetName())
			r.event(cudn, "Warning", "MissingAnnotation", "missing required annotation %s", key)
			return ctrl.Result{}, nil
		}
	}

	// A network made for a tenant must stay inside the tenant's limits. Nothing
	// is made in the VPC for one that does not; it is looked at again when the
	// network or a Tenant changes.
	if why, err := r.tenantRefusal(ctx, cudn); err != nil {
		return ctrl.Result{}, err
	} else if why != "" {
		logger.Info("tenant network refused", "name", cudn.GetName(), "reason", why)
		r.event(cudn, "Warning", "TenantRefused", "%s", why)
		return ctrl.Result{RequeueAfter: time.Minute}, nil
	}

	// Add finalizer
	if err := finalizers.EnsureAdded(ctx, r.Client, cudn, finalizers.CUDNCleanup); err != nil {
		return ctrl.Result{}, err
	}

	// Create VPC subnet
	if _, err := network.EnsureVPCSubnet(ctx, r.Client, r.VPC, cudn, r.ClusterID, "cudn", r.VPCID, r.Zone, r.PublicGatewayID); err != nil {
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	// Create VLAN attachments on all bare metal nodes. ROVS workers live in
	// IBM's account, so their providerID yields the cluster ID rather than a VPC
	// bare metal server ID and every VPC VLAN-attachment call would fail with
	// "bare metal server with the specified ID cannot be found". The VLAN is
	// carried by the ROVS network attachment instead (see the VNI reconciler).
	if r.Mode != rovs.ModeROVS {
		if err := network.EnsureVLANAttachments(ctx, r.Client, r.VPC, cudn, r.ClusterID, "cudn", r.VPCID); err != nil {
			return ctrl.Result{}, err
		}
	}

	// Create NNCP for OVN bridge-mapping
	physicalNetworkName := network.ExtractPhysicalNetworkName(cudn.(*unstructured.Unstructured))
	if err := network.EnsureNNCP(ctx, r.Client, cudn, physicalNetworkName, r.NNCPConfig); err != nil {
		logger.Error(err, "Failed to create NNCP for bridge-mapping")
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	return ctrl.Result{}, nil
}

// reconcileLayer2 handles a Layer2 CUDN. It has no VPC resources, so it
// gets no finalizer: on a shared cluster most Layer2 networks belong to other
// teams, and a finalizer of ours would block their deletion whenever this
// operator is not running. Earlier versions added one; remove it.
func (r *Reconciler) reconcileLayer2(ctx context.Context, cudn client.Object) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	logger.Info("Layer2 CUDN — no VPC resources needed", "name", cudn.GetName())

	if err := finalizers.EnsureRemoved(ctx, r.Client, cudn, finalizers.CUDNCleanup); err != nil {
		return ctrl.Result{}, err
	}

	return ctrl.Result{}, nil
}

// reconcileDeleteLocalNet handles LocalNet CUDN deletion: delete VLAN attachments, delete VPC subnet, remove finalizer.
// Only resources this operator created are deleted: a VLAN attachment or subnet
// whose name is not the one the operator generates for this network is left,
// with an event. The VPC subnet is only deleted if no external resources (e.g.
// VSIs created via IBM Cloud UI/CLI) are using it.
func (r *Reconciler) reconcileDeleteLocalNet(ctx context.Context, cudn client.Object) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	annots := cudn.GetAnnotations()

	// VLAN attachments don't depend on subnet emptiness. ROVS mode never
	// created any (see reconcileLocalNet).
	if r.Mode != rovs.ModeROVS {
		left, err := network.DeleteVLANAttachments(ctx, r.Client, r.VPC, cudn, r.VPCID, r.ClusterID)
		if err != nil {
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		for _, a := range left {
			r.event(cudn, "Normal", "VLANAttachmentLeft",
				"Left VLAN attachment `%s` on bare metal server `%s`: this operator did not create it.", a.Name, a.BMServerID)
		}
	}

	// An adopted subnet was made by someone else (T10d): never read or delete it.
	if subnetID := annots[annotations.SubnetID]; subnetID != "" && annots[annotations.SubnetAdopted] != "true" {
		subnet, owned, err := network.OwnedNetworkSubnet(ctx, r.VPC, r.ClusterID, cudn)
		switch {
		case err != nil:
			logger.Error(err, "Failed to read subnet before delete", "subnetID", subnetID)
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		case subnet == nil:
			logger.Info("VPC subnet already deleted", "subnetID", subnetID)
		case !owned:
			logger.Info("Leaving subnet this operator did not create", "subnetID", subnetID, "name", subnet.Name)
			r.event(cudn, "Normal", "SubnetLeft", "Left subnet `%s`: this operator did not create it.", subnet.Name)
		default:
			if res, done := r.deleteOwnedSubnet(ctx, cudn, subnetID); !done {
				return res, nil
			}
		}
	}

	// Delete NNCP (non-fatal)
	network.DeleteNNCP(ctx, r.Client, cudn)

	// Remove finalizer — let the K8s object be deleted regardless
	if err := finalizers.EnsureRemoved(ctx, r.Client, cudn, finalizers.CUDNCleanup); err != nil {
		return ctrl.Result{}, err
	}

	return ctrl.Result{}, nil
}

// deleteOwnedSubnet deletes the operator's subnet once it has no active
// reserved IPs. If the network's own VM VNIs are still releasing at teardown,
// it requeues (keeping the finalizer) rather than orphaning the subnet; it
// gives up only after maxSubnetDeleteAttempts so a genuinely external holder
// can't wedge the CUDN in Terminating forever. done is false when the caller
// must return res and keep the finalizer.
func (r *Reconciler) deleteOwnedSubnet(ctx context.Context, cudn client.Object, subnetID string) (res ctrl.Result, done bool) {
	logger := log.FromContext(ctx)
	annots := cudn.GetAnnotations()
	hasVNIs, count, err := network.SubnetHasActiveVNIs(ctx, r.VPC, subnetID)
	if err != nil {
		logger.Error(err, "Failed to check for active VNIs on subnet", "subnetID", subnetID)
		return ctrl.Result{RequeueAfter: 30 * time.Second}, false
	}
	attempts, _ := strconv.Atoi(annots[annotations.SubnetDeleteAttempts])
	switch network.DecideSubnetTeardown(hasVNIs, attempts, maxSubnetDeleteAttempts) {
	case network.SubnetDelete:
		if err := network.DeleteVPCSubnet(ctx, r.VPC, cudn); err != nil {
			return ctrl.Result{RequeueAfter: 30 * time.Second}, false
		}
	case network.SubnetRequeue:
		annots[annotations.SubnetDeleteAttempts] = strconv.Itoa(attempts + 1)
		cudn.SetAnnotations(annots)
		if err := r.Update(ctx, cudn); err != nil {
			logger.Error(err, "Failed to record subnet-delete attempt", "subnetID", subnetID)
		}
		logger.Info("VPC subnet still has active reserved IP(s); requeueing before removing finalizer",
			"subnetID", subnetID, "count", count, "attempt", attempts+1, "maxAttempts", maxSubnetDeleteAttempts)
		return ctrl.Result{RequeueAfter: 15 * time.Second}, false
	case network.SubnetGiveUp:
		msg := fmt.Sprintf("VPC subnet %s still has %d active reserved IP(s) after %d attempts — preserved "+
			"for manual cleanup. Delete external resources and the subnet in the IBM Cloud console.", subnetID, count, maxSubnetDeleteAttempts)
		logger.Info(msg, "cudn", cudn.GetName())
		r.event(cudn, "Warning", "SubnetInUse", msg)
	}
	return ctrl.Result{}, true
}

// event emits a K8s event if the recorder is available.
func (r *Reconciler) event(obj runtime.Object, eventType, reason, messageFmt string, args ...interface{}) {
	if r.Recorder != nil {
		r.Recorder.Eventf(obj, eventType, reason, messageFmt, args...)
	}
}

// reconcileDeleteLayer2 handles Layer2 CUDN deletion: just remove finalizer.
func (r *Reconciler) reconcileDeleteLayer2(ctx context.Context, cudn client.Object) (ctrl.Result, error) {
	if err := finalizers.EnsureRemoved(ctx, r.Client, cudn, finalizers.CUDNCleanup); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// SetupWithManager registers the CUDN reconciler with the controller manager.
// Uses unstructured watch to avoid importing OVN-Kubernetes types.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.Recorder = mgr.GetEventRecorderFor("cudn-controller")
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(cudnGVK)
	return ctrl.NewControllerManagedBy(mgr).
		For(u, builder.WithPredicates(cudnEventPredicate())).
		Complete(r)
}

// cudnEventPredicate filters CUDN watch events so the controller reconciles only
// on spec (generation) or annotation changes. OVN's UDN controller rewrites a
// CUDN's .status many times per second when it is a misconfigured primary UDN;
// without this filter our reconciler hot-loops on that status churn while doing no
// work. Annotation changes must still trigger reconciles because the LocalNet flow
// is annotation-driven and annotation edits do not bump generation.
func cudnEventPredicate() predicate.Predicate {
	return predicate.Or(
		predicate.GenerationChangedPredicate{},
		predicate.AnnotationChangedPredicate{},
	)
}

// isBareMetalNode checks if a node is a bare metal worker.
// Kept as package-private for test compatibility.
func isBareMetalNode(node interface{ GetLabels() map[string]string }) bool {
	instanceType := node.GetLabels()["node.kubernetes.io/instance-type"]
	return strings.Contains(instanceType, "metal")
}

// extractBMServerID extracts the bare metal server ID from a node's provider ID.
// Kept as package-private for test compatibility.
func extractBMServerID(providerID string) string {
	return network.ExtractBMServerID(providerID)
}

// parseAttachments parses "node1:att-id-1,node2:att-id-2" into a map.
// Kept as package-private for test compatibility.
func parseAttachments(s string) map[string]string {
	return network.ParseAttachments(s)
}

// serializeAttachments converts a map to "node1:att-id-1,node2:att-id-2".
// Kept as package-private for test compatibility.
func serializeAttachments(m map[string]string) string {
	return network.SerializeAttachments(m)
}
