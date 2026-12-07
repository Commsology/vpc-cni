package vpc

import (
	"context"
	"time"
)

// instrumentedExtended is InstrumentedClient for the ExtendedClient: the calls
// the narrower client has are counted by the embedded wrapper, and the ones only
// the extended client has (VPC, zone, VNI list, public gateway, address prefix)
// are counted here.
type instrumentedExtended struct {
	*InstrumentedClient
	inner ExtendedClient
}

// NewInstrumentedExtendedClient wraps an ExtendedClient so every VPC API call it
// makes is counted and timed in the operator's Prometheus metrics.
func NewInstrumentedExtendedClient(inner ExtendedClient) ExtendedClient {
	return &instrumentedExtended{InstrumentedClient: &InstrumentedClient{inner: inner}, inner: inner}
}

func (c *instrumentedExtended) ListVPCs(ctx context.Context) ([]VPC, error) {
	start := time.Now()
	res, err := c.inner.ListVPCs(ctx)
	recordCall("ListVPCs", start, err)
	return res, err
}

func (c *instrumentedExtended) GetVPC(ctx context.Context, vpcID string) (*VPC, error) {
	start := time.Now()
	res, err := c.inner.GetVPC(ctx, vpcID)
	recordCall("GetVPC", start, err)
	return res, err
}

func (c *instrumentedExtended) ListZones(ctx context.Context, region string) ([]Zone, error) {
	start := time.Now()
	res, err := c.inner.ListZones(ctx, region)
	recordCall("ListZones", start, err)
	return res, err
}

func (c *instrumentedExtended) ListVNIs(ctx context.Context) ([]VNI, error) {
	start := time.Now()
	res, err := c.inner.ListVNIs(ctx)
	recordCall("ListVNIs", start, err)
	return res, err
}

func (c *instrumentedExtended) ListPublicGateways(ctx context.Context, vpcID string) ([]PublicGateway, error) {
	start := time.Now()
	res, err := c.inner.ListPublicGateways(ctx, vpcID)
	recordCall("ListPublicGateways", start, err)
	return res, err
}

func (c *instrumentedExtended) ListVPCAddressPrefixes(ctx context.Context, vpcID string) ([]AddressPrefix, error) {
	start := time.Now()
	res, err := c.inner.ListVPCAddressPrefixes(ctx, vpcID)
	recordCall("ListVPCAddressPrefixes", start, err)
	return res, err
}

func (c *instrumentedExtended) CreateVPCAddressPrefix(ctx context.Context, opts CreateAddressPrefixOptions) (*AddressPrefix, error) {
	start := time.Now()
	res, err := c.inner.CreateVPCAddressPrefix(ctx, opts)
	recordCall("CreateVPCAddressPrefix", start, err)
	return res, err
}
