package vpc

import (
	"context"
	"time"

	operatormetrics "github.com/IBM/rovs-vpc-cni-lite/pkg/metrics"
)

// InstrumentedClient wraps a Client and records Prometheus metrics for every VPC API call.
type InstrumentedClient struct {
	inner Client
}

// NewInstrumentedClient wraps a Client with Prometheus metrics instrumentation.
func NewInstrumentedClient(inner Client) Client {
	return &InstrumentedClient{inner: inner}
}

func recordCall(method string, start time.Time, err error) {
	status := "success"
	if err != nil {
		status = "error"
	}
	operatormetrics.VPCAPICallsTotal.WithLabelValues(method, status).Inc()
	operatormetrics.VPCAPILatency.WithLabelValues(method).Observe(time.Since(start).Seconds())
}

func (c *InstrumentedClient) CreateSubnet(ctx context.Context, opts CreateSubnetOptions) (*Subnet, error) {
	start := time.Now()
	result, err := c.inner.CreateSubnet(ctx, opts)
	recordCall("CreateSubnet", start, err)
	return result, err
}

func (c *InstrumentedClient) GetSubnet(ctx context.Context, subnetID string) (*Subnet, error) {
	start := time.Now()
	result, err := c.inner.GetSubnet(ctx, subnetID)
	recordCall("GetSubnet", start, err)
	return result, err
}

func (c *InstrumentedClient) DeleteSubnet(ctx context.Context, subnetID string) error {
	start := time.Now()
	err := c.inner.DeleteSubnet(ctx, subnetID)
	recordCall("DeleteSubnet", start, err)
	return err
}

func (c *InstrumentedClient) ListSubnets(ctx context.Context, vpcID string) ([]Subnet, error) {
	start := time.Now()
	result, err := c.inner.ListSubnets(ctx, vpcID)
	recordCall("ListSubnets", start, err)
	return result, err
}

func (c *InstrumentedClient) CreateVNI(ctx context.Context, opts CreateVNIOptions) (*VNI, error) {
	start := time.Now()
	result, err := c.inner.CreateVNI(ctx, opts)
	recordCall("CreateVNI", start, err)
	return result, err
}

func (c *InstrumentedClient) GetVNI(ctx context.Context, vniID string) (*VNI, error) {
	start := time.Now()
	result, err := c.inner.GetVNI(ctx, vniID)
	recordCall("GetVNI", start, err)
	return result, err
}

func (c *InstrumentedClient) GetVNIByName(ctx context.Context, name string) (*VNI, error) {
	start := time.Now()
	result, err := c.inner.GetVNIByName(ctx, name)
	recordCall("GetVNIByName", start, err)
	return result, err
}

func (c *InstrumentedClient) UpdateVNI(ctx context.Context, vniID, name string) (*VNI, error) {
	start := time.Now()
	result, err := c.inner.UpdateVNI(ctx, vniID, name)
	recordCall("UpdateVNI", start, err)
	return result, err
}

func (c *InstrumentedClient) AttachVNISecurityGroup(ctx context.Context, vniID, sgID string) error {
	start := time.Now()
	err := c.inner.AttachVNISecurityGroup(ctx, vniID, sgID)
	recordCall("AttachVNISecurityGroup", start, err)
	return err
}

func (c *InstrumentedClient) DetachVNISecurityGroup(ctx context.Context, vniID, sgID string) error {
	start := time.Now()
	err := c.inner.DetachVNISecurityGroup(ctx, vniID, sgID)
	recordCall("DetachVNISecurityGroup", start, err)
	return err
}

func (c *InstrumentedClient) DeleteVNI(ctx context.Context, vniID string) error {
	start := time.Now()
	err := c.inner.DeleteVNI(ctx, vniID)
	recordCall("DeleteVNI", start, err)
	return err
}

func (c *InstrumentedClient) ListVNIsByTag(ctx context.Context, clusterID, namespace, vmName string) ([]VNI, error) {
	start := time.Now()
	result, err := c.inner.ListVNIsByTag(ctx, clusterID, namespace, vmName)
	recordCall("ListVNIsByTag", start, err)
	return result, err
}

