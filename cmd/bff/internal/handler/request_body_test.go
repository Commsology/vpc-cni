package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	k8sfake "k8s.io/client-go/kubernetes/fake"
)

// Every create takes a body of known fields only: an unknown field or data after
// the object is refused with a 400 that names the problem, before anything runs.
func TestCreateBodies_UnknownFieldsAndTrailingDataAreRefused(t *testing.T) {
	dyn := newFakeDynamicClient()
	cs := k8sfake.NewSimpleClientset()
	net := NewNetworkHandler(cs, dyn, nil, ClusterInfo{Mode: "unmanaged"})

	cases := map[string]struct {
		call func(w http.ResponseWriter, r *http.Request)
		body string
	}{
		"cudn":           {net.CreateCUDN, `{"name":"n","topology":"Layer2","role":"Secondary","target_namespaces":["a"]`},
		"udn":            {net.CreateUDN, `{"name":"n","namespace":"a","topology":"Layer2","role":"Secondary"`},
		"namespace":      {NewNamespaceHandler(cs).CreateNamespace, `{"name":"team-a"`},
		"floating ip":    {NewFloatingIPHandler(nil, "vpc", "c1").CreateFloatingIP, `{"name":"f","zone":"z"`},
		"vpc vm":         {NewVPCVMHandler(dyn).Create, `{"name":"v","namespace":"a","virtualMachineTemplate":{},"networks":[]`},
		"public address": {NewPARHandler(nil, dyn, "vpc", "c1").CreatePAR, `{"name":"p","zone":"z","prefixLength":29`},
		"route":          {NewRouteHandler(nil, "vpc").CreateRoute, `{"destination":"10.0.0.0/8","action":"deliver","zone":"z"`},
		"subnet":         {NewSubnetHandler(nil, "vpc").CreateSubnet, `{"name":"s","vpc":{"id":"v"},"zone":{"id":"z"},"ipv4CidrBlock":"10.0.0.0/24"`},
	}
	for name, c := range cases {
		t.Run(name+"/unknown field", func(t *testing.T) {
			rec := post(c.call, c.body+`,"bogus":1}`)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "bogus") {
				t.Errorf("error does not name the unknown field: %s", rec.Body.String())
			}
		})
		t.Run(name+"/trailing data", func(t *testing.T) {
			rec := post(c.call, c.body+`} {"again":1}`)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func post(call func(w http.ResponseWriter, r *http.Request), body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/x", strings.NewReader(body))
	rec := httptest.NewRecorder()
	call(rec, req)
	return rec
}

func TestCreateGateway_OnlyKnownTopLevelFields(t *testing.T) {
	h := NewNetworkGatewayHandler(newFakeDynamicClient(), k8sfake.NewSimpleClientset())
	for name, body := range map[string]string{
		"status":        `{"metadata":{"name":"g","namespace":"a"},"spec":{},"status":{"ready":true}}`,
		"unknown field": `{"metadata":{"name":"g","namespace":"a"},"spec":{},"bogus":1}`,
	} {
		rec := post(h.HandleCreateNetworkGateway, body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400; body %s", name, rec.Code, rec.Body.String())
		}
	}
	ok := post(h.HandleCreateNetworkGateway, `{"apiVersion":"vpc.rovs.ibm.com/v1alpha1","kind":"VPCNetworkGateway","metadata":{"name":"g","namespace":"a"},"spec":{}}`)
	if ok.Code != http.StatusCreated {
		t.Errorf("a plain gateway: status = %d, want 201; body %s", ok.Code, ok.Body.String())
	}
}
