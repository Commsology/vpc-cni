package vpc

import (
	"context"
	"fmt"
	"sync"
)

// MockClient implements Client for testing.
// Each method can be overridden via function fields.
type MockClient struct {
	mu sync.Mutex

	// Call tracking
	Calls map[string]int

	// Subnet operations
	CreateSubnetFn func(ctx context.Context, opts CreateSubnetOptions) (*Subnet, error)
	GetSubnetFn    func(ctx context.Context, subnetID string) (*Subnet, error)
	DeleteSubnetFn func(ctx context.Context, subnetID string) error

	// VNI operations
	CreateVNIFn              func(ctx context.Context, opts CreateVNIOptions) (*VNI, error)
	GetVNIFn                 func(ctx context.Context, vniID string) (*VNI, error)
	GetVNIByNameFn           func(ctx context.Context, name string) (*VNI, error)
	UpdateVNIFn              func(ctx context.Context, vniID, name string) (*VNI, error)
	AttachVNISecurityGroupFn func(ctx context.Context, vniID, sgID string) error
	DetachVNISecurityGroupFn func(ctx context.Context, vniID, sgID string) error
	DeleteVNIFn              func(ctx context.Context, vniID string) error
	ListVNIsByTagFn          func(ctx context.Context, clusterID, namespace, vmName string) ([]VNI, error)

	// VLAN Attachment operations
	CreateVLANAttachmentFn               func(ctx context.Context, opts CreateVLANAttachmentOptions) (*VLANAttachment, error)
	CreateVMAttachmentFn                 func(ctx context.Context, opts CreateVMAttachmentOptions) (*VMAttachmentResult, error)
	CreateVLANAttachmentForExistingVNIFn func(ctx context.Context, opts CreateVLANAttachmentForExistingVNIOptions) (*VMAttachmentResult, error)
	DeleteVLANAttachmentFn               func(ctx context.Context, bmServerID, attachmentID string) error
	ListVLANAttachmentsFn                func(ctx context.Context, bmServerID string) ([]VLANAttachment, error)

	// Floating IP operations
	CreateFloatingIPFn func(ctx context.Context, opts CreateFloatingIPOptions) (*FloatingIP, error)
	GetFloatingIPFn    func(ctx context.Context, fipID string) (*FloatingIP, error)
	UpdateFloatingIPFn func(ctx context.Context, fipID string, opts UpdateFloatingIPOptions) (*FloatingIP, error)
	DeleteFloatingIPFn func(ctx context.Context, fipID string) error

	// VPN operations
	CreateVPNGatewayFn           func(ctx context.Context, opts CreateVPNGatewayOptions) (*VPNGateway, error)
	GetVPNGatewayFn              func(ctx context.Context, gatewayID string) (*VPNGateway, error)
	ListVPNGatewaysFn            func(ctx context.Context) ([]VPNGateway, error)
	DeleteVPNGatewayFn           func(ctx context.Context, gatewayID string) error
	CreateVPNConnectionFn        func(ctx context.Context, gatewayID string, opts CreateVPNConnectionOptions) (*VPNConnection, error)
	ListVPNConnectionsFn         func(ctx context.Context, gatewayID string) ([]VPNConnection, error)
	SetVPNConnectionAdminStateFn func(ctx context.Context, gatewayID, connectionID string, up bool) (*VPNConnection, error)
	SetVPNConnectionPSKFn        func(ctx context.Context, gatewayID, connectionID, psk string) (*VPNConnection, error)
	DeleteVPNConnectionFn        func(ctx context.Context, gatewayID, connectionID string) error

	// Subnet listing
	ListSubnetsFn func(ctx context.Context, vpcID string) ([]Subnet, error)

	// Tag operations
	ListAttachedTagsFn func(ctx context.Context, crn string) ([]string, error)
	AttachTagsFn       func(ctx context.Context, crn string, tags []string) error
	DetachTenantTagFn  func(ctx context.Context, crn, tenant string) error

	// Floating IP listing
	ListFloatingIPsFn func(ctx context.Context) ([]FloatingIP, error)

	// Routing Table operations
	ListRoutingTablesFn  func(ctx context.Context, vpcID string) ([]RoutingTable, error)
	GetRoutingTableFn    func(ctx context.Context, vpcID, routingTableID string) (*RoutingTable, error)
	CreateRoutingTableFn func(ctx context.Context, vpcID string, opts CreateRoutingTableOptions) (*RoutingTable, error)
	DeleteRoutingTableFn func(ctx context.Context, vpcID, routingTableID string) error

	// Route operations
	ListRoutesFn  func(ctx context.Context, vpcID, routingTableID string) ([]Route, error)
	CreateRouteFn func(ctx context.Context, vpcID, routingTableID string, opts CreateRouteOptions) (*Route, error)
	DeleteRouteFn func(ctx context.Context, vpcID, routingTableID, routeID string) error
	UpdateRouteFn func(ctx context.Context, vpcID, routingTableID, routeID string, opts UpdateRouteOptions) (*Route, error)

	// Subnet Reserved IP operations
	ListSubnetReservedIPsFn func(ctx context.Context, subnetID string) ([]ReservedIP, error)

	// PCI allowed VLAN operations
	EnsurePCIAllowedVLANFn func(ctx context.Context, bmServerID string, vlanID int64) error

	// Bare Metal Server operations
	ListBareMetalServersFn func(ctx context.Context, vpcID string) ([]BareMetalServerInfo, error)

	// PAR operations
	CreatePublicAddressRangeFn   func(ctx context.Context, opts CreatePublicAddressRangeOptions) (*PublicAddressRange, error)
	GetPublicAddressRangeFn      func(ctx context.Context, parID string) (*PublicAddressRange, error)
	ListPublicAddressRangesFn    func(ctx context.Context, vpcID string) ([]PublicAddressRange, error)
	ListAllPublicAddressRangesFn func(ctx context.Context) ([]PublicAddressRange, error)
	DeletePublicAddressRangeFn   func(ctx context.Context, parID string) error

	// Security group operations
	ListSecurityGroupsFn      func(ctx context.Context, vpcID string) ([]SecurityGroup, error)
	GetSecurityGroupFn        func(ctx context.Context, sgID string) (*SecurityGroup, error)
	ListSecurityGroupRulesFn  func(ctx context.Context, sgID string) ([]SecurityGroupRule, error)
	CreateSecurityGroupFn     func(ctx context.Context, opts CreateSecurityGroupOptions) (*SecurityGroup, error)
	DeleteSecurityGroupFn     func(ctx context.Context, sgID string) error
	CreateSecurityGroupRuleFn func(ctx context.Context, sgID string, rule SecurityGroupRule) (*SecurityGroupRule, error)
	DeleteSecurityGroupRuleFn func(ctx context.Context, sgID, ruleID string) error

	// Load balancers
	ListLoadBalancersFn                func(ctx context.Context) ([]LoadBalancer, error)
	GetLoadBalancerFn                  func(ctx context.Context, id string) (*LoadBalancer, error)
	CreateLoadBalancerFn               func(ctx context.Context, o CreateLoadBalancerOptions) (*LoadBalancer, error)
	DeleteLoadBalancerFn               func(ctx context.Context, id string) error
	CreateLoadBalancerPoolFn           func(ctx context.Context, lbID string, p LBPoolSpec) (*LBPoolRef, error)
	UpdateLoadBalancerPoolFn           func(ctx context.Context, lbID, poolID string, p LBPoolSpec) error
	DeleteLoadBalancerPoolFn           func(ctx context.Context, lbID, poolID string) error
	ReplaceLoadBalancerPoolMembersFn   func(ctx context.Context, lbID, poolID string, m []LBMemberSpec, weighted bool) error
	ListLoadBalancerPoolMembersFn      func(ctx context.Context, lbID, poolID string) ([]LBMemberState, error)
	CreateLoadBalancerListenerFn       func(ctx context.Context, lbID string, l LBListenerSpec, policies []LBPolicySpec) (*LBListenerRef, error)
	UpdateLoadBalancerListenerFn       func(ctx context.Context, lbID, listenerID string, l LBListenerSpec) error
	DeleteLoadBalancerListenerFn       func(ctx context.Context, lbID, listenerID string) error
	CreateLoadBalancerListenerPolicyFn func(ctx context.Context, lbID, listenerID string, p LBPolicySpec) (*LBPolicyRef, error)
	DeleteLoadBalancerListenerPolicyFn func(ctx context.Context, lbID, listenerID, policyID string) error
	AttachLoadBalancerSecurityGroupFn  func(ctx context.Context, lbID, sgID string) error
	DetachLoadBalancerSecurityGroupFn  func(ctx context.Context, lbID, sgID string) error

	// Network ACL read operations
	ListNetworkACLsFn     func(ctx context.Context, vpcID string) ([]NetworkACL, error)
	GetNetworkACLFn       func(ctx context.Context, aclID string) (*NetworkACL, error)
	ListNetworkACLRulesFn func(ctx context.Context, aclID string) ([]NetworkACLRule, error)

	// VPC operations (ExtendedClient)
	ListVPCsFn func(ctx context.Context) ([]VPC, error)
	GetVPCFn   func(ctx context.Context, vpcID string) (*VPC, error)

	// Zone operations (ExtendedClient)
	ListZonesFn func(ctx context.Context, region string) ([]Zone, error)

	// VNI list all (ExtendedClient)
	ListVNIsFn func(ctx context.Context) ([]VNI, error)

	// Public Gateway operations (ExtendedClient)
	ListPublicGatewaysFn func(ctx context.Context, vpcID string) ([]PublicGateway, error)

	// Address Prefix operations (ExtendedClient)
	ListVPCAddressPrefixesFn func(ctx context.Context, vpcID string) ([]AddressPrefix, error)
	CreateVPCAddressPrefixFn func(ctx context.Context, opts CreateAddressPrefixOptions) (*AddressPrefix, error)
}

