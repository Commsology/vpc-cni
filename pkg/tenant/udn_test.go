package tenant

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func ovn(kind, ns, name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(schema.GroupVersionKind{Group: "k8s.ovn.org", Version: "v1", Kind: kind})
	u.SetNamespace(ns)
	u.SetName(name)
	return u
}

func TestOwnUDNLookup(t *testing.T) {
	for _, c := range []struct {
		name string
		objs []client.Object
		want bool
	}{
		{"UDN exists", []client.Object{ovn("UserDefinedNetwork", "x", "n")}, true},
		{"no UDN", nil, false},
		{"UDN in another namespace", []client.Object{ovn("UserDefinedNetwork", "y", "n")}, false},
		{"UDN shares its name with a cluster-wide network", []client.Object{ovn("UserDefinedNetwork", "x", "n"), ovn("ClusterUserDefinedNetwork", "", "n")}, false},
	} {
		r := fake.NewClientBuilder().WithScheme(runtime.NewScheme()).WithObjects(c.objs...).Build()
		got, err := OwnUDNLookup(r)(context.Background(), "x", "n")
		if err != nil || got != c.want {
			t.Errorf("%s: got %v, %v; want %v", c.name, got, err, c.want)
		}
	}
}
