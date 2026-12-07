package site

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func vst(name, state, mode, applied string, epoch, appliedEpoch int64) *v1alpha1.VPCSite {
	return &v1alpha1.VPCSite{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       v1alpha1.VPCSiteSpec{Name: name, State: state, StandbyMode: mode, Epoch: epoch},
		Status:     v1alpha1.VPCSiteStatus{State: applied, Epoch: appliedEpoch},
	}
}

func reader(t *testing.T, objs ...client.Object) client.Reader {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
}

func TestHold(t *testing.T) {
	cases := []struct {
		name string
		objs []client.Object
		want Hold
	}{
		{"TestHold_NoSiteIsLive", nil, Hold{}},
		{"TestHold_OtherSiteNameIsLive", []client.Object{vst("prod", "Standby", "", "Standby", 1, 1)}, Hold{}},
		{"TestHold_StandbyWarm", []client.Object{vst("dr", "Standby", "", "Standby", 1, 1)},
			Hold{Held: true, Mode: "Warm", Reason: "site dr is Standby (Warm)"}},
		{"TestHold_StandbyPilotLight", []client.Object{vst("dr", "Standby", "PilotLight", "Standby", 1, 1)},
			Hold{Held: true, Mode: "PilotLight", Reason: "site dr is Standby (PilotLight)"}},
		{"TestHold_ActiveNotYetApplied", []client.Object{vst("dr", "Active", "", "Standby", 2, 1)},
			Hold{Held: true, Mode: "Warm", Reason: "site dr is becoming Active"}},
		{"TestHold_ActiveEpochBumpStaysLive", []client.Object{vst("dr", "Active", "", "Active", 4, 3)}, Hold{}},
		{"TestHold_ActiveApplied", []client.Object{vst("dr", "Active", "", "Active", 2, 2)}, Hold{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := For(context.Background(), reader(t, c.objs...), "dr")
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestHold_EmptySiteNameIsLive(t *testing.T) {
	got, err := For(context.Background(), reader(t, vst("dr", "Standby", "", "Standby", 1, 1)), "")
	if err != nil || got != (Hold{}) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestHold_ListErrorReturned(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	cl := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return errors.New("boom")
		},
	}).Build()
	if _, err := For(context.Background(), cl, "dr"); err == nil {
		t.Fatal("want the list error")
	}
}

// Minor 6: two VPCSites that name the same site are an error, not a guess.
func TestHold_DuplicateSiteNameIsAnError(t *testing.T) {
	a := vst("dr", "Active", "", "Active", 1, 1)
	b := vst("dr", "Standby", "", "Standby", 1, 1)
	b.Name = "dr-copy"
	if _, err := For(context.Background(), reader(t, a, b), "dr"); err == nil {
		t.Fatal("want an error for two VPCSites named dr")
	}
}
