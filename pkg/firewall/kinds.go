package firewall

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
)

// NetworkObjects are the UserDefinedNetwork and ClusterUserDefinedNetwork
// objects, read once per pass for both the network kinds and the primary
// networks of namespaces.
type NetworkObjects struct {
	UDNs, CUDNs []unstructured.Unstructured
}

// LoadNetworkObjects lists the UDNs and CUDNs. A kind the cluster does not
// serve gives an empty list: it is not an error.
func LoadNetworkObjects(ctx context.Context, c client.Reader) (NetworkObjects, error) {
	var out NetworkObjects
	for _, l := range []struct {
		kind  string
		items *[]unstructured.Unstructured
	}{{"UserDefinedNetworkList", &out.UDNs}, {"ClusterUserDefinedNetworkList", &out.CUDNs}} {
		items, err := listOptional(ctx, c, schema.GroupVersionKind{Group: "k8s.ovn.org", Version: "v1", Kind: l.kind})
		if err != nil {
			return NetworkObjects{}, err
		}
		*l.items = items
	}
	return out, nil
}

// Kinds is the kind of every network. The cluster-wide kind is read last, so
// when a UDN has the same name as a CUDN the CUDN decides, as a
// VPCVirtualMachine's network reference means a CUDN. A network missing from
// the result is treated as not LocalNet.
func (n NetworkObjects) Kinds() NetworkKinds {
	kinds := NetworkKinds{}
	for _, list := range [][]unstructured.Unstructured{n.UDNs, n.CUDNs} {
		for i := range list {
			kinds[list[i].GetName()] = KindOfTopology(network.TopologyOf(&list[i]))
		}
	}
	return kinds
}

// LoadNetworkKinds reads the kind of every network from the CUDN and UDN objects.
func LoadNetworkKinds(ctx context.Context, c client.Reader) (NetworkKinds, error) {
	n, err := LoadNetworkObjects(ctx, c)
	if err != nil {
		return nil, err
	}
	return n.Kinds(), nil
}

// LoadPrimaryInputs reads what Workloads needs to trust a primary network: the
// primary network of every namespace (from Namespaces and the given UDNs and
// CUDNs, see PrimaryNetworks) and the IPAMClaims. A kind the cluster does not
// serve adds nothing. All lists are unstructured, so the manager's client
// reads them live and needs no watch.
func LoadPrimaryInputs(ctx context.Context, c client.Reader, nets NetworkObjects) (map[string]PrimaryNetwork, []unstructured.Unstructured, error) {
	namespaces, err := listOptional(ctx, c, schema.GroupVersionKind{Version: "v1", Kind: "NamespaceList"})
	if err != nil {
		return nil, nil, err
	}
	claims, err := listOptional(ctx, c, schema.GroupVersionKind{Group: "k8s.cni.cncf.io", Version: "v1alpha1", Kind: "IPAMClaimList"})
	if err != nil {
		return nil, nil, err
	}
	return PrimaryNetworks(namespaces, nets.UDNs, nets.CUDNs), claims, nil
}

// listOptional lists one kind; a kind the cluster does not serve gives none.
func listOptional(ctx context.Context, c client.Reader, gvk schema.GroupVersionKind) ([]unstructured.Unstructured, error) {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(gvk)
	if err := c.List(ctx, l); err != nil {
		if meta.IsNoMatchError(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("list %s: %w", gvk.Kind, err)
	}
	return l.Items, nil
}