// NewMockClient creates a new MockClient with default error implementations.
func NewMockClient() *MockClient {
	return &MockClient{
		Calls: make(map[string]int),
	}
}

func (m *MockClient) trackCall(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Calls[name]++
}

// CallCount returns the number of times a method was called.
func (m *MockClient) CallCount(name string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Calls[name]
}

// Subnet operations
func (m *MockClient) CreateSubnet(ctx context.Context, opts CreateSubnetOptions) (*Subnet, error) {
	m.trackCall("CreateSubnet")
	if m.CreateSubnetFn != nil {
		return m.CreateSubnetFn(ctx, opts)
	}
	return nil, fmt.Errorf("CreateSubnet not configured in mock")
}

func (m *MockClient) GetSubnet(ctx context.Context, subnetID string) (*Subnet, error) {
	m.trackCall("GetSubnet")
	if m.GetSubnetFn != nil {
		return m.GetSubnetFn(ctx, subnetID)
	}
	return nil, fmt.Errorf("GetSubnet not configured in mock")
}

func (m *MockClient) DeleteSubnet(ctx context.Context, subnetID string) error {
	m.trackCall("DeleteSubnet")
	if m.DeleteSubnetFn != nil {
		return m.DeleteSubnetFn(ctx, subnetID)
	}
	return fmt.Errorf("DeleteSubnet not configured in mock")
}

