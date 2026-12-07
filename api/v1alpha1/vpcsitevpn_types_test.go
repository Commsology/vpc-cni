package v1alpha1

import (
	"encoding/json"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
)

func TestVPCSiteVPN_IsRegisteredInTheScheme(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if !scheme.Recognizes(GroupVersion.WithKind("VPCSiteVPN")) || !scheme.Recognizes(GroupVersion.WithKind("VPCSiteVPNList")) {
		t.Error("VPCSiteVPN and its list must be registered")
	}
}

func TestVPCSiteVPN_DeepCopyIsIndependent(t *testing.T) {
	in := &VPCSiteVPN{Spec: VPCSiteVPNSpec{
		Mode:          "route",
		LocalNetworks: []string{"10.1.0.0/24"},
		Connections: []VPNConnectionSpec{{
			Name: "a", PeerNetworks: []string{"192.168.0.0/24"}, PSKRef: &SecretKeyRef{Name: "psk", Key: "key"},
		}},
	}}
	in.Status.RouteIDs = []string{"r1"}
	in.Status.Connections = []VPNConnectionStatus{{Name: "a", State: "Up"}}
	cp := in.DeepCopy()
	cp.Spec.LocalNetworks[0] = "x"
	cp.Spec.Connections[0].PeerNetworks[0] = "x"
	cp.Status.RouteIDs[0] = "x"
	cp.Status.Connections[0].State = "Down"
	if in.Spec.LocalNetworks[0] != "10.1.0.0/24" || in.Spec.Connections[0].PeerNetworks[0] != "192.168.0.0/24" ||
		in.Status.RouteIDs[0] != "r1" || in.Status.Connections[0].State != "Up" {
		t.Errorf("deep copy shares memory with the original: %+v", in)
	}
}

func TestVPCSiteVPN_EnabledDefaultsToTrueOnlyThroughTheSchema(t *testing.T) {
	var c VPNConnectionSpec
	if err := json.Unmarshal([]byte(`{"name":"a","peerAddress":"1.2.3.4","peerNetworks":["10.9.0.0/24"],"pskRef":{"name":"s","key":"k"}}`), &c); err != nil {
		t.Fatal(err)
	}
	// The CRD default (true) is applied by the API server; the Go zero value is false.
	if c.Enabled != nil {
		t.Errorf("Enabled must be a pointer so an absent field stays nil and the server default applies, got %v", *c.Enabled)
	}
}

func vpnSpecSchema(t *testing.T) interface{} {
	t.Helper()
	return dig(t, schemaRoot(t, loadCRD(t, "vpc.rovs.ibm.com_vpcsitevpns.yaml")), "properties", "spec")
}

func hasRule(t *testing.T, schema interface{}, rule string) bool {
	t.Helper()
	list, _ := dig(t, schema, "x-kubernetes-validations").([]interface{})
	for _, r := range list {
		if dig(t, r, "rule") == rule {
			return true
		}
	}
	return false
}

func asInt(v interface{}) int {
	switch n := v.(type) {
	case int64:
		return int(n)
	case float64:
		return int(n)
	}
	return -1
}

func TestVPCSiteVPNCRD_ProviderIsVPCOrGatewayAndImmutable(t *testing.T) {
	spec := vpnSpecSchema(t)
	if got := enumOf(t, spec, "properties", "provider"); !sameSet(got, []string{"vpc", "gateway"}) {
		t.Errorf("provider enum = %v", got)
	}
	if got := dig(t, spec, "properties", "provider", "default"); got != "vpc" {
		t.Errorf("provider default = %v", got)
	}
	if !hasRule(t, dig(t, spec, "properties", "provider"), "self == oldSelf") {
		t.Error("provider has no immutability rule")
	}
}

func TestVPCSiteVPNCRD_GatewayNeedsGatewayRefAndRefusesTheVPCFields(t *testing.T) {
	spec := vpnSpecSchema(t)
	for _, rule := range []string{
		"self.provider != 'gateway' || has(self.gatewayRef)",
		"self.provider != 'gateway' || !has(self.subnetRef)",
		"self.provider != 'gateway' || !has(self.gatewayID)",
		"self.provider != 'gateway' || !has(self.routingTableID)",
	} {
		if !hasRule(t, spec, rule) {
			t.Errorf("spec has no rule %q", rule)
		}
	}
	if dig(t, spec, "properties", "subnetRef") == nil || dig(t, spec, "properties", "gatewayRef") == nil {
		t.Fatal("subnetRef and gatewayRef must both exist")
	}
	for _, f := range dig(t, spec, "required").([]interface{}) {
		if f == "subnetRef" || f == "gatewayRef" {
			t.Errorf("%v must be optional in the schema; the rules decide", f)
		}
	}
}