func (c *InstrumentedClient) CreateVLANAttachment(ctx context.Context, opts CreateVLANAttachmentOptions) (*VLANAttachment, error) {
	start := time.Now()
	result, err := c.inner.CreateVLANAttachment(ctx, opts)
	recordCall("CreateVLANAttachment", start, err)
	return result, err
}

func (c *InstrumentedClient) CreateVMAttachment(ctx context.Context, opts CreateVMAttachmentOptions) (*VMAttachmentResult, error) {
	start := time.Now()
	result, err := c.inner.CreateVMAttachment(ctx, opts)
	recordCall("CreateVMAttachment", start, err)
	return result, err
}

func (c *InstrumentedClient) CreateVLANAttachmentForExistingVNI(ctx context.Context, opts CreateVLANAttachmentForExistingVNIOptions) (*VMAttachmentResult, error) {
	start := time.Now()
	result, err := c.inner.CreateVLANAttachmentForExistingVNI(ctx, opts)
	recordCall("CreateVLANAttachmentForExistingVNI", start, err)
	return result, err
}

func (c *InstrumentedClient) DeleteVLANAttachment(ctx context.Context, bmServerID, attachmentID string) error {
	start := time.Now()
	err := c.inner.DeleteVLANAttachment(ctx, bmServerID, attachmentID)
	recordCall("DeleteVLANAttachment", start, err)
	return err
}

func (c *InstrumentedClient) ListVLANAttachments(ctx context.Context, bmServerID string) ([]VLANAttachment, error) {
	start := time.Now()
	result, err := c.inner.ListVLANAttachments(ctx, bmServerID)
	recordCall("ListVLANAttachments", start, err)
	return result, err
}

func (c *InstrumentedClient) EnsurePCIAllowedVLAN(ctx context.Context, bmServerID string, vlanID int64) error {
	start := time.Now()
	err := c.inner.EnsurePCIAllowedVLAN(ctx, bmServerID, vlanID)
	recordCall("EnsurePCIAllowedVLAN", start, err)
	return err
}

func (c *InstrumentedClient) CreateFloatingIP(ctx context.Context, opts CreateFloatingIPOptions) (*FloatingIP, error) {
	start := time.Now()
	result, err := c.inner.CreateFloatingIP(ctx, opts)
	recordCall("CreateFloatingIP", start, err)
	return result, err
}

func (c *InstrumentedClient) GetFloatingIP(ctx context.Context, fipID string) (*FloatingIP, error) {
	start := time.Now()
	result, err := c.inner.GetFloatingIP(ctx, fipID)
	recordCall("GetFloatingIP", start, err)
	return result, err
}

func (c *InstrumentedClient) ListAttachedTags(ctx context.Context, crn string) ([]string, error) {
	start := time.Now()
	result, err := c.inner.ListAttachedTags(ctx, crn)
	recordCall("ListAttachedTags", start, err)
	return result, err
}

func (c *InstrumentedClient) AttachTags(ctx context.Context, crn string, tags []string) error {
	start := time.Now()
	err := c.inner.AttachTags(ctx, crn, tags)
	recordCall("AttachTags", start, err)
	return err
}

func (c *InstrumentedClient) DetachTenantTag(ctx context.Context, crn, tenant string) error {
	start := time.Now()
	err := c.inner.DetachTenantTag(ctx, crn, tenant)
	recordCall("DetachTenantTag", start, err)
	return err
}

func (c *InstrumentedClient) UpdateFloatingIP(ctx context.Context, fipID string, opts UpdateFloatingIPOptions) (*FloatingIP, error) {
	start := time.Now()
	result, err := c.inner.UpdateFloatingIP(ctx, fipID, opts)
	recordCall("UpdateFloatingIP", start, err)
	return result, err
}

func (c *InstrumentedClient) DeleteFloatingIP(ctx context.Context, fipID string) error {
	start := time.Now()
	err := c.inner.DeleteFloatingIP(ctx, fipID)
	recordCall("DeleteFloatingIP", start, err)
	return err
}