// VNI operations
func (m *MockClient) CreateVNI(ctx context.Context, opts CreateVNIOptions) (*VNI, error) {
	m.trackCall("CreateVNI")
	if m.CreateVNIFn != nil {
		return m.CreateVNIFn(ctx, opts)
	}
	return nil, fmt.Errorf("CreateVNI not configured in mock")
}

func (m *MockClient) GetVNI(ctx context.Context, vniID string) (*VNI, error) {
	m.trackCall("GetVNI")
	if m.GetVNIFn != nil {
		return m.GetVNIFn(ctx, vniID)
	}
	return nil, fmt.Errorf("GetVNI not configured in mock")
}

func (m *MockClient) GetVNIByName(ctx context.Context, name string) (*VNI, error) {
	m.trackCall("GetVNIByName")
	if m.GetVNIByNameFn != nil {
		return m.GetVNIByNameFn(ctx, name)
	}
	return nil, nil // default: not found
}

func (m *MockClient) UpdateVNI(ctx context.Context, vniID, name string) (*VNI, error) {
	m.trackCall("UpdateVNI")
	if m.UpdateVNIFn != nil {
		return m.UpdateVNIFn(ctx, vniID, name)
	}
	return nil, fmt.Errorf("UpdateVNI not configured in mock")
}

func (m *MockClient) AttachVNISecurityGroup(ctx context.Context, vniID, sgID string) error {
	m.trackCall("AttachVNISecurityGroup")
	if m.AttachVNISecurityGroupFn != nil {
		return m.AttachVNISecurityGroupFn(ctx, vniID, sgID)
	}
	return fmt.Errorf("AttachVNISecurityGroup not configured in mock")
}

func (m *MockClient) DetachVNISecurityGroup(ctx context.Context, vniID, sgID string) error {
	m.trackCall("DetachVNISecurityGroup")
	if m.DetachVNISecurityGroupFn != nil {
		return m.DetachVNISecurityGroupFn(ctx, vniID, sgID)
	}
	return fmt.Errorf("DetachVNISecurityGroup not configured in mock")
}

func (m *MockClient) DeleteVNI(ctx context.Context, vniID string) error {
	m.trackCall("DeleteVNI")
	if m.DeleteVNIFn != nil {
		return m.DeleteVNIFn(ctx, vniID)
	}
	return fmt.Errorf("DeleteVNI not configured in mock")
}

func (m *MockClient) ListVNIsByTag(ctx context.Context, clusterID, namespace, vmName string) ([]VNI, error) {
	m.trackCall("ListVNIsByTag")
	if m.ListVNIsByTagFn != nil {
		return m.ListVNIsByTagFn(ctx, clusterID, namespace, vmName)
	}
	return nil, fmt.Errorf("ListVNIsByTag not configured in mock")
}

// VLAN Attachment operations
func (m *MockClient) CreateVLANAttachment(ctx context.Context, opts CreateVLANAttachmentOptions) (*VLANAttachment, error) {
	m.trackCall("CreateVLANAttachment")
	if m.CreateVLANAttachmentFn != nil {
		return m.CreateVLANAttachmentFn(ctx, opts)
	}
	return nil, fmt.Errorf("CreateVLANAttachment not configured in mock")
}

func (m *MockClient) CreateVMAttachment(ctx context.Context, opts CreateVMAttachmentOptions) (*VMAttachmentResult, error) {
	m.trackCall("CreateVMAttachment")
	if m.CreateVMAttachmentFn != nil {
		return m.CreateVMAttachmentFn(ctx, opts)
	}
	return nil, fmt.Errorf("CreateVMAttachment not configured in mock")
}

func (m *MockClient) CreateVLANAttachmentForExistingVNI(ctx context.Context, opts CreateVLANAttachmentForExistingVNIOptions) (*VMAttachmentResult, error) {
	m.trackCall("CreateVLANAttachmentForExistingVNI")
	if m.CreateVLANAttachmentForExistingVNIFn != nil {
		return m.CreateVLANAttachmentForExistingVNIFn(ctx, opts)
	}
	return nil, fmt.Errorf("CreateVLANAttachmentForExistingVNI not configured in mock")
}

