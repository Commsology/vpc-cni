package cudn

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

// makePredicateCUDN builds a minimal CUDN with a given generation and annotations
// for exercising the watch predicate.
func makePredicateCUDN(generation int64, annots map[string]string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(cudnGVK)
	u.SetName("layer2-net1")
	u.SetGeneration(generation)
	if annots != nil {
		u.SetAnnotations(annots)
	}
	return u
}

// The CUDN watch must ignore status-only churn (OVN rewrites .status many times
// per second on a misconfigured primary UDN; without a predicate our reconciler
// hot-loops on those events). It must still fire on spec (generation) changes and
// on annotation changes (the LocalNet flow is annotation-driven).
func TestCUDNEventPredicate(t *testing.T) {
	pred := cudnEventPredicate()

	tests := []struct {
		name     string
		old, new *unstructured.Unstructured
		want     bool
	}{
		{
			name: "status-only change (same generation + annotations) is ignored",
			old:  makePredicateCUDN(2, map[string]string{"vpc.rovs.ibm.com/vlan-id": "100"}),
			new:  makePredicateCUDN(2, map[string]string{"vpc.rovs.ibm.com/vlan-id": "100"}),
			want: false,
		},
		{
			name: "generation (spec) change is reconciled",
			old:  makePredicateCUDN(2, map[string]string{"vpc.rovs.ibm.com/vlan-id": "100"}),
			new:  makePredicateCUDN(3, map[string]string{"vpc.rovs.ibm.com/vlan-id": "100"}),
			want: true,
		},
		{
			name: "annotation change is reconciled",
			old:  makePredicateCUDN(2, map[string]string{"vpc.rovs.ibm.com/vlan-id": "100"}),
			new:  makePredicateCUDN(2, map[string]string{"vpc.rovs.ibm.com/vlan-id": "200"}),
			want: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := pred.Update(event.UpdateEvent{ObjectOld: tc.old, ObjectNew: tc.new})
			if got != tc.want {
				t.Errorf("predicate.Update() = %v, want %v", got, tc.want)
			}
		})
	}
}
