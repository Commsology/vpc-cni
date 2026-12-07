package networkgateway

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/idcheck"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

var (
	nadGVK  = schema.GroupVersionKind{Group: "k8s.cni.cncf.io", Version: "v1", Kind: "NetworkAttachmentDefinition"}
	cudnGVK = schema.GroupVersionKind{Group: "k8s.ovn.org", Version: "v1", Kind: "ClusterUserDefinedNetwork"}
	udnGVK  = schema.GroupVersionKind{Group: "k8s.ovn.org", Version: "v1", Kind: "UserDefinedNetwork"}
)

// checkReferences refuses a gateway that names something another team owns:
// a security group outside this cluster's VPC, a network not available in the
// gateway's own namespace, or a public address range or floating IP that is
// not tagged for this cluster. It returns a *idcheck.RefusedError for a
// refusal and any other error when an answer could not be read. It is a no-op
// when no checker is configured.
func (r *Reconciler) checkReferences(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	if r.IDs == nil {
		return nil
	}
	uplink := vng.Spec.Uplink
	if uplink != nil {
		if err := r.IDs.SecurityGroupsInVPC(ctx, "spec.uplink.securityGroupIDs", uplink.SecurityGroupIDs); err != nil {
			return err
		}
		if uplink.Namespace != "" && uplink.Namespace != vng.Namespace {
			return notAvailable(uplink.Network, vng.Namespace)
		}
		if err := networkServes(ctx, r.Client, vng.Namespace, uplink.Network, ""); err != nil {
			return err
		}
	}
	for _, n := range vng.Spec.Networks {
		if err := r.checkNetwork(ctx, vng.Namespace, n); err != nil {
			return err
		}
	}
	if uplink == nil {
		return nil
	}
	if par := uplink.PublicAddressRange; par != nil && par.ID != "" {
		if err := r.checkPAR(ctx, par.ID); err != nil {
			return err
		}
	}
	if fip := uplink.FloatingIP; fip != nil && fip.ID != "" {
		if err := r.checkFloatingIP(ctx, fip.ID); err != nil {
			return err
		}
	}
	return nil
}

// checkNetwork requires a network to be usable from ns. Whatever its kind, it
// may not name another namespace: the router pod attaches from the namespace
// the spec names.
func (r *Reconciler) checkNetwork(ctx context.Context, ns string, n v1alpha1.NetworkAttachment) error {
	if n.Namespace != "" && n.Namespace != ns {
		return notAvailable(n.Name, ns)
	}
	return networkServes(ctx, r.Client, ns, n.Name, n.Kind)
}

// networkServes requires the network attachment name in ns, through which the
// router pod attaches, to be controlled by a real network that serves ns: a
// UDN of that name in ns, or a CUDN of that name whose namespace selector
// picks ns. The owner's UID must be the network's. A team can make an
// attachment, and write a kind in the spec, with any name; neither proves
// anything alone. kind "" takes the kind from the attachment's owner.
func networkServes(ctx context.Context, c client.Reader, ns, name, kind string) error {
	nad := &unstructured.Unstructured{}
	nad.SetGroupVersionKind(nadGVK)
	if err := c.Get(ctx, client.ObjectKey{Name: name, Namespace: ns}, nad); err != nil {
		if errors.IsNotFound(err) {
			return notAvailable(name, ns)
		}
		return fmt.Errorf("get network attachment %s/%s: %w", ns, name, err)
	}
	var owner *metav1.OwnerReference
	for _, o := range nad.GetOwnerReferences() {
		if o.Controller != nil && *o.Controller {
			owner = &o
		}
	}
	if owner == nil || owner.Name != name || (kind != "" && owner.Kind != kind) {
		return notAvailable(name, ns)
	}
	net := &unstructured.Unstructured{}
	var key client.ObjectKey
	switch owner.Kind {
	case "UserDefinedNetwork":
		net.SetGroupVersionKind(udnGVK)
		key = client.ObjectKey{Namespace: ns, Name: name}
	case "ClusterUserDefinedNetwork":
		net.SetGroupVersionKind(cudnGVK)
		key = client.ObjectKey{Name: name}
	default:
		return notAvailable(name, ns)
	}
	if err := c.Get(ctx, key, net); err != nil {
		if errors.IsNotFound(err) {
			return notAvailable(name, ns)
		}
		return fmt.Errorf("get network %s: %w", name, err)
	}
	if net.GetUID() != owner.UID {
		return notAvailable(name, ns)
	}
	if owner.Kind == "UserDefinedNetwork" {
		return nil
	}
	labels, err := namespaceLabels(ctx, c, ns)
	if err != nil {
		return err
	}
	if !firewall.SelectsNamespace(net, labels) {
		return notAvailable(name, ns)
	}
	return nil
}