func (c *InstrumentedClient) ListFloatingIPs(ctx context.Context) ([]FloatingIP, error) {
	start := time.Now()
	result, err := c.inner.ListFloatingIPs(ctx)
	recordCall("ListFloatingIPs", start, err)
	return result, err
}

func (c *InstrumentedClient) ListSubnetReservedIPs(ctx context.Context, subnetID string) ([]ReservedIP, error) {
	start := time.Now()
	result, err := c.inner.ListSubnetReservedIPs(ctx, subnetID)
	recordCall("ListSubnetReservedIPs", start, err)
	return result, err
}

func (c *InstrumentedClient) ListBareMetalServers(ctx context.Context, vpcID string) ([]BareMetalServerInfo, error) {
	start := time.Now()
	result, err := c.inner.ListBareMetalServers(ctx, vpcID)
	recordCall("ListBareMetalServers", start, err)
	return result, err
}

func (c *InstrumentedClient) ListRoutingTables(ctx context.Context, vpcID string) ([]RoutingTable, error) {
	start := time.Now()
	result, err := c.inner.ListRoutingTables(ctx, vpcID)
	recordCall("ListRoutingTables", start, err)
	return result, err
}

func (c *InstrumentedClient) GetRoutingTable(ctx context.Context, vpcID, routingTableID string) (*RoutingTable, error) {
	start := time.Now()
	result, err := c.inner.GetRoutingTable(ctx, vpcID, routingTableID)
	recordCall("GetRoutingTable", start, err)
	return result, err
}

func (c *InstrumentedClient) ListRoutes(ctx context.Context, vpcID, routingTableID string) ([]Route, error) {
	start := time.Now()
	result, err := c.inner.ListRoutes(ctx, vpcID, routingTableID)
	recordCall("ListRoutes", start, err)
	return result, err
}

func (c *InstrumentedClient) CreateRoute(ctx context.Context, vpcID, routingTableID string, opts CreateRouteOptions) (*Route, error) {
	start := time.Now()
	result, err := c.inner.CreateRoute(ctx, vpcID, routingTableID, opts)
	recordCall("CreateRoute", start, err)
	return result, err
}

func (c *InstrumentedClient) DeleteRoute(ctx context.Context, vpcID, routingTableID, routeID string) error {
	start := time.Now()
	err := c.inner.DeleteRoute(ctx, vpcID, routingTableID, routeID)
	recordCall("DeleteRoute", start, err)
	return err
}

func (c *InstrumentedClient) UpdateRoute(ctx context.Context, vpcID, routingTableID, routeID string, opts UpdateRouteOptions) (*Route, error) {
	start := time.Now()
	r, err := c.inner.UpdateRoute(ctx, vpcID, routingTableID, routeID, opts)
	recordCall("UpdateRoute", start, err)
	return r, err
}

func (c *InstrumentedClient) CreateRoutingTable(ctx context.Context, vpcID string, opts CreateRoutingTableOptions) (*RoutingTable, error) {
	start := time.Now()
	result, err := c.inner.CreateRoutingTable(ctx, vpcID, opts)
	recordCall("CreateRoutingTable", start, err)
	return result, err
}

func (c *InstrumentedClient) DeleteRoutingTable(ctx context.Context, vpcID, routingTableID string) error {
	start := time.Now()
	err := c.inner.DeleteRoutingTable(ctx, vpcID, routingTableID)
	recordCall("DeleteRoutingTable", start, err)
	return err
}

func (c *InstrumentedClient) CreatePublicAddressRange(ctx context.Context, opts CreatePublicAddressRangeOptions) (*PublicAddressRange, error) {
	start := time.Now()
	result, err := c.inner.CreatePublicAddressRange(ctx, opts)
	recordCall("CreatePublicAddressRange", start, err)
	return result, err
}

func (c *InstrumentedClient) GetPublicAddressRange(ctx context.Context, parID string) (*PublicAddressRange, error) {
	start := time.Now()
	result, err := c.inner.GetPublicAddressRange(ctx, parID)
	recordCall("GetPublicAddressRange", start, err)
	return result, err
}

