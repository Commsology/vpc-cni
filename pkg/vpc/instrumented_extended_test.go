package vpc

import (
	"context"
	"errors"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"

	operatormetrics "github.com/IBM/rovs-vpc-cni-lite/pkg/metrics"
)

func calls(method, status string) float64 {
	return testutil.ToFloat64(operatormetrics.VPCAPICallsTotal.WithLabelValues(method, status))
}

// The extended client the operator runs on counts the calls the narrower client
// already counted, and the VPC, zone, VNI, public gateway and address prefix
// calls that only the extended client has.
func TestInstrumentedExtended_CountsEveryCall(t *testing.T) {
	mock := NewMockClient()
	mock.GetVPCFn = func(context.Context, string) (*VPC, error) { return &VPC{ID: "v"}, nil }
	mock.ListZonesFn = func(context.Context, string) ([]Zone, error) { return nil, errors.New("boom") }
	c := NewInstrumentedExtendedClient(mock)
	ctx := context.Background()

	beforeVPC, beforeZoneErr, beforeSubnet := calls("GetVPC", "success"), calls("ListZones", "error"), calls("ListSubnets", "success")

	if _, err := c.GetVPC(ctx, "v"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ListZones(ctx, "eu-de"); err == nil {
		t.Fatal("the failure was swallowed")
	}
	if _, err := c.ListSubnets(ctx, "v"); err != nil {
		t.Fatal(err)
	}
	_, _ = c.ListVPCs(ctx)
	_, _ = c.ListVNIs(ctx)
	_, _ = c.ListPublicGateways(ctx, "v")
	_, _ = c.ListVPCAddressPrefixes(ctx, "v")
	_, _ = c.CreateVPCAddressPrefix(ctx, CreateAddressPrefixOptions{})

	for _, m := range []struct {
		name         string
		got, before  float64
		status, want string
	}{
		{"GetVPC", calls("GetVPC", "success"), beforeVPC, "success", "1"},
		{"ListZones", calls("ListZones", "error"), beforeZoneErr, "error", "1"},
		{"ListSubnets", calls("ListSubnets", "success"), beforeSubnet, "success", "1"},
	} {
		if m.got-m.before != 1 {
			t.Errorf("%s (%s) counted %v new calls, want %s", m.name, m.status, m.got-m.before, m.want)
		}
	}
	for _, name := range []string{"ListVPCs", "ListVNIs", "ListPublicGateways", "ListVPCAddressPrefixes", "CreateVPCAddressPrefix"} {
		if calls(name, "success")+calls(name, "error") == 0 {
			t.Errorf("%s was not counted", name)
		}
	}
}
