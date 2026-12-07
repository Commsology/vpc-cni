package udn

import (
	"context"
	"strings"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/finalizers"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

var udnGVK = schema.GroupVersionKind{
	Group:   "k8s.ovn.org",
	Version: "v1",
	Kind:    "UserDefinedNetwork",
}

// Reconciler reconciles namespace-scoped UserDefinedNetwork objects.
// Layer2 UDNs are tracked with a finalizer and need no VPC resources. LocalNet
// is not expressible on a UserDefinedNetwork (see Reconcile) — it lives on CUDN.
type Reconciler struct {
	client.Client
	Scheme    *runtime.Scheme
	VPC       vpc.Client
	ClusterID string
	VPCID     string
	Zone      string
	// PublicGatewayID is the operator-level default public gateway attached to new
	// LocalNet subnets (VPC_PUBLIC_GATEWAY_ID) when the UDN sets no public-gateway-id.
	PublicGatewayID string
	NNCPConfig      network.NNCPConfig
	// Mode selects the cluster model. In ROVS mode the VLAN is a field on the
	// ROVS network attachment rather than a standalone VPC resource, so the VPC
	// VLAN-attachment API is not used at all.
	Mode     rovs.ClusterMode
	Recorder record.EventRecorder
}

// Reconcile handles UDN create/update/delete events.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	logger.Info("Reconciling UDN", "namespace", req.Namespace, "name", req.Name)

	udn := &unstructured.Unstructured{}
	udn.SetGroupVersionKind(udnGVK)
	if err := r.Get(ctx, req.NamespacedName, udn); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// UDN stores topology at spec.topology with values "Layer2", "Layer3"
	topology, _, _ := unstructured.NestedString(udn.Object, "spec", "topology")
	normalizedTopology := strings.ToLower(topology)

	// Only Layer2 is reachable here. OVN rejects `topology: Localnet` on a
	// UserDefinedNetwork — the field does not exist on the namespaced CRD, only
	// on ClusterUserDefinedNetwork — so a LocalNet UDN cannot be created in the
	// first place and the branch that handled one was dead code. LocalNet lives
	// in the CUDN reconciler.
	if !udn.GetDeletionTimestamp().IsZero() {
		if normalizedTopology == "layer2" {
			return r.reconcileDeleteLayer2(ctx, udn)
		}
		return ctrl.Result{}, nil
	}

	if normalizedTopology == "layer2" {
		return r.reconcileLayer2(ctx, udn)
	}
	logger.Info("skipping UDN with unsupported topology", "topology", topology)
	return ctrl.Result{}, nil
}

// reconcileLayer2 handles a Layer2 UDN. It has no VPC resources, so it
// gets no finalizer: on a shared cluster most Layer2 networks belong to other
// teams, and a finalizer of ours would block their deletion whenever this
// operator is not running. Earlier versions added one; remove it.
func (r *Reconciler) reconcileLayer2(ctx context.Context, udn client.Object) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	logger.Info("Layer2 UDN — no VPC resources needed", "namespace", udn.GetNamespace(), "name", udn.GetName())

	if err := finalizers.EnsureRemoved(ctx, r.Client, udn, finalizers.UDNCleanup); err != nil {
		return ctrl.Result{}, err
	}

	return ctrl.Result{}, nil
}

// reconcileDeleteLayer2 handles Layer2 UDN deletion: just remove finalizer.
func (r *Reconciler) reconcileDeleteLayer2(ctx context.Context, udn client.Object) (ctrl.Result, error) {
	if err := finalizers.EnsureRemoved(ctx, r.Client, udn, finalizers.UDNCleanup); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// SetupWithManager registers the UDN reconciler with the controller manager.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.Recorder = mgr.GetEventRecorderFor("udn-controller")
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(udnGVK)
	return ctrl.NewControllerManagedBy(mgr).
		For(u).
		Complete(r)
}
