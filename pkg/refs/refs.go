// Package refs resolves CR-name references on the operator's CRDs to the VPC
// resource IDs the VPC API actually expects.
//
// Several specs offer a pair of fields: a *Ref naming another CR of ours, and a
// *ID holding a VPC resource id directly. The reconcilers used to fall back to
// passing the ref through verbatim, which sent a Kubernetes object name to the
// VPC API in a field that wants a VPC id. That path is unreachable from the
// operator's own callers (they always set the id as well), but the CRDs
// document the ref fields as CR names, so a hand-authored CR hits it.
package refs

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// ErrNotReady reports that the referenced CR exists but has not yet recorded
// its VPC resource id. Callers should requeue rather than fail permanently.
var ErrNotReady = errors.New("referenced resource has no VPC id yet")

// looksLikeVPCID reports whether a value is already a VPC resource id rather
// than a CR name. VPC ids for regional resources carry a "<region-prefix>-<uuid>"
// shape, e.g. "02d7-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee" or "r010-...".
//
// The operator's own callers put a resolved id into the ref field because it is
// Required with MinLength=1 and they have no CR to name (network/helpers.go,
// vpcvm/reconciler.go). Recognising that shape keeps them working without a
// pointless API lookup that would fail.
func looksLikeVPCID(v string) bool {
	prefix, rest, found := strings.Cut(v, "-")
	if !found || len(prefix) < 3 || len(prefix) > 5 {
		return false
	}
	// A UUID has four dashes; the id's own separator brings the tail to that.
	return strings.Count(rest, "-") == 4
}

// ResolveSubnetID returns the VPC subnet id for a VPCSubnet CR name. A value
// that is already a VPC id is returned unchanged.
func ResolveSubnetID(ctx context.Context, c client.Client, namespace, ref string) (string, error) {
	if ref == "" {
		return "", fmt.Errorf("subnet reference is empty")
	}
	if looksLikeVPCID(ref) {
		return ref, nil
	}

	var subnet v1alpha1.VPCSubnet
	key := client.ObjectKey{Namespace: namespace, Name: ref}
	if err := c.Get(ctx, key, &subnet); err != nil {
		return "", fmt.Errorf("resolving subnetRef %q in namespace %q: %w", ref, namespace, err)
	}
	if subnet.Status.SubnetID == "" {
		return "", fmt.Errorf("VPCSubnet %q: %w", ref, ErrNotReady)
	}
	return subnet.Status.SubnetID, nil
}

// ResolveVNIID returns the VPC VNI id for a VirtualNetworkInterface CR name. A
// value that is already a VPC id is returned unchanged.
func ResolveVNIID(ctx context.Context, c client.Client, namespace, ref string) (string, error) {
	if ref == "" {
		return "", fmt.Errorf("VNI reference is empty")
	}
	if looksLikeVPCID(ref) {
		return ref, nil
	}

	var vni v1alpha1.VirtualNetworkInterface
	key := client.ObjectKey{Namespace: namespace, Name: ref}
	if err := c.Get(ctx, key, &vni); err != nil {
		return "", fmt.Errorf("resolving vniRef %q in namespace %q: %w", ref, namespace, err)
	}
	if vni.Status.VNIID == "" {
		return "", fmt.Errorf("VirtualNetworkInterface %q: %w", ref, ErrNotReady)
	}
	return vni.Status.VNIID, nil
}
