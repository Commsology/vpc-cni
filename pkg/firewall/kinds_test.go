package firewall

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func ovnNetwork(kind, name string, spec map[string]interface{}) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]interface{}{"spec": spec}}
	u.SetGroupVersionKind(schema.GroupVersionKind{Group: "k8s.ovn.org", Version: "v1", Kind: kind})
	u.SetName(name)
	return u
}

func TestLoadNetworkKinds_ReadsCUDNsAndUDNs(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(runtime.NewScheme()).WithObjects(
		ovnNetwork("ClusterUserDefinedNetwork", "lan", map[string]interface{}{"network": map[string]interface{}{"topology": "Localnet"}}),
		ovnNetwork("ClusterUserDefinedNetwork", "flat", map[string]interface{}{"network": map[string]interface{}{"topology": "Layer2"}}),
		ovnNetwork("UserDefinedNetwork", "mine", map[string]interface{}{"topology": "Layer3"}),
	).Build()
	got, err := LoadNetworkKinds(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	want := NetworkKinds{"lan": "LocalNet", "flat": "Layer2", "mine": "Layer3"}
	for n, k := range want {
		if got[n] != k {
			t.Errorf("kind of %s = %q, want %q", n, got[n], k)
		}
	}
}

func TestLoadNetworkKinds_KindNotServedGivesAnEmptyMap(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(runtime.NewScheme()).WithInterceptorFuncs(interceptor.Funcs{
		List: func(_ context.Context, _ client.WithWatch, _ client.ObjectList, _ ...client.ListOption) error {
			return &meta.NoKindMatchError{}
		},
	}).Build()
	got, err := LoadNetworkKinds(context.Background(), c)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("got %v, %v; want an empty map and no error", got, err)
	}
}

func TestLoadNetworkKinds_OtherErrorIsReturned(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(runtime.NewScheme()).WithInterceptorFuncs(interceptor.Funcs{
		List: func(_ context.Context, _ client.WithWatch, _ client.ObjectList, _ ...client.ListOption) error {
			return context.DeadlineExceeded
		},
	}).Build()
	if _, err := LoadNetworkKinds(context.Background(), c); err == nil {
		t.Fatal("a failed list must be an error, not a guess")
	}
}