func (c *InstrumentedClient) ListPublicAddressRanges(ctx context.Context, vpcID string) ([]PublicAddressRange, error) {
	start := time.Now()
	result, err := c.inner.ListPublicAddressRanges(ctx, vpcID)
	recordCall("ListPublicAddressRanges", start, err)
	return result, err
}

func (c *InstrumentedClient) ListAllPublicAddressRanges(ctx context.Context) ([]PublicAddressRange, error) {
	start := time.Now()
	result, err := c.inner.ListAllPublicAddressRanges(ctx)
	recordCall("ListAllPublicAddressRanges", start, err)
	return result, err
}

func (c *InstrumentedClient) DeletePublicAddressRange(ctx context.Context, parID string) error {
	start := time.Now()
	err := c.inner.DeletePublicAddressRange(ctx, parID)
	recordCall("DeletePublicAddressRange", start, err)
	return err
}

func (c *InstrumentedClient) ListSecurityGroups(ctx context.Context, vpcID string) ([]SecurityGroup, error) {
	start := time.Now()
	result, err := c.inner.ListSecurityGroups(ctx, vpcID)
	recordCall("ListSecurityGroups", start, err)
	return result, err
}

func (c *InstrumentedClient) GetSecurityGroup(ctx context.Context, sgID string) (*SecurityGroup, error) {
	start := time.Now()
	result, err := c.inner.GetSecurityGroup(ctx, sgID)
	recordCall("GetSecurityGroup", start, err)
	return result, err
}

func (c *InstrumentedClient) ListSecurityGroupRules(ctx context.Context, sgID string) ([]SecurityGroupRule, error) {
	start := time.Now()
	result, err := c.inner.ListSecurityGroupRules(ctx, sgID)
	recordCall("ListSecurityGroupRules", start, err)
	return result, err
}

func (c *InstrumentedClient) ListNetworkACLs(ctx context.Context, vpcID string) ([]NetworkACL, error) {
	start := time.Now()
	result, err := c.inner.ListNetworkACLs(ctx, vpcID)
	recordCall("ListNetworkACLs", start, err)
	return result, err
}

func (c *InstrumentedClient) GetNetworkACL(ctx context.Context, aclID string) (*NetworkACL, error) {
	start := time.Now()
	result, err := c.inner.GetNetworkACL(ctx, aclID)
	recordCall("GetNetworkACL", start, err)
	return result, err
}

func (c *InstrumentedClient) ListNetworkACLRules(ctx context.Context, aclID string) ([]NetworkACLRule, error) {
	start := time.Now()
	result, err := c.inner.ListNetworkACLRules(ctx, aclID)
	recordCall("ListNetworkACLRules", start, err)
	return result, err
}

var _ Client = (*InstrumentedClient)(nil)

func (c *InstrumentedClient) CreateVPNGateway(ctx context.Context, opts CreateVPNGatewayOptions) (*VPNGateway, error) {
	start := time.Now()
	res, err := c.inner.CreateVPNGateway(ctx, opts)
	recordCall("CreateVPNGateway", start, err)
	return res, err
}

func (c *InstrumentedClient) GetVPNGateway(ctx context.Context, gatewayID string) (*VPNGateway, error) {
	start := time.Now()
	res, err := c.inner.GetVPNGateway(ctx, gatewayID)
	recordCall("GetVPNGateway", start, err)
	return res, err
}

func (c *InstrumentedClient) ListVPNGateways(ctx context.Context) ([]VPNGateway, error) {
	start := time.Now()
	res, err := c.inner.ListVPNGateways(ctx)
	recordCall("ListVPNGateways", start, err)
	return res, err
}

func (c *InstrumentedClient) DeleteVPNGateway(ctx context.Context, gatewayID string) error {
	start := time.Now()
	err := c.inner.DeleteVPNGateway(ctx, gatewayID)
	recordCall("DeleteVPNGateway", start, err)
	return err
}

func (c *InstrumentedClient) CreateVPNConnection(ctx context.Context, gatewayID string, opts CreateVPNConnectionOptions) (*VPNConnection, error) {
	start := time.Now()
	res, err := c.inner.CreateVPNConnection(ctx, gatewayID, opts)
	recordCall("CreateVPNConnection", start, err)
	return res, err
}