func (m *MockClient) DeleteVLANAttachment(ctx context.Context, bmServerID, attachmentID string) error {
	m.trackCall("DeleteVLANAttachment")
	if m.DeleteVLANAttachmentFn != nil {
		return m.DeleteVLANAttachmentFn(ctx, bmServerID, attachmentID)
	}
	return fmt.Errorf("DeleteVLANAttachment not configured in mock")
}

func (m *MockClient) ListVLANAttachments(ctx context.Context, bmServerID string) ([]VLANAttachment, error) {
	m.trackCall("ListVLANAttachments")
	if m.ListVLANAttachmentsFn != nil {
		return m.ListVLANAttachmentsFn(ctx, bmServerID)
	}
	return nil, nil // default: none exist
}

// Floating IP operations
func (m *MockClient) CreateFloatingIP(ctx context.Context, opts CreateFloatingIPOptions) (*FloatingIP, error) {
	m.trackCall("CreateFloatingIP")
	if m.CreateFloatingIPFn != nil {
		return m.CreateFloatingIPFn(ctx, opts)
	}
	return nil, fmt.Errorf("CreateFloatingIP not configured in mock")
}

func (m *MockClient) GetFloatingIP(ctx context.Context, fipID string) (*FloatingIP, error) {
	m.trackCall("GetFloatingIP")
	if m.GetFloatingIPFn != nil {
		return m.GetFloatingIPFn(ctx, fipID)
	}
	return nil, fmt.Errorf("GetFloatingIP not configured in mock")
}

func (m *MockClient) UpdateFloatingIP(ctx context.Context, fipID string, opts UpdateFloatingIPOptions) (*FloatingIP, error) {
	m.trackCall("UpdateFloatingIP")
	if m.UpdateFloatingIPFn != nil {
		return m.UpdateFloatingIPFn(ctx, fipID, opts)
	}
	return nil, fmt.Errorf("UpdateFloatingIP not configured in mock")
}

func (m *MockClient) DeleteFloatingIP(ctx context.Context, fipID string) error {
	m.trackCall("DeleteFloatingIP")
	if m.DeleteFloatingIPFn != nil {
		return m.DeleteFloatingIPFn(ctx, fipID)
	}
	return fmt.Errorf("DeleteFloatingIP not configured in mock")
}

// Subnet listing
func (m *MockClient) ListSubnets(ctx context.Context, vpcID string) ([]Subnet, error) {
	m.trackCall("ListSubnets")
	if m.ListSubnetsFn != nil {
		return m.ListSubnetsFn(ctx, vpcID)
	}
	return nil, nil // default: none exist
}

// Floating IP listing
func (m *MockClient) ListFloatingIPs(ctx context.Context) ([]FloatingIP, error) {
	m.trackCall("ListFloatingIPs")
	if m.ListFloatingIPsFn != nil {
		return m.ListFloatingIPsFn(ctx)
	}
	return nil, nil // default: none exist
}

// Tag operations
func (m *MockClient) ListAttachedTags(ctx context.Context, crn string) ([]string, error) {
	m.trackCall("ListAttachedTags")
	if m.ListAttachedTagsFn != nil {
		return m.ListAttachedTagsFn(ctx, crn)
	}
	return nil, nil
}

func (m *MockClient) DetachTenantTag(ctx context.Context, crn, tenant string) error {
	m.trackCall("DetachTenantTag")
	if m.DetachTenantTagFn != nil {
		return m.DetachTenantTagFn(ctx, crn, tenant)
	}
	return nil
}

func (m *MockClient) AttachTags(ctx context.Context, crn string, tags []string) error {
	m.trackCall("AttachTags")
	if m.AttachTagsFn != nil {
		return m.AttachTagsFn(ctx, crn, tags)
	}
	return nil
}

// Routing Table operations
func (m *MockClient) ListRoutingTables(ctx context.Context, vpcID string) ([]RoutingTable, error) {
	m.trackCall("ListRoutingTables")
	if m.ListRoutingTablesFn != nil {
		return m.ListRoutingTablesFn(ctx, vpcID)
	}
	return nil, fmt.Errorf("ListRoutingTables not configured in mock")
}

func (m *MockClient) GetRoutingTable(ctx context.Context, vpcID, routingTableID string) (*RoutingTable, error) {
	m.trackCall("GetRoutingTable")
	if m.GetRoutingTableFn != nil {
		return m.GetRoutingTableFn(ctx, vpcID, routingTableID)
	}
	return nil, fmt.Errorf("GetRoutingTable not configured in mock")
}

func (m *MockClient) CreateRoutingTable(ctx context.Context, vpcID string, opts CreateRoutingTableOptions) (*RoutingTable, error) {
	m.trackCall("CreateRoutingTable")
	if m.CreateRoutingTableFn != nil {
		return m.CreateRoutingTableFn(ctx, vpcID, opts)
	}
	return nil, fmt.Errorf("CreateRoutingTable not configured in mock")
}

func (m *MockClient) DeleteRoutingTable(ctx context.Context, vpcID, routingTableID string) error {
	m.trackCall("DeleteRoutingTable")
	if m.DeleteRoutingTableFn != nil {
		return m.DeleteRoutingTableFn(ctx, vpcID, routingTableID)
	}
	return fmt.Errorf("DeleteRoutingTable not configured in mock")
}

