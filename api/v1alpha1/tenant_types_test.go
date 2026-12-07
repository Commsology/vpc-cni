package v1alpha1

import (
	"encoding/json"
	"testing"
)

func TestTenantQuota_NilIsNoLimitZeroIsNone(t *testing.T) {
	var spec TenantSpec
	if err := json.Unmarshal([]byte(`{"quota":{"floatingIPs":0}}`), &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Quota.FloatingIPs == nil || *spec.Quota.FloatingIPs != 0 {
		t.Errorf("a quota of 0 means none allowed and must stay set, got %v", spec.Quota.FloatingIPs)
	}
	if spec.Quota.VMs != nil {
		t.Errorf("an absent quota means no limit and must stay nil, got %v", *spec.Quota.VMs)
	}
}

func TestTenant_DeepCopyGrant(t *testing.T) {
	st := VPCVirtualMachineStatus{Tenant: &TenantGrant{Tenant: "a", Counts: TenantCounts{VMs: 1, FloatingIPs: 2}}}
	cp := st.DeepCopy()
	cp.Tenant.Counts.VMs = 9
	if st.Tenant.Counts.VMs != 1 {
		t.Errorf("deep copy shares the grant pointer: original now %d", st.Tenant.Counts.VMs)
	}
}

func TestTenant_GrantOnEveryCreatingStatus(t *testing.T) {
	g := &TenantGrant{Tenant: "a"}
	_ = VPCVirtualMachineStatus{Tenant: g}
	_ = VPCNetworkGatewayStatus{Tenant: g}
	_ = FloatingIPStatus{Tenant: g}
	_ = VNIStatus{Tenant: g}
}
