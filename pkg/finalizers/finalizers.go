package finalizers

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	// CUDNCleanup is added to CUDNs to ensure VPC subnet and VLAN attachments
	// are deleted before the CUDN object is removed.
	CUDNCleanup = "vpc.rovs.ibm.com/cudn-cleanup"

	// UDNCleanup is added to UserDefinedNetworks to ensure VPC subnet and
	// VLAN attachments are deleted before the UDN object is removed.
	UDNCleanup = "vpc.rovs.ibm.com/udn-cleanup"

	// GatewayCleanup is added to VPCGateways to ensure VNI, VPC routes,
	// floating IP, transit CUDN, and router pod are cleaned up on deletion.
	GatewayCleanup = "vpc.rovs.ibm.com/gateway-cleanup"

	// RouterCleanup is added to VPCRouters to ensure router pod and
	// ConfigMaps are cleaned up on deletion.
	RouterCleanup = "vpc.rovs.ibm.com/router-cleanup"

	// NetworkGatewayCleanup is added to VPCNetworkGateways to ensure VNI,
	// floating IP, VPC routes, and router pod are cleaned up on deletion.
	NetworkGatewayCleanup = "vpc.rovs.ibm.com/networkgateway-cleanup"

	// SiteVPNCleanup is added to VPCSiteVPNs to ensure routes, connections and
	// the VPN gateway the operator made are removed on deletion.
	SiteVPNCleanup = "vpc.rovs.ibm.com/sitevpn-cleanup"

	// LoadBalancerCleanup is added to VPCLoadBalancers so the VPC load
	// balancer the operator made is deleted before the object goes.
	LoadBalancerCleanup = "vpc.rovs.ibm.com/load-balancer"
)

// Add adds the given finalizer to the object if not already present.
// Returns true if the finalizer was added (object needs update).
func Add(obj metav1.Object, finalizer string) bool {
	return controllerutil.AddFinalizer(obj.(client.Object), finalizer)
}

// Remove removes the given finalizer from the object.
// Returns true if the finalizer was removed (object needs update).
func Remove(obj metav1.Object, finalizer string) bool {
	return controllerutil.RemoveFinalizer(obj.(client.Object), finalizer)
}

// Has checks if the object has the given finalizer.
func Has(obj metav1.Object, finalizer string) bool {
	return controllerutil.ContainsFinalizer(obj.(client.Object), finalizer)
}

// EnsureAdded adds the finalizer and persists the update if it was added.
func EnsureAdded(ctx context.Context, c client.Client, obj client.Object, finalizer string) error {
	if controllerutil.AddFinalizer(obj, finalizer) {
		return c.Update(ctx, obj)
	}
	return nil
}

// EnsureRemoved removes the finalizer and persists the update if it was removed.
func EnsureRemoved(ctx context.Context, c client.Client, obj client.Object, finalizer string) error {
	if controllerutil.RemoveFinalizer(obj, finalizer) {
		return c.Update(ctx, obj)
	}
	return nil
}