// Route operations
func (m *MockClient) ListRoutes(ctx context.Context, vpcID, routingTableID string) ([]Route, error) {
	m.trackCall("ListRoutes")
	if m.ListRoutesFn != nil {
		return m.ListRoutesFn(ctx, vpcID, routingTableID)
	}
	return nil, fmt.Errorf("ListRoutes not configured in mock")
}

func (m *MockClient) CreateRoute(ctx context.Context, vpcID, routingTableID string, opts CreateRouteOptions) (*Route, error) {
	m.trackCall("CreateRoute")
	if m.CreateRouteFn != nil {
		return m.CreateRouteFn(ctx, vpcID, routingTableID, opts)
	}
	return nil, fmt.Errorf("CreateRoute not configured in mock")
}

func (m *MockClient) DeleteRoute(ctx context.Context, vpcID, routingTableID, routeID string) error {
	m.trackCall("DeleteRoute")
	if m.DeleteRouteFn != nil {
		return m.DeleteRouteFn(ctx, vpcID, routingTableID, routeID)
	}
	return fmt.Errorf("DeleteRoute not configured in mock")
}

func (m *MockClient) UpdateRoute(ctx context.Context, vpcID, routingTableID, routeID string, opts UpdateRouteOptions) (*Route, error) {
	m.trackCall("UpdateRoute")
	if m.UpdateRouteFn != nil {
		return m.UpdateRouteFn(ctx, vpcID, routingTableID, routeID, opts)
	}
	return nil, fmt.Errorf("UpdateRoute not configured in mock")
}

// Subnet Reserved IP operations
func (m *MockClient) ListSubnetReservedIPs(ctx context.Context, subnetID string) ([]ReservedIP, error) {
	m.trackCall("ListSubnetReservedIPs")
	if m.ListSubnetReservedIPsFn != nil {
		return m.ListSubnetReservedIPsFn(ctx, subnetID)
	}
	return nil, fmt.Errorf("ListSubnetReservedIPs not configured in mock")
}

// PCI allowed VLAN operations
func (m *MockClient) EnsurePCIAllowedVLAN(ctx context.Context, bmServerID string, vlanID int64) error {
	m.trackCall("EnsurePCIAllowedVLAN")
	if m.EnsurePCIAllowedVLANFn != nil {
		return m.EnsurePCIAllowedVLANFn(ctx, bmServerID, vlanID)
	}
	return nil // Default: no-op (VLAN already allowed)
}

// Bare Metal Server operations
func (m *MockClient) ListBareMetalServers(ctx context.Context, vpcID string) ([]BareMetalServerInfo, error) {
	m.trackCall("ListBareMetalServers")
	if m.ListBareMetalServersFn != nil {
		return m.ListBareMetalServersFn(ctx, vpcID)
	}
	return nil, fmt.Errorf("ListBareMetalServers not configured in mock")
}

// PAR operations
func (m *MockClient) CreatePublicAddressRange(ctx context.Context, opts CreatePublicAddressRangeOptions) (*PublicAddressRange, error) {
	m.trackCall("CreatePublicAddressRange")
	if m.CreatePublicAddressRangeFn != nil {
		return m.CreatePublicAddressRangeFn(ctx, opts)
	}
	return nil, fmt.Errorf("CreatePublicAddressRange not configured in mock")
}

func (m *MockClient) GetPublicAddressRange(ctx context.Context, parID string) (*PublicAddressRange, error) {
	m.trackCall("GetPublicAddressRange")
	if m.GetPublicAddressRangeFn != nil {
		return m.GetPublicAddressRangeFn(ctx, parID)
	}
	return nil, fmt.Errorf("GetPublicAddressRange not configured in mock")
}

func (m *MockClient) ListPublicAddressRanges(ctx context.Context, vpcID string) ([]PublicAddressRange, error) {
	m.trackCall("ListPublicAddressRanges")
	if m.ListPublicAddressRangesFn != nil {
		return m.ListPublicAddressRangesFn(ctx, vpcID)
	}
	return nil, fmt.Errorf("ListPublicAddressRanges not configured in mock")
}

func (m *MockClient) ListAllPublicAddressRanges(ctx context.Context) ([]PublicAddressRange, error) {
	m.trackCall("ListAllPublicAddressRanges")
	if m.ListAllPublicAddressRangesFn != nil {
		return m.ListAllPublicAddressRangesFn(ctx)
	}
	return nil, fmt.Errorf("ListAllPublicAddressRanges not configured in mock")
}

func (m *MockClient) DeletePublicAddressRange(ctx context.Context, parID string) error {
	m.trackCall("DeletePublicAddressRange")
	if m.DeletePublicAddressRangeFn != nil {
		return m.DeletePublicAddressRangeFn(ctx, parID)
	}
	return fmt.Errorf("DeletePublicAddressRange not configured in mock")
}

// Security group read operations
func (m *MockClient) ListSecurityGroups(ctx context.Context, vpcID string) ([]SecurityGroup, error) {
	m.trackCall("ListSecurityGroups")
	if m.ListSecurityGroupsFn != nil {
		return m.ListSecurityGroupsFn(ctx, vpcID)
	}
	return nil, fmt.Errorf("ListSecurityGroups not configured in mock")
}