// namespaceLabels reads a namespace's labels. The list is unstructured, so
// the manager's client reads it live and needs no watch.
func namespaceLabels(ctx context.Context, c client.Reader, ns string) (map[string]string, error) {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(schema.GroupVersionKind{Version: "v1", Kind: "NamespaceList"})
	if err := c.List(ctx, l); err != nil {
		return nil, fmt.Errorf("list namespaces: %w", err)
	}
	for _, n := range l.Items {
		if n.GetName() == ns {
			return n.GetLabels(), nil
		}
	}
	return nil, nil
}

func (r *Reconciler) checkPAR(ctx context.Context, id string) error {
	par, err := r.VPC.GetPublicAddressRange(ctx, id)
	if err != nil {
		return missingOr("spec.uplink.publicAddressRange.id", "public address range", id, err)
	}
	if par.VPCID != r.VPCID || par.Zone != r.Zone {
		return &idcheck.RefusedError{Reason: fmt.Sprintf("Public address range `%s` is not in this cluster's VPC and zone.", id)}
	}
	tagged, err := r.hasClusterTag(ctx, "public address range", id, par.CRN)
	if err != nil {
		return err
	}
	if !tagged {
		return &idcheck.RefusedError{Reason: fmt.Sprintf(
			"Public address range `%s` is not tagged for this cluster. To use it, tag it `%s`.", id, vpc.ClusterTag(r.ClusterID))}
	}
	return nil
}

func (r *Reconciler) checkFloatingIP(ctx context.Context, id string) error {
	fip, err := r.VPC.GetFloatingIP(ctx, id)
	if err != nil {
		return missingOr("spec.uplink.floatingIP.id", "floating IP", id, err)
	}
	if fip.Zone != r.Zone {
		return &idcheck.RefusedError{Reason: fmt.Sprintf("Floating IP `%s` is not in this cluster's zone.", id)}
	}
	tagged, err := r.hasClusterTag(ctx, "floating IP", id, fip.CRN)
	if err != nil {
		return err
	}
	if !tagged {
		return &idcheck.RefusedError{Reason: fmt.Sprintf(
			"Floating IP `%s` is not tagged for this cluster. To use it, tag it `%s`.", id, vpc.ClusterTag(r.ClusterID))}
	}
	return nil
}

func (r *Reconciler) hasClusterTag(ctx context.Context, kind, id, crn string) (bool, error) {
	tags, err := r.VPC.ListAttachedTags(ctx, crn)
	if err != nil {
		return false, fmt.Errorf("read tags of %s %s: %w", kind, id, err)
	}
	return vpc.HasClusterTag(tags, r.ClusterID), nil
}

func notAvailable(network, ns string) error {
	return &idcheck.RefusedError{
		Field:  fmt.Sprintf("network `%s`", network),
		Reason: fmt.Sprintf("this network is not available in namespace `%s`", ns),
	}
}

// missingOr turns a VPC 404 into a refusal and returns any other error as is.
func missingOr(field, kind, id string, err error) error {
	if vpc.IsNotFoundError(err) {
		return &idcheck.RefusedError{Field: field, Reason: fmt.Sprintf("%s %q does not exist", kind, id)}
	}
	return fmt.Errorf("read %s %s: %w", kind, id, err)
}
