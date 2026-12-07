package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	authzv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	k8stesting "k8s.io/client-go/testing"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func siteObject(name, spec, state string, epoch int64) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1",
		"kind":       "VPCSite",
		"metadata":   map[string]interface{}{"name": name},
		"spec":       map[string]interface{}{"name": spec, "state": state, "epoch": epoch},
	}}
}

func sitesRig(t *testing.T, k8s kubernetes.Interface, objs ...*unstructured.Unstructured) (*http.ServeMux, *fakeDynamic) {
	t.Helper()
	dyn := newFakeDynClient()
	for _, o := range objs {
		if _, err := dyn.Resource(vpcSiteGVR).Create(context.Background(), o, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	SetupRoutesWithClusterInfo(t.Context(), mux, vpc.NewMockClient(), k8s, dyn, ClusterInfo{Mode: "unmanaged", VPCID: testVPC})
	return mux, dyn
}

func allowAll() kubernetes.Interface {
	cs, _ := k8sAllowing(func(authzv1.ResourceAttributes) bool { return true })
	return cs
}

func storedSite(t *testing.T, dyn *fakeDynamic, name string) (string, int64) {
	t.Helper()
	o, err := dyn.Resource(vpcSiteGVR).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	state, _, _ := unstructured.NestedString(o.Object, "spec", "state")
	epoch, _, _ := unstructured.NestedInt64(o.Object, "spec", "epoch")
	return state, epoch
}

func TestSites_ListAndGet(t *testing.T) {
	mux, _ := sitesRig(t, allowAll(), siteObject("dr", "dr", "Standby", 3), siteObject("other", "x", "Standby", 1))
	rec := call(mux, http.MethodGet, "/api/v1/sites", "")
	var list []map[string]interface{}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &list) != nil || len(list) != 2 {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if rec = call(mux, http.MethodGet, "/api/v1/sites/dr", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"dr"`) {
		t.Fatalf("get: %d %s", rec.Code, rec.Body)
	}
	if rec = call(mux, http.MethodGet, "/api/v1/sites/nope", ""); rec.Code != 404 {
		t.Fatalf("get missing: %d", rec.Code)
	}
}

func TestSites_ActivateRaisesEpoch(t *testing.T) {
	mux, dyn := sitesRig(t, allowAll(), siteObject("dr", "dr", "Standby", 3))
	if rec := call(mux, http.MethodPost, "/api/v1/sites/dr/activate", `{"confirm":"dr"}`); rec.Code != 200 {
		t.Fatalf("activate: %d %s", rec.Code, rec.Body)
	}
	if state, epoch := storedSite(t, dyn, "dr"); state != "Active" || epoch != 4 {
		t.Fatalf("stored %s %d, want Active 4", state, epoch)
	}
}

func TestSites_DeactivateRaisesEpoch(t *testing.T) {
	mux, dyn := sitesRig(t, allowAll(), siteObject("dr", "dr", "Active", 4))
	if rec := call(mux, http.MethodPost, "/api/v1/sites/dr/deactivate", `{"confirm":"dr"}`); rec.Code != 200 {
		t.Fatalf("deactivate: %d %s", rec.Code, rec.Body)
	}
	if state, epoch := storedSite(t, dyn, "dr"); state != "Standby" || epoch != 5 {
		t.Fatalf("stored %s %d, want Standby 5", state, epoch)
	}
}

func TestSites_ActivateNeedsExactName(t *testing.T) {
	mux, dyn := sitesRig(t, allowAll(), siteObject("dr", "dr", "Standby", 3))
	for _, typed := range []string{"DR", " dr", "prod", ""} {
		body, _ := json.Marshal(map[string]string{"confirm": typed})
		rec := call(mux, http.MethodPost, "/api/v1/sites/dr/activate", string(body))
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), "type the site name dr to confirm") {
			t.Errorf("confirm %q: %d %s", typed, rec.Code, rec.Body)
		}
	}
	if state, epoch := storedSite(t, dyn, "dr"); state != "Standby" || epoch != 3 {
		t.Fatalf("stored %s %d, want unchanged", state, epoch)
	}
}

func TestSites_ActivateForbiddenWithoutUpdate(t *testing.T) {
	cs, asked := k8sAllowing(func(authzv1.ResourceAttributes) bool { return false })
	mux, dyn := sitesRig(t, cs, siteObject("dr", "dr", "Standby", 3))
	rec := callAs(mux, &auth.UserInfo{Name: "alice", Groups: []string{"team-a"}}, http.MethodPost, "/api/v1/sites/dr/activate", `{"confirm":"dr"}`)
	if rec.Code != 403 {
		t.Fatalf("activate: %d %s", rec.Code, rec.Body)
	}
	if len(*asked) != 1 {
		t.Fatalf("access reviews = %d, want 1", len(*asked))
	}
	sar := (*asked)[0].Spec
	ra := sar.ResourceAttributes
	if sar.User != "alice" || len(sar.Groups) != 1 || ra.Verb != "update" || ra.Group != "vpc.rovs.ibm.com" || ra.Resource != "vpcsites" || ra.Name != "dr" {
		t.Fatalf("review asked %+v / %+v", sar, ra)
	}
	if state, epoch := storedSite(t, dyn, "dr"); state != "Standby" || epoch != 3 {
		t.Fatalf("stored %s %d, want unchanged", state, epoch)
	}
}

func TestSites_ActivateWhenActiveIs409(t *testing.T) {
	mux, _ := sitesRig(t, allowAll(), siteObject("dr", "dr", "Active", 3))
	if rec := call(mux, http.MethodPost, "/api/v1/sites/dr/activate", `{"confirm":"dr"}`); rec.Code != 409 {
		t.Fatalf("activate an Active site: %d", rec.Code)
	}
}

func TestSites_DeactivateWhenStandbyIs409(t *testing.T) {
	mux, _ := sitesRig(t, allowAll(), siteObject("dr", "dr", "Standby", 3))
	if rec := call(mux, http.MethodPost, "/api/v1/sites/dr/deactivate", `{"confirm":"dr"}`); rec.Code != 409 {
		t.Fatalf("deactivate a Standby site: %d", rec.Code)
	}
}

func TestSites_ActivateConflictIs409(t *testing.T) {
	mux, dyn := sitesRig(t, allowAll(), siteObject("dr", "dr", "Standby", 3))
	dyn.PrependReactor("update", "vpcsites", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewConflict(vpcSiteGVR.GroupResource(), "dr", nil)
	})
	if rec := call(mux, http.MethodPost, "/api/v1/sites/dr/activate", `{"confirm":"dr"}`); rec.Code != 409 {
		t.Fatalf("activate on a conflict: %d %s", rec.Code, rec.Body)
	}
}

func TestSites_MethodsAndPaths(t *testing.T) {
	mux, _ := sitesRig(t, allowAll(), siteObject("dr", "dr", "Standby", 3))
	if rec := call(mux, http.MethodPut, "/api/v1/sites", ""); rec.Code != 405 {
		t.Errorf("PUT /sites: %d", rec.Code)
	}
	if rec := call(mux, http.MethodPost, "/api/v1/sites/dr/other", `{"confirm":"dr"}`); rec.Code != 405 {
		t.Errorf("POST /sites/dr/other: %d", rec.Code)
	}
}

func TestSites_AccessReviewCarriesScopesAndUID(t *testing.T) {
	cs, asked := k8sAllowing(func(authzv1.ResourceAttributes) bool { return true })
	mux, _ := sitesRig(t, cs, siteObject("dr", "dr", "Standby", 3))
	u := &auth.UserInfo{Name: "alice", UID: "u-1", Extra: map[string][]string{"scopes.authorization.openshift.io": {"user:info"}}}
	callAs(mux, u, http.MethodPost, "/api/v1/sites/dr/activate", `{"confirm":"dr"}`)
	if len(*asked) != 1 || (*asked)[0].Spec.UID != "u-1" || len((*asked)[0].Spec.Extra["scopes.authorization.openshift.io"]) != 1 {
		t.Fatalf("access reviews %+v", *asked)
	}
}

func TestSites_UpdateCarriesTheReadVersion(t *testing.T) {
	seeded := siteObject("dr", "dr", "Standby", 3)
	seeded.SetResourceVersion("41")
	mux, dyn := sitesRig(t, allowAll(), seeded)
	read, _ := dyn.Resource(vpcSiteGVR).Get(context.Background(), "dr", metav1.GetOptions{})
	var sent string
	dyn.PrependReactor("update", "vpcsites", func(a k8stesting.Action) (bool, runtime.Object, error) {
		sent = a.(k8stesting.UpdateAction).GetObject().(*unstructured.Unstructured).GetResourceVersion()
		return false, nil, nil
	})
	call(mux, http.MethodPost, "/api/v1/sites/dr/activate", `{"confirm":"dr"}`)
	if sent == "" || sent != read.GetResourceVersion() {
		t.Fatalf("update sent resourceVersion %q, read %q", sent, read.GetResourceVersion())
	}
}

// A caller with no right to change sites is told so, whatever name was typed.
func TestSites_ForbiddenCallerWithWrongNameIs403(t *testing.T) {
	cs, _ := k8sAllowing(func(authzv1.ResourceAttributes) bool { return false })
	mux, _ := sitesRig(t, cs, siteObject("dr", "dr", "Standby", 3))
	rec := callAs(mux, &auth.UserInfo{Name: "alice"}, http.MethodPost, "/api/v1/sites/dr/activate", `{"confirm":"DR"}`)
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), `"SITE_UPDATE_FORBIDDEN"`) {
		t.Fatalf("activate: %d %s", rec.Code, rec.Body)
	}
}