func (m *MockClient) GetSecurityGroup(ctx context.Context, sgID string) (*SecurityGroup, error) {
	m.trackCall("GetSecurityGroup")
	if m.GetSecurityGroupFn != nil {
		return m.GetSecurityGroupFn(ctx, sgID)
	}
	return nil, fmt.Errorf("GetSecurityGroup not configured in mock")
}

func (m *MockClient) ListSecurityGroupRules(ctx context.Context, sgID string) ([]SecurityGroupRule, error) {
	m.trackCall("ListSecurityGroupRules")
	if m.ListSecurityGroupRulesFn != nil {
		return m.ListSecurityGroupRulesFn(ctx, sgID)
	}
	return nil, fmt.Errorf("ListSecurityGroupRules not configured in mock")
}

// Network ACL read operations
func (m *MockClient) ListNetworkACLs(ctx context.Context, vpcID string) ([]NetworkACL, error) {
	m.trackCall("ListNetworkACLs")
	if m.ListNetworkACLsFn != nil {
		return m.ListNetworkACLsFn(ctx, vpcID)
	}
	return nil, fmt.Errorf("ListNetworkACLs not configured in mock")
}

func (m *MockClient) GetNetworkACL(ctx context.Context, aclID string) (*NetworkACL, error) {
	m.trackCall("GetNetworkACL")
	if m.GetNetworkACLFn != nil {
		return m.GetNetworkACLFn(ctx, aclID)
	}
	return nil, fmt.Errorf("GetNetworkACL not configured in mock")
}

func (m *MockClient) ListNetworkACLRules(ctx context.Context, aclID string) ([]NetworkACLRule, error) {
	m.trackCall("ListNetworkACLRules")
	if m.ListNetworkACLRulesFn != nil {
		return m.ListNetworkACLRulesFn(ctx, aclID)
	}
	return nil, fmt.Errorf("ListNetworkACLRules not configured in mock")
}

// VPC operations (ExtendedClient)
func (m *MockClient) ListVPCs(ctx context.Context) ([]VPC, error) {
	m.trackCall("ListVPCs")
	if m.ListVPCsFn != nil {
		return m.ListVPCsFn(ctx)
	}
	return nil, fmt.Errorf("ListVPCs not configured in mock")
}

func (m *MockClient) GetVPC(ctx context.Context, vpcID string) (*VPC, error) {
	m.trackCall("GetVPC")
	if m.GetVPCFn != nil {
		return m.GetVPCFn(ctx, vpcID)
	}
	return nil, fmt.Errorf("GetVPC not configured in mock")
}

// Zone operations (ExtendedClient)
func (m *MockClient) ListZones(ctx context.Context, region string) ([]Zone, error) {
	m.trackCall("ListZones")
	if m.ListZonesFn != nil {
		return m.ListZonesFn(ctx, region)
	}
	return nil, fmt.Errorf("ListZones not configured in mock")
}

// VNILister (ExtendedClient)
func (m *MockClient) ListVNIs(ctx context.Context) ([]VNI, error) {
	m.trackCall("ListVNIs")
	if m.ListVNIsFn != nil {
		return m.ListVNIsFn(ctx)
	}
	return nil, fmt.Errorf("ListVNIs not configured in mock")
}

// Public Gateway operations (ExtendedClient)
func (m *MockClient) ListPublicGateways(ctx context.Context, vpcID string) ([]PublicGateway, error) {
	m.trackCall("ListPublicGateways")
	if m.ListPublicGatewaysFn != nil {
		return m.ListPublicGatewaysFn(ctx, vpcID)
	}
	return nil, fmt.Errorf("ListPublicGateways not configured in mock")
}

// Address Prefix operations (ExtendedClient)
func (m *MockClient) ListVPCAddressPrefixes(ctx context.Context, vpcID string) ([]AddressPrefix, error) {
	m.trackCall("ListVPCAddressPrefixes")
	if m.ListVPCAddressPrefixesFn != nil {
		return m.ListVPCAddressPrefixesFn(ctx, vpcID)
	}
	return nil, fmt.Errorf("ListVPCAddressPrefixes not configured in mock")
}

func (m *MockClient) CreateVPCAddressPrefix(ctx context.Context, opts CreateAddressPrefixOptions) (*AddressPrefix, error) {
	m.trackCall("CreateVPCAddressPrefix")
	if m.CreateVPCAddressPrefixFn != nil {
		return m.CreateVPCAddressPrefixFn(ctx, opts)
	}
	return nil, fmt.Errorf("CreateVPCAddressPrefix not configured in mock")
}

// Compile-time interface check
var _ Client = (*MockClient)(nil)
var _ ExtendedClient = (*MockClient)(nil)

func (m *MockClient) CreateVPNGateway(ctx context.Context, opts CreateVPNGatewayOptions) (*VPNGateway, error) {
	m.trackCall("CreateVPNGateway")
	if m.CreateVPNGatewayFn != nil {
		return m.CreateVPNGatewayFn(ctx, opts)
	}
	return nil, fmt.Errorf("CreateVPNGateway not configured in mock")
}

func (m *MockClient) GetVPNGateway(ctx context.Context, gatewayID string) (*VPNGateway, error) {
	m.trackCall("GetVPNGateway")
	if m.GetVPNGatewayFn != nil {
		return m.GetVPNGatewayFn(ctx, gatewayID)
	}
	return nil, fmt.Errorf("GetVPNGateway not configured in mock")
}

