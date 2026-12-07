package tenant

import (
	"context"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func ovnObject(kind string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(schema.GroupVersionKind{Group: "k8s.ovn.org", Version: "v1", Kind: kind})
	return u
}

// OwnUDNLookup returns the Admitter.OwnUDN lookup. A network is a tenant's own
// when a UserDefinedNetwork of that name exists in the namespace and no
// cluster-wide network has the same name. Both make a network attachment of the
// same name, so a clash would let a tenant claim a cluster-wide network by
// creating a UDN that shares its name.
func OwnUDNLookup(r client.Reader) func(ctx context.Context, namespace, name string) (bool, error) {
	return func(ctx context.Context, namespace, name string) (bool, error) {
		if err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, ovnObject("UserDefinedNetwork")); err != nil {
			return false, client.IgnoreNotFound(err)
		}
		err := r.Get(ctx, client.ObjectKey{Name: name}, ovnObject("ClusterUserDefinedNetwork"))
		if err == nil {
			return false, nil
		}
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, err
	}
}
