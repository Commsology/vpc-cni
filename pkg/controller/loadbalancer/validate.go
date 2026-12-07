package loadbalancer

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/idcheck"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
)

// errSubnetPending says the network's VPC subnet is not made yet.
var errSubnetPending = errors.New("pending")

// placementSubnet returns the VPC subnet that hosts the load balancer: the
// one named, or the subnet of the named network. The network must select the
// load balancer's namespace.
func (r *Reconciler) placementSubnet(ctx context.Context, lb *v1alpha1.VPCLoadBalancer) (string, error) {
	p := lb.Spec.Placement
	if p.SubnetID != "" {
		return p.SubnetID, r.IDs.SubnetInVPCZone(ctx, "placement.subnetID", p.SubnetID)
	}
	labels, err := r.namespaceLabels(ctx, lb.Namespace)
	if err != nil {
		return "", err
	}
	cudn := &unstructured.Unstructured{}
	cudn.SetGroupVersionKind(cudnGVK)
	if err := r.Get(ctx, client.ObjectKey{Name: p.Network}, cudn); err != nil && !apierrors.IsNotFound(err) {
		return "", err
	} else if err != nil || !firewall.SelectsNamespace(cudn, labels) {
		return "", &idcheck.RefusedError{Field: "placement.network",
			Reason: fmt.Sprintf("network %s is not available in namespace %s", p.Network, lb.Namespace)}
	}
	id := cudn.GetAnnotations()[annotations.SubnetID]
	if id == "" {
		return "", errSubnetPending
	}
	return id, r.IDs.SubnetInVPCZone(ctx, "placement.network", id)
}

// namespaceLabels reads a namespace's labels. The list is unstructured, so
// the manager's client reads it live and needs no watch.
func (r *Reconciler) namespaceLabels(ctx context.Context, ns string) (map[string]string, error) {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(schema.GroupVersionKind{Version: "v1", Kind: "NamespaceList"})
	if err := r.List(ctx, l); err != nil {
		return nil, err
	}
	for _, n := range l.Items {
		if n.GetName() == ns {
			return n.GetLabels(), nil
		}
	}
	return nil, nil
}

// checkReferences refuses IDs and addresses that belong to someone else:
// security groups outside the operator's VPC, a static member outside the
// VPC's subnets or on another namespace's VM, and a certificate from a
// Secrets Manager instance the admin has not allowed.
func (r *Reconciler) checkReferences(ctx context.Context, lb *v1alpha1.VPCLoadBalancer, vms []v1alpha1.VPCVirtualMachine) error {
	if err := r.IDs.SecurityGroupsInVPC(ctx, "securityGroupIDs", lb.Spec.SecurityGroupIDs); err != nil {
		return err
	}
	if err := r.checkStaticMembers(ctx, lb, vms); err != nil {
		return err
	}
	for i, l := range lb.Spec.Listeners {
		if l.TLS == nil || l.TLS.SecretsManagerCRN == "" {
			continue
		}
		if !r.certificateAllowed(l.TLS.SecretsManagerCRN) {
			return &idcheck.RefusedError{Field: fmt.Sprintf("listeners[%d].tls.secretsManagerCRN", i),
				Reason: "the Secrets Manager instance of this certificate is not on the admin's allow-list (loadBalancer.allowedSecretsManagerInstances)"}
		}
	}
	return nil
}

// checkStaticMembers allows a static member only in the subnet of a network
// this namespace may use, or in a range the admin allows, and never on
// another namespace's VM. Anything else in the VPC, such as the cluster's
// worker nodes, could otherwise be put behind a public load balancer.
func (r *Reconciler) checkStaticMembers(ctx context.Context, lb *v1alpha1.VPCLoadBalancer, vms []v1alpha1.VPCVirtualMachine) error {
	foreign := map[string]bool{}
	for _, vm := range vms {
		if vm.Namespace == lb.Namespace {
			continue
		}
		for _, n := range vm.Status.Networks {
			if n.IP != "" {
				foreign[n.IP] = true
			}
		}
	}
	var allowed []netip.Prefix
	read := false
	for i, p := range lb.Spec.Pools {
		for j, s := range p.Members.Static {
			field := fmt.Sprintf("pools[%d].members.static[%d].address", i, j)
			if foreign[s.Address] {
				return &idcheck.RefusedError{Field: field, Reason: s.Address + " belongs to a VM in another namespace"}
			}
			if !read {
				var err error
				if allowed, err = r.staticRanges(ctx, lb.Namespace); err != nil {
					return err
				}
				read = true
			}
			addr, err := netip.ParseAddr(s.Address)
			if err != nil || !slices.ContainsFunc(allowed, func(p netip.Prefix) bool { return p.Contains(addr) }) {
				return &idcheck.RefusedError{Field: field,
					Reason: s.Address + " is not in a network this namespace may use, nor in a range the admin allows (loadBalancer.staticMemberCIDRs)"}
			}
		}
	}
	return nil
}

// staticRanges are the admin's ranges and the VPC subnets of the CUDNs that
// select ns.
func (r *Reconciler) staticRanges(ctx context.Context, ns string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, c := range r.StaticMemberCIDRs {
		if p, err := netip.ParsePrefix(c); err == nil {
			out = append(out, p.Masked())
		}
	}
	labels, err := r.namespaceLabels(ctx, ns)
	if err != nil {
		return nil, err
	}
	cudns := &unstructured.UnstructuredList{}
	cudns.SetGroupVersionKind(cudnGVK.GroupVersion().WithKind("ClusterUserDefinedNetworkList"))
	if err := r.List(ctx, cudns); err != nil && !meta.IsNoMatchError(err) {
		return nil, err
	}
	for i := range cudns.Items {
		c := &cudns.Items[i]
		id := c.GetAnnotations()[annotations.SubnetID]
		if id == "" || !firewall.SelectsNamespace(c, labels) {
			continue
		}
		sn, err := r.VPC.GetSubnet(ctx, id)
		if err != nil {
			return nil, err
		}
		if p, err := netip.ParsePrefix(sn.CIDR); err == nil && sn.VPCID == r.VPCID {
			out = append(out, p)
		}
	}
	return out, nil
}

// certificateAllowed says whether the certificate's Secrets Manager instance
// is on the allow-list.
func (r *Reconciler) certificateAllowed(certCRN string) bool {
	instance, ok := crnInstance(certCRN)
	if !ok {
		return false
	}
	for _, a := range r.AllowedSecretsManagerInstances {
		if allowed, ok := crnInstance(a); ok && allowed == instance {
			return true
		}
	}
	return false
}

// crnInstance cuts a Secrets Manager CRN to its instance. A CRN is
// crn:v1:<cloud>:<type>:<service>:<region>:<account>:<instance>:<resource
// type>:<resource>; the instance is the first eight fields.
func crnInstance(crn string) (string, bool) {
	parts := strings.Split(crn, ":")
	if len(parts) < 8 || parts[0] != "crn" || parts[4] != "secrets-manager" || parts[7] == "" {
		return "", false
	}
	return strings.Join(parts[:8], ":"), true
}