func (c *InstrumentedClient) ListVPNConnections(ctx context.Context, gatewayID string) ([]VPNConnection, error) {
	start := time.Now()
	res, err := c.inner.ListVPNConnections(ctx, gatewayID)
	recordCall("ListVPNConnections", start, err)
	return res, err
}

func (c *InstrumentedClient) SetVPNConnectionAdminState(ctx context.Context, gatewayID, connectionID string, up bool) (*VPNConnection, error) {
	start := time.Now()
	res, err := c.inner.SetVPNConnectionAdminState(ctx, gatewayID, connectionID, up)
	recordCall("SetVPNConnectionAdminState", start, err)
	return res, err
}

func (c *InstrumentedClient) SetVPNConnectionPSK(ctx context.Context, gatewayID, connectionID, psk string) (*VPNConnection, error) {
	start := time.Now()
	res, err := c.inner.SetVPNConnectionPSK(ctx, gatewayID, connectionID, psk)
	recordCall("SetVPNConnectionPSK", start, err)
	return res, err
}

func (c *InstrumentedClient) DeleteVPNConnection(ctx context.Context, gatewayID, connectionID string) error {
	start := time.Now()
	err := c.inner.DeleteVPNConnection(ctx, gatewayID, connectionID)
	recordCall("DeleteVPNConnection", start, err)
	return err
}

func (c *InstrumentedClient) CreateSecurityGroup(ctx context.Context, opts CreateSecurityGroupOptions) (*SecurityGroup, error) {
	start := time.Now()
	res, err := c.inner.CreateSecurityGroup(ctx, opts)
	recordCall("CreateSecurityGroup", start, err)
	return res, err
}

func (c *InstrumentedClient) DeleteSecurityGroup(ctx context.Context, sgID string) error {
	start := time.Now()
	err := c.inner.DeleteSecurityGroup(ctx, sgID)
	recordCall("DeleteSecurityGroup", start, err)
	return err
}

func (c *InstrumentedClient) CreateSecurityGroupRule(ctx context.Context, sgID string, rule SecurityGroupRule) (*SecurityGroupRule, error) {
	start := time.Now()
	res, err := c.inner.CreateSecurityGroupRule(ctx, sgID, rule)
	recordCall("CreateSecurityGroupRule", start, err)
	return res, err
}

func (c *InstrumentedClient) DeleteSecurityGroupRule(ctx context.Context, sgID, ruleID string) error {
	start := time.Now()
	err := c.inner.DeleteSecurityGroupRule(ctx, sgID, ruleID)
	recordCall("DeleteSecurityGroupRule", start, err)
	return err
}

// ── Load balancers ──

func (c *InstrumentedClient) ListLoadBalancers(ctx context.Context) ([]LoadBalancer, error) {
	start := time.Now()
	res, err := c.inner.ListLoadBalancers(ctx)
	recordCall("ListLoadBalancers", start, err)
	return res, err
}

func (c *InstrumentedClient) GetLoadBalancer(ctx context.Context, id string) (*LoadBalancer, error) {
	start := time.Now()
	res, err := c.inner.GetLoadBalancer(ctx, id)
	recordCall("GetLoadBalancer", start, err)
	return res, err
}

func (c *InstrumentedClient) CreateLoadBalancer(ctx context.Context, o CreateLoadBalancerOptions) (*LoadBalancer, error) {
	start := time.Now()
	res, err := c.inner.CreateLoadBalancer(ctx, o)
	recordCall("CreateLoadBalancer", start, err)
	return res, err
}

func (c *InstrumentedClient) DeleteLoadBalancer(ctx context.Context, id string) error {
	start := time.Now()
	err := c.inner.DeleteLoadBalancer(ctx, id)
	recordCall("DeleteLoadBalancer", start, err)
	return err
}