func (m *MockClient) ListVPNGateways(ctx context.Context) ([]VPNGateway, error) {
	m.trackCall("ListVPNGateways")
	if m.ListVPNGatewaysFn != nil {
		return m.ListVPNGatewaysFn(ctx)
	}
	return nil, fmt.Errorf("ListVPNGateways not configured in mock")
}

func (m *MockClient) DeleteVPNGateway(ctx context.Context, gatewayID string) error {
	m.trackCall("DeleteVPNGateway")
	if m.DeleteVPNGatewayFn != nil {
		return m.DeleteVPNGatewayFn(ctx, gatewayID)
	}
	return fmt.Errorf("DeleteVPNGateway not configured in mock")
}

func (m *MockClient) CreateVPNConnection(ctx context.Context, gatewayID string, opts CreateVPNConnectionOptions) (*VPNConnection, error) {
	m.trackCall("CreateVPNConnection")
	if m.CreateVPNConnectionFn != nil {
		return m.CreateVPNConnectionFn(ctx, gatewayID, opts)
	}
	return nil, fmt.Errorf("CreateVPNConnection not configured in mock")
}

func (m *MockClient) ListVPNConnections(ctx context.Context, gatewayID string) ([]VPNConnection, error) {
	m.trackCall("ListVPNConnections")
	if m.ListVPNConnectionsFn != nil {
		return m.ListVPNConnectionsFn(ctx, gatewayID)
	}
	return nil, fmt.Errorf("ListVPNConnections not configured in mock")
}

func (m *MockClient) SetVPNConnectionPSK(ctx context.Context, gatewayID, connectionID, psk string) (*VPNConnection, error) {
	m.trackCall("SetVPNConnectionPSK")
	if m.SetVPNConnectionPSKFn != nil {
		return m.SetVPNConnectionPSKFn(ctx, gatewayID, connectionID, psk)
	}
	return nil, fmt.Errorf("SetVPNConnectionPSK not configured in mock")
}

func (m *MockClient) SetVPNConnectionAdminState(ctx context.Context, gatewayID, connectionID string, up bool) (*VPNConnection, error) {
	m.trackCall("SetVPNConnectionAdminState")
	if m.SetVPNConnectionAdminStateFn != nil {
		return m.SetVPNConnectionAdminStateFn(ctx, gatewayID, connectionID, up)
	}
	return nil, fmt.Errorf("SetVPNConnectionAdminState not configured in mock")
}

func (m *MockClient) DeleteVPNConnection(ctx context.Context, gatewayID, connectionID string) error {
	m.trackCall("DeleteVPNConnection")
	if m.DeleteVPNConnectionFn != nil {
		return m.DeleteVPNConnectionFn(ctx, gatewayID, connectionID)
	}
	return fmt.Errorf("DeleteVPNConnection not configured in mock")
}

func (m *MockClient) CreateSecurityGroup(ctx context.Context, opts CreateSecurityGroupOptions) (*SecurityGroup, error) {
	m.trackCall("CreateSecurityGroup")
	if m.CreateSecurityGroupFn != nil {
		return m.CreateSecurityGroupFn(ctx, opts)
	}
	return nil, fmt.Errorf("CreateSecurityGroup not configured in mock")
}

func (m *MockClient) DeleteSecurityGroup(ctx context.Context, sgID string) error {
	m.trackCall("DeleteSecurityGroup")
	if m.DeleteSecurityGroupFn != nil {
		return m.DeleteSecurityGroupFn(ctx, sgID)
	}
	return fmt.Errorf("DeleteSecurityGroup not configured in mock")
}

func (m *MockClient) CreateSecurityGroupRule(ctx context.Context, sgID string, rule SecurityGroupRule) (*SecurityGroupRule, error) {
	m.trackCall("CreateSecurityGroupRule")
	if m.CreateSecurityGroupRuleFn != nil {
		return m.CreateSecurityGroupRuleFn(ctx, sgID, rule)
	}
	return nil, fmt.Errorf("CreateSecurityGroupRule not configured in mock")
}

func (m *MockClient) DeleteSecurityGroupRule(ctx context.Context, sgID, ruleID string) error {
	m.trackCall("DeleteSecurityGroupRule")
	if m.DeleteSecurityGroupRuleFn != nil {
		return m.DeleteSecurityGroupRuleFn(ctx, sgID, ruleID)
	}
	return fmt.Errorf("DeleteSecurityGroupRule not configured in mock")
}

// ── Load balancers ──

func (m *MockClient) ListLoadBalancers(ctx context.Context) ([]LoadBalancer, error) {
	m.trackCall("ListLoadBalancers")
	if m.ListLoadBalancersFn != nil {
		return m.ListLoadBalancersFn(ctx)
	}
	return nil, nil
}

func (m *MockClient) GetLoadBalancer(ctx context.Context, id string) (*LoadBalancer, error) {
	m.trackCall("GetLoadBalancer")
	if m.GetLoadBalancerFn != nil {
		return m.GetLoadBalancerFn(ctx, id)
	}
	return nil, nil
}