func TestVPCSiteVPNCRD_VPCNeedsSubnetRefAndRefusesGatewayRef(t *testing.T) {
	spec := vpnSpecSchema(t)
	for _, rule := range []string{
		"self.provider != 'vpc' || has(self.subnetRef)",
		"self.provider != 'vpc' || !has(self.gatewayRef)",
	} {
		if !hasRule(t, spec, rule) {
			t.Errorf("spec has no rule %q", rule)
		}
	}
}

func TestVPCSiteVPNCRD_ConnectionLimitsFollowTheProvider(t *testing.T) {
	spec := vpnSpecSchema(t)
	if got := asInt(dig(t, spec, "properties", "connections", "maxItems")); got != 50 {
		t.Errorf("connections maxItems = %d, want 50", got)
	}
	if !hasRule(t, spec, "self.provider != 'vpc' || size(self.connections) <= 10") {
		t.Error("vpc has no rule limiting it to 10 connections")
	}
}

func TestVPCSiteVPNCRD_VPCRefusesCrypto(t *testing.T) {
	if !hasRule(t, vpnSpecSchema(t),
		"self.provider != 'vpc' || !self.connections.exists(c, has(c.ike) || has(c.esp) || has(c.dpd) || has(c.certRef) || has(c.translate))") {
		t.Error("vpc has no rule refusing ike, esp, dpd, certRef and translate")
	}
}

func TestVPCSiteVPNCRD_CryptoAndDPDSchema(t *testing.T) {
	conn := dig(t, vpnSpecSchema(t), "properties", "connections", "items", "properties")
	for _, f := range []string{"ike", "esp"} {
		items := dig(t, conn, f, "properties", "proposals", "items")
		if len(enumOf(t, items)) == 0 {
			t.Errorf("%s proposals have no enum", f)
		}
	}
	dpd := dig(t, conn, "dpd", "properties")
	if got := asInt(dig(t, dpd, "intervalSeconds", "default")); got != 10 {
		t.Errorf("dpd interval default = %d, want 10", got)
	}
	if got := asInt(dig(t, dpd, "timeoutSeconds", "default")); got != 30 {
		t.Errorf("dpd timeout default = %d, want 30", got)
	}
}

func TestVPCSiteVPN_StatusCarriesTheGatewayFields(t *testing.T) {
	status := dig(t, schemaRoot(t, loadCRD(t, "vpc.rovs.ibm.com_vpcsitevpns.yaml")), "properties", "status", "properties")
	for _, f := range []string{"gateway", "activeMember"} {
		if dig(t, status, f) == nil {
			t.Errorf("status has no %s", f)
		}
	}
	if dig(t, status, "connections", "items", "properties", "lastError") == nil {
		t.Error("connection status has no lastError")
	}
}

func TestVPCSiteVPNCRD_CryptoProposalsCarryGroupsAndIntegrity(t *testing.T) {
	conn := dig(t, vpnSpecSchema(t), "properties", "connections", "items", "properties")
	in := func(f, want string) bool {
		for _, e := range enumOf(t, dig(t, conn, f, "properties", "proposals", "items")) {
			if e == want {
				return true
			}
		}
		return false
	}
	for _, w := range []string{"aes256gcm16-ecp256", "aes256gcm16-modp2048", "aes256-sha384-curve25519", "aes128-sha256-ecp521"} {
		if !in("esp", w) {
			t.Errorf("esp has no proposal %q", w)
		}
	}
	for _, w := range []string{"aes256gcm16-prfsha256-ecp256", "aes128-sha384-modp2048", "aes256-sha256-curve25519"} {
		if !in("ike", w) {
			t.Errorf("ike has no proposal %q", w)
		}
	}
	if in("ike", "aes256-prfsha256-modp2048") {
		t.Error("ike CBC proposals must name an integrity algorithm, not a prf")
	}
}

func TestVPCSiteVPNCRD_DPDTimeoutIsNotBelowInterval(t *testing.T) {
	dpd := dig(t, vpnSpecSchema(t), "properties", "connections", "items", "properties", "dpd")
	if !hasRule(t, dpd, "self.timeoutSeconds >= self.intervalSeconds") {
		t.Error("dpd has no rule that timeoutSeconds >= intervalSeconds")
	}
}