func (c *InstrumentedClient) CreateLoadBalancerPool(ctx context.Context, lbID string, p LBPoolSpec) (*LBPoolRef, error) {
	start := time.Now()
	res, err := c.inner.CreateLoadBalancerPool(ctx, lbID, p)
	recordCall("CreateLoadBalancerPool", start, err)
	return res, err
}

func (c *InstrumentedClient) UpdateLoadBalancerPool(ctx context.Context, lbID, poolID string, p LBPoolSpec) error {
	start := time.Now()
	err := c.inner.UpdateLoadBalancerPool(ctx, lbID, poolID, p)
	recordCall("UpdateLoadBalancerPool", start, err)
	return err
}

func (c *InstrumentedClient) DeleteLoadBalancerPool(ctx context.Context, lbID, poolID string) error {
	start := time.Now()
	err := c.inner.DeleteLoadBalancerPool(ctx, lbID, poolID)
	recordCall("DeleteLoadBalancerPool", start, err)
	return err
}

func (c *InstrumentedClient) ReplaceLoadBalancerPoolMembers(ctx context.Context, lbID, poolID string, m []LBMemberSpec, weighted bool) error {
	start := time.Now()
	err := c.inner.ReplaceLoadBalancerPoolMembers(ctx, lbID, poolID, m, weighted)
	recordCall("ReplaceLoadBalancerPoolMembers", start, err)
	return err
}

func (c *InstrumentedClient) ListLoadBalancerPoolMembers(ctx context.Context, lbID, poolID string) ([]LBMemberState, error) {
	start := time.Now()
	res, err := c.inner.ListLoadBalancerPoolMembers(ctx, lbID, poolID)
	recordCall("ListLoadBalancerPoolMembers", start, err)
	return res, err
}

func (c *InstrumentedClient) CreateLoadBalancerListener(ctx context.Context, lbID string, l LBListenerSpec, policies []LBPolicySpec) (*LBListenerRef, error) {
	start := time.Now()
	res, err := c.inner.CreateLoadBalancerListener(ctx, lbID, l, policies)
	recordCall("CreateLoadBalancerListener", start, err)
	return res, err
}

func (c *InstrumentedClient) UpdateLoadBalancerListener(ctx context.Context, lbID, listenerID string, l LBListenerSpec) error {
	start := time.Now()
	err := c.inner.UpdateLoadBalancerListener(ctx, lbID, listenerID, l)
	recordCall("UpdateLoadBalancerListener", start, err)
	return err
}

func (c *InstrumentedClient) DeleteLoadBalancerListener(ctx context.Context, lbID, listenerID string) error {
	start := time.Now()
	err := c.inner.DeleteLoadBalancerListener(ctx, lbID, listenerID)
	recordCall("DeleteLoadBalancerListener", start, err)
	return err
}

func (c *InstrumentedClient) CreateLoadBalancerListenerPolicy(ctx context.Context, lbID, listenerID string, p LBPolicySpec) (*LBPolicyRef, error) {
	start := time.Now()
	res, err := c.inner.CreateLoadBalancerListenerPolicy(ctx, lbID, listenerID, p)
	recordCall("CreateLoadBalancerListenerPolicy", start, err)
	return res, err
}

func (c *InstrumentedClient) DeleteLoadBalancerListenerPolicy(ctx context.Context, lbID, listenerID, policyID string) error {
	start := time.Now()
	err := c.inner.DeleteLoadBalancerListenerPolicy(ctx, lbID, listenerID, policyID)
	recordCall("DeleteLoadBalancerListenerPolicy", start, err)
	return err
}

func (c *InstrumentedClient) AttachLoadBalancerSecurityGroup(ctx context.Context, lbID, sgID string) error {
	start := time.Now()
	err := c.inner.AttachLoadBalancerSecurityGroup(ctx, lbID, sgID)
	recordCall("AttachLoadBalancerSecurityGroup", start, err)
	return err
}

func (c *InstrumentedClient) DetachLoadBalancerSecurityGroup(ctx context.Context, lbID, sgID string) error {
	start := time.Now()
	err := c.inner.DetachLoadBalancerSecurityGroup(ctx, lbID, sgID)
	recordCall("DetachLoadBalancerSecurityGroup", start, err)
	return err
}