func (m *MockClient) CreateLoadBalancer(ctx context.Context, o CreateLoadBalancerOptions) (*LoadBalancer, error) {
	m.trackCall("CreateLoadBalancer")
	if m.CreateLoadBalancerFn != nil {
		return m.CreateLoadBalancerFn(ctx, o)
	}
	return nil, nil
}

func (m *MockClient) DeleteLoadBalancer(ctx context.Context, id string) error {
	m.trackCall("DeleteLoadBalancer")
	if m.DeleteLoadBalancerFn != nil {
		return m.DeleteLoadBalancerFn(ctx, id)
	}
	return nil
}

func (m *MockClient) CreateLoadBalancerPool(ctx context.Context, lbID string, p LBPoolSpec) (*LBPoolRef, error) {
	m.trackCall("CreateLoadBalancerPool")
	if m.CreateLoadBalancerPoolFn != nil {
		return m.CreateLoadBalancerPoolFn(ctx, lbID, p)
	}
	return nil, nil
}

func (m *MockClient) UpdateLoadBalancerPool(ctx context.Context, lbID, poolID string, p LBPoolSpec) error {
	m.trackCall("UpdateLoadBalancerPool")
	if m.UpdateLoadBalancerPoolFn != nil {
		return m.UpdateLoadBalancerPoolFn(ctx, lbID, poolID, p)
	}
	return nil
}

func (m *MockClient) DeleteLoadBalancerPool(ctx context.Context, lbID, poolID string) error {
	m.trackCall("DeleteLoadBalancerPool")
	if m.DeleteLoadBalancerPoolFn != nil {
		return m.DeleteLoadBalancerPoolFn(ctx, lbID, poolID)
	}
	return nil
}

func (m *MockClient) ReplaceLoadBalancerPoolMembers(ctx context.Context, lbID, poolID string, members []LBMemberSpec, weighted bool) error {
	m.trackCall("ReplaceLoadBalancerPoolMembers")
	if m.ReplaceLoadBalancerPoolMembersFn != nil {
		return m.ReplaceLoadBalancerPoolMembersFn(ctx, lbID, poolID, members, weighted)
	}
	return nil
}

func (m *MockClient) ListLoadBalancerPoolMembers(ctx context.Context, lbID, poolID string) ([]LBMemberState, error) {
	m.trackCall("ListLoadBalancerPoolMembers")
	if m.ListLoadBalancerPoolMembersFn != nil {
		return m.ListLoadBalancerPoolMembersFn(ctx, lbID, poolID)
	}
	return nil, nil
}

func (m *MockClient) CreateLoadBalancerListener(ctx context.Context, lbID string, l LBListenerSpec, policies []LBPolicySpec) (*LBListenerRef, error) {
	m.trackCall("CreateLoadBalancerListener")
	if m.CreateLoadBalancerListenerFn != nil {
		return m.CreateLoadBalancerListenerFn(ctx, lbID, l, policies)
	}
	return nil, nil
}

func (m *MockClient) UpdateLoadBalancerListener(ctx context.Context, lbID, listenerID string, l LBListenerSpec) error {
	m.trackCall("UpdateLoadBalancerListener")
	if m.UpdateLoadBalancerListenerFn != nil {
		return m.UpdateLoadBalancerListenerFn(ctx, lbID, listenerID, l)
	}
	return nil
}

func (m *MockClient) DeleteLoadBalancerListener(ctx context.Context, lbID, listenerID string) error {
	m.trackCall("DeleteLoadBalancerListener")
	if m.DeleteLoadBalancerListenerFn != nil {
		return m.DeleteLoadBalancerListenerFn(ctx, lbID, listenerID)
	}
	return nil
}

func (m *MockClient) CreateLoadBalancerListenerPolicy(ctx context.Context, lbID, listenerID string, p LBPolicySpec) (*LBPolicyRef, error) {
	m.trackCall("CreateLoadBalancerListenerPolicy")
	if m.CreateLoadBalancerListenerPolicyFn != nil {
		return m.CreateLoadBalancerListenerPolicyFn(ctx, lbID, listenerID, p)
	}
	return nil, nil
}

func (m *MockClient) DeleteLoadBalancerListenerPolicy(ctx context.Context, lbID, listenerID, policyID string) error {
	m.trackCall("DeleteLoadBalancerListenerPolicy")
	if m.DeleteLoadBalancerListenerPolicyFn != nil {
		return m.DeleteLoadBalancerListenerPolicyFn(ctx, lbID, listenerID, policyID)
	}
	return nil
}

func (m *MockClient) AttachLoadBalancerSecurityGroup(ctx context.Context, lbID, sgID string) error {
	m.trackCall("AttachLoadBalancerSecurityGroup")
	if m.AttachLoadBalancerSecurityGroupFn != nil {
		return m.AttachLoadBalancerSecurityGroupFn(ctx, lbID, sgID)
	}
	return nil
}

func (m *MockClient) DetachLoadBalancerSecurityGroup(ctx context.Context, lbID, sgID string) error {
	m.trackCall("DetachLoadBalancerSecurityGroup")
	if m.DetachLoadBalancerSecurityGroupFn != nil {
		return m.DetachLoadBalancerSecurityGroupFn(ctx, lbID, sgID)
	}
	return nil
}
