package vpc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/IBM/go-sdk-core/v5/core"
	"github.com/IBM/platform-services-go-sdk/globaltaggingv1"
	"github.com/IBM/vpc-go-sdk/vpcv1"
)

// Client defines the interface for all VPC operations used by the operator.
// This interface is the primary mock boundary for unit testing.
type Client interface {
	SubnetService
	VNIService
	VLANAttachmentService
	FloatingIPService
	BareMetalServerService
	SubnetReservedIPService
	RoutingTableService
	RouteService
	PARService
	VPNService
	LoadBalancerService
	SecurityGroupReader
	SecurityGroupWriter
	NetworkACLReader
	TagService
}

// SecurityGroupReader provides read-only access to VPC security groups and rules.
// vpcID may be empty to list all security groups in the account.
type SecurityGroupReader interface {
	ListSecurityGroups(ctx context.Context, vpcID string) ([]SecurityGroup, error)
	GetSecurityGroup(ctx context.Context, sgID string) (*SecurityGroup, error)
	ListSecurityGroupRules(ctx context.Context, sgID string) ([]SecurityGroupRule, error)
}

// SecurityGroupWriter creates and changes the security groups the firewall layer owns.
type SecurityGroupWriter interface {
	CreateSecurityGroup(ctx context.Context, opts CreateSecurityGroupOptions) (*SecurityGroup, error)
	DeleteSecurityGroup(ctx context.Context, sgID string) error
	CreateSecurityGroupRule(ctx context.Context, sgID string, rule SecurityGroupRule) (*SecurityGroupRule, error)
	DeleteSecurityGroupRule(ctx context.Context, sgID, ruleID string) error
}

// CreateSecurityGroupOptions holds the parameters for a new security group.
// Rules are created with the group, so it never exists without them.
type CreateSecurityGroupOptions struct {
	Name            string
	VPCID           string
	ResourceGroupID string
	Rules           []SecurityGroupRule
	Tags            []string
}

// NetworkACLReader provides read-only access to VPC network ACLs and rules.
// vpcID may be empty to list all network ACLs in the account.
type NetworkACLReader interface {
	ListNetworkACLs(ctx context.Context, vpcID string) ([]NetworkACL, error)
	GetNetworkACL(ctx context.Context, aclID string) (*NetworkACL, error)
	ListNetworkACLRules(ctx context.Context, aclID string) ([]NetworkACLRule, error)
}

// ExtendedClient adds VPC, zone, and other operations used by the BFF service.
type ExtendedClient interface {
	Client
	VPCService
	ZoneService
	VNILister
	PublicGatewayService
	AddressPrefixService
}

// VPCService handles listing VPCs in the account.
type VPCService interface {
	ListVPCs(ctx context.Context) ([]VPC, error)
	GetVPC(ctx context.Context, vpcID string) (*VPC, error)
}

// ZoneService handles listing available zones.
type ZoneService interface {
	ListZones(ctx context.Context, region string) ([]Zone, error)
}

// VNILister lists all VNIs in the account.
type VNILister interface {
	ListVNIs(ctx context.Context) ([]VNI, error)
}

// PublicGatewayService handles listing public gateways (read-only, BFF use).
type PublicGatewayService interface {
	ListPublicGateways(ctx context.Context, vpcID string) ([]PublicGateway, error)
}

// AddressPrefixService handles VPC address prefix operations.
type AddressPrefixService interface {
	ListVPCAddressPrefixes(ctx context.Context, vpcID string) ([]AddressPrefix, error)
	CreateVPCAddressPrefix(ctx context.Context, opts CreateAddressPrefixOptions) (*AddressPrefix, error)
}

// BareMetalServerService handles listing VPC bare metal servers.
type BareMetalServerService interface {
	ListBareMetalServers(ctx context.Context, vpcID string) ([]BareMetalServerInfo, error)
}

// BareMetalServerInfo holds the ID and name of a VPC bare metal server.
type BareMetalServerInfo struct {
	ID   string
	Name string
	Zone string
}

// SubnetService handles VPC subnet CRUD.
type SubnetService interface {
	CreateSubnet(ctx context.Context, opts CreateSubnetOptions) (*Subnet, error)
	GetSubnet(ctx context.Context, subnetID string) (*Subnet, error)
	DeleteSubnet(ctx context.Context, subnetID string) error
	ListSubnets(ctx context.Context, vpcID string) ([]Subnet, error)
}

// VNIService handles Virtual Network Interface CRUD.
type VNIService interface {
	CreateVNI(ctx context.Context, opts CreateVNIOptions) (*VNI, error)
	GetVNI(ctx context.Context, vniID string) (*VNI, error)
	GetVNIByName(ctx context.Context, name string) (*VNI, error)
	UpdateVNI(ctx context.Context, vniID, name string) (*VNI, error)
	AttachVNISecurityGroup(ctx context.Context, vniID, sgID string) error
	DetachVNISecurityGroup(ctx context.Context, vniID, sgID string) error
	DeleteVNI(ctx context.Context, vniID string) error
	ListVNIsByTag(ctx context.Context, clusterID, namespace, vmName string) ([]VNI, error)
}

// VLANAttachmentService handles bare metal VLAN attachment CRUD.
type VLANAttachmentService interface {
	CreateVLANAttachment(ctx context.Context, opts CreateVLANAttachmentOptions) (*VLANAttachment, error)
	CreateVMAttachment(ctx context.Context, opts CreateVMAttachmentOptions) (*VMAttachmentResult, error)
	CreateVLANAttachmentForExistingVNI(ctx context.Context, opts CreateVLANAttachmentForExistingVNIOptions) (*VMAttachmentResult, error)
	DeleteVLANAttachment(ctx context.Context, bmServerID, attachmentID string) error
	ListVLANAttachments(ctx context.Context, bmServerID string) ([]VLANAttachment, error)
	EnsurePCIAllowedVLAN(ctx context.Context, bmServerID string, vlanID int64) error
}

// FloatingIPService handles floating IP CRUD.
type FloatingIPService interface {
	CreateFloatingIP(ctx context.Context, opts CreateFloatingIPOptions) (*FloatingIP, error)
	GetFloatingIP(ctx context.Context, fipID string) (*FloatingIP, error)
	UpdateFloatingIP(ctx context.Context, fipID string, opts UpdateFloatingIPOptions) (*FloatingIP, error)
	DeleteFloatingIP(ctx context.Context, fipID string) error
	ListFloatingIPs(ctx context.Context) ([]FloatingIP, error)
}

// RoutingTableService handles VPC routing table operations.
type RoutingTableService interface {
	ListRoutingTables(ctx context.Context, vpcID string) ([]RoutingTable, error)
	GetRoutingTable(ctx context.Context, vpcID, routingTableID string) (*RoutingTable, error)
	CreateRoutingTable(ctx context.Context, vpcID string, opts CreateRoutingTableOptions) (*RoutingTable, error)
	DeleteRoutingTable(ctx context.Context, vpcID, routingTableID string) error
}

// RouteService handles VPC route CRUD.
type RouteService interface {
	ListRoutes(ctx context.Context, vpcID, routingTableID string) ([]Route, error)
	CreateRoute(ctx context.Context, vpcID, routingTableID string, opts CreateRouteOptions) (*Route, error)
	DeleteRoute(ctx context.Context, vpcID, routingTableID, routeID string) error
	// UpdateRoute changes the next hop of a route in place; the route keeps its ID.
	UpdateRoute(ctx context.Context, vpcID, routingTableID, routeID string, opts UpdateRouteOptions) (*Route, error)
}

// SubnetReservedIPService lists reserved IPs for a subnet.
type SubnetReservedIPService interface {
	ListSubnetReservedIPs(ctx context.Context, subnetID string) ([]ReservedIP, error)
}

// PARService handles VPC Public Address Range operations.
type PARService interface {
	CreatePublicAddressRange(ctx context.Context, opts CreatePublicAddressRangeOptions) (*PublicAddressRange, error)
	GetPublicAddressRange(ctx context.Context, parID string) (*PublicAddressRange, error)
	ListPublicAddressRanges(ctx context.Context, vpcID string) ([]PublicAddressRange, error)
	// ListAllPublicAddressRanges lists the ranges of every VPC in the region.
	ListAllPublicAddressRanges(ctx context.Context) ([]PublicAddressRange, error)
	DeletePublicAddressRange(ctx context.Context, parID string) error
}

// ── Option types ──

type CreateSubnetOptions struct {
	Name            string
	VPCID           string
	Zone            string
	CIDR            string
	ACLID           string
	PublicGatewayID string // optional: attach pre-existing PGW for outbound internet
	ResourceGroupID string
	ClusterID       string // for tagging
	CUDNName        string // for tagging (deprecated — use OwnerKind/OwnerName)
	OwnerKind       string // for tagging: e.g. "cudn", "udn", "vpcsubnet"
	OwnerName       string // for tagging: K8s object name
}

type CreateVNIOptions struct {
	Name                    string
	SubnetID                string
	SecurityGroupIDs        []string
	AllowIPSpoofing         *bool  // nil defaults to true. Must be false when EnableInfrastructureNat is false.
	EnableInfrastructureNat *bool  // nil defaults to true for backward compat
	ClusterID               string // for tagging
	Namespace               string // for tagging
	VMName                  string // for tagging
	OwnerKind               string // for tagging: e.g. "vm", "gateway"
	OwnerName               string // for tagging: K8s object name
	RequestedIP             string // optional; primary reserved IP address. Empty = auto-allocate.
	Tenant                  string // for tagging: the tenant the resource is made for, empty for the platform
}

type CreateVLANAttachmentOptions struct {
	BMServerID string
	Name       string
	VLANID     int64
	SubnetID   string
	// AllowToFloat lets the attachment follow a VM across live migration.
	// nil keeps the historical default of true.
	AllowToFloat *bool
}

// CreateVMAttachmentOptions holds parameters for creating a per-VM VLAN
// attachment with an inline VNI on a bare metal server.
type CreateVMAttachmentOptions struct {
	BMServerID       string
	Name             string
	VLANID           int64
	SubnetID         string
	VNIName          string
	SecurityGroupIDs []string
}

// VMAttachmentResult holds the result of creating a per-VM VLAN attachment
// including the inline VNI details (populated via GetVNI follow-up).
type VMAttachmentResult struct {
	AttachmentID string
	BMServerID   string
	VNI          VNI
}

// CreateVLANAttachmentForExistingVNIOptions holds parameters for attaching a
// pre-existing VNI to a bare metal server via a new VLAN attachment.
type CreateVLANAttachmentForExistingVNIOptions struct {
	BMServerID string
	Name       string
	VLANID     int64
	VNIID      string // ID of an existing VNI — not created inline
}

type CreateFloatingIPOptions struct {
	Name      string
	Zone      string
	VNIID     string
	ClusterID string // for tagging
	OwnerKind string // for tagging: e.g. "gateway", "floatingip"
	OwnerName string // for tagging: K8s object name
	Tenant    string // for tagging: the tenant the resource is made for, empty for the platform
}

type UpdateFloatingIPOptions struct {
	TargetID string // VNI ID to bind; empty string to unbind
}

// ── Response types ──

type Subnet struct {
	CRN                       string
	ID                        string
	Name                      string
	CIDR                      string
	Status                    string
	VPCID                     string
	VPCName                   string
	Zone                      string
	NetworkACLID              string
	NetworkACLName            string
	PublicGatewayID           string
	PublicGatewayName         string
	RoutingTableID            string
	AvailableIPv4AddressCount int64
	TotalIPv4AddressCount     int64
	CreatedAt                 string
}

type VNI struct {
	CRN                     string
	ID                      string
	Name                    string
	MACAddress              string
	PrimaryIP               ReservedIP
	SubnetID                string
	SubnetName              string
	AllowIPSpoofing         bool
	EnableInfrastructureNat bool
	Status                  string
	SecurityGroupIDs        []string
	CreatedAt               string
}

type ReservedIP struct {
	ID         string
	Address    string
	Name       string
	AutoDelete bool
	CreatedAt  string
	Owner      string // "user", "provider", etc.
	Target     string // VNI name or resource name if bound
	TargetID   string
}

type VLANAttachment struct {
	ID         string
	Name       string
	VLANID     int64
	BMServerID string
}

type FloatingIP struct {
	CRN        string
	ID         string
	Name       string
	Address    string
	Zone       string
	Target     string // VNI ID if bound
	TargetName string
	Status     string
	CreatedAt  string
}

// ── Security Group types ──

// ── VPC and Zone types ──

type VPC struct {
	ID              string
	Name            string
	Status          string
	Region          string
	DefaultSGID     string
	DefaultACLID    string
	ResourceGroupID string
	CreatedAt       string
	// DNSServers are the resolver addresses this VPC advertises to its
	// instances. Which pair appears depends on the VPC's resolver
	// configuration (default resolution vs DNS Services private DNS), so
	// consumers must use these rather than assuming a well-known pair.
	DNSServers []string
}

type Zone struct {
	Name   string
	Region string
	Status string
}

// ── Address Prefix types ──

type AddressPrefix struct {
	ID        string
	Name      string
	CIDR      string
	Zone      string
	IsDefault bool
}

// CreateAddressPrefixOptions holds parameters for creating a VPC address prefix.
type CreateAddressPrefixOptions struct {
	VPCID     string
	CIDR      string
	Zone      string
	Name      string
	ClusterID string
	OwnerKind string
	OwnerName string
}

// ── Public Gateway types ──

type PublicGateway struct {
	ID                string
	Name              string
	Status            string
	Zone              string
	VPCID             string
	VPCName           string
	FloatingIPID      string
	FloatingIPAddress string
	ResourceGroupID   string
	ResourceGroupName string
	CreatedAt         string
}

// ── Security Group types ──

type SecurityGroup struct {
	ID          string
	CRN         string
	Name        string
	Description string
	VPCID       string
	Rules       []SecurityGroupRule
	Tags        []string
	CreatedAt   string
}

type SecurityGroupRule struct {
	ID        string
	Direction string // "inbound" or "outbound"
	Protocol  string // "tcp", "udp", "icmp", "all"
	PortMin   *int64
	PortMax   *int64
	ICMPType  *int64
	ICMPCode  *int64
	Remote    SecurityGroupRuleRemote
}

type SecurityGroupRuleRemote struct {
	CIDRBlock       string
	SecurityGroupID string
	// Address is a single IP address remote.
	Address string
}

// ── Network ACL types ──

type NetworkACL struct {
	ID        string
	Name      string
	VPCID     string
	Subnets   []string // Associated subnet IDs
	Rules     []NetworkACLRule
	CreatedAt string
}

type NetworkACLRule struct {
	ID          string
	Name        string
	Direction   string // "inbound" or "outbound"
	Action      string // "allow" or "deny"
	Protocol    string // "tcp", "udp", "icmp", "all"
	Source      string // CIDR
	Destination string // CIDR
	PortMin     *int64 // destination port range
	PortMax     *int64
	// SourcePortMin and SourcePortMax are the source port range; nil is any.
	SourcePortMin *int64
	SourcePortMax *int64
	ICMPType      *int64
	ICMPCode      *int64
}

// ── Routing Table and Route types ──

// CreateRoutingTableOptions holds parameters for creating a routing table.
type CreateRoutingTableOptions struct {
	Name                 string
	RouteInternetIngress bool   // true = ingress routing table for PAR traffic
	ClusterID            string // for tagging
	OwnerKind            string // for tagging: e.g. "gateway"
	OwnerName            string // for tagging: K8s object name
	Tenant               string // for tagging: the tenant the resource is made for, empty for the platform
}

type RoutingTable struct {
	ID                   string
	Name                 string
	IsDefault            bool
	RouteInternetIngress bool
	LifecycleState       string
	RouteCount           int
	CreatedAt            string
}

type Route struct {
	ID          string
	Name        string
	Destination string
	Action      string // "delegate", "delegate_vpc", "deliver", "drop"
	NextHop     string // IP address for "deliver" action
	// NextHopVPNConnectionID is set instead of NextHop when the next hop is a
	// VPN gateway connection.
	NextHopVPNConnectionID string
	Zone                   string
	Priority               int64
	Origin                 string // "service" or "user"
	LifecycleState         string
	CreatedAt              string
}

// UpdateRouteOptions is what UpdateRoute changes. Only the next hop can change.
type UpdateRouteOptions struct {
	NextHopIP string
}

type CreateRouteOptions struct {
	Name        string
	Destination string
	Action      string
	NextHopIP   string
	// NextHopVPNConnectionID makes a VPN connection the next hop. A private IP
	// next hop wins when both are set; VPC refuses an IP for a VPN route.
	NextHopVPNConnectionID string
	Zone                   string
	Priority               *int64
	ClusterID              string // for tagging
	OwnerKind              string // for tagging: e.g. "gateway"
	OwnerName              string // for tagging: K8s object name
}

// CreatePublicAddressRangeOptions holds parameters for creating a PAR.
type CreatePublicAddressRangeOptions struct {
	Name         string
	VPCID        string
	Zone         string
	PrefixLength int    // CIDR prefix length: 28, 29, 30, 31, or 32
	ClusterID    string // for tagging
	OwnerKind    string // for tagging: e.g. "gateway", "networkgateway"
	OwnerName    string // for tagging: K8s object name
	Tenant       string // for tagging: the tenant the resource is made for, empty for the platform
}

// PublicAddressRange represents a VPC Public Address Range resource.
type PublicAddressRange struct {
	ID             string
	CRN            string
	Name           string
	CIDR           string
	Zone           string
	VPCID          string
	LifecycleState string
	CreatedAt      string
}

// ── Implementation ──

// vpcClient implements Client using the IBM VPC Go SDK.
type vpcClient struct {
	service         *vpcv1.VpcV1
	tagger          *globaltaggingv1.GlobalTaggingV1
	resourceGroupID string
	clusterID       string
	limiter         *RateLimiter
}

// ClientConfig holds configuration for creating a VPC client.
type ClientConfig struct {
	APIKey          string
	Region          string
	ResourceGroupID string
	ClusterID       string
	MaxConcurrent   int // max concurrent VPC API calls (default 10)
}

const (
	// httpTimeout bounds one outbound HTTP attempt to the VPC and tagging APIs.
	httpTimeout = 60 * time.Second
	// sdkMaxRetries and sdkMaxRetryInterval configure the SDK's automatic
	// retry of rate-limited (429) and server-error responses.
	sdkMaxRetries       = 3
	sdkMaxRetryInterval = 30 * time.Second
)

// unsafeToRetryError marks a transport error from a POST. The server may have
// applied the request before the connection failed, and a retried create can
// duplicate resources that have no adopt-by-name path.
type unsafeToRetryError struct{ err error }

func (e *unsafeToRetryError) Error() string { return e.err.Error() }
func (e *unsafeToRetryError) Unwrap() error { return e.err }

// postMarkingTransport tags transport errors from POST requests so the retry
// policy, which sees only the error, can tell them from safe-to-retry ones.
type postMarkingTransport struct{ next http.RoundTripper }

func (t postMarkingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err != nil && req.Method == http.MethodPost {
		err = &unsafeToRetryError{err: err}
	}
	return resp, err
}

// sdkRetryPolicy retries POST only when the server answered 429 (it did not
// act on the request). Other methods keep the SDK default: 429, 5xx and
// transport errors.
func sdkRetryPolicy(ctx context.Context, resp *http.Response, err error) (bool, error) {
	var unsafe *unsafeToRetryError
	if errors.As(err, &unsafe) {
		return false, nil
	}
	if err == nil && resp != nil && resp.Request != nil && resp.Request.Method == http.MethodPost {
		return resp.StatusCode == http.StatusTooManyRequests, nil
	}
	return core.IBMCloudSDKRetryPolicy(ctx, resp, err)
}

// enableSafeRetries is core.BaseService.EnableRetries with sdkRetryPolicy in
// place of the SDK's method-blind policy, plus the per-attempt timeout.
func enableSafeRetries(svc *core.BaseService) {
	attempt := svc.GetHTTPClient()
	attempt.Timeout = httpTimeout
	attempt.Transport = postMarkingTransport{next: attempt.Transport}

	rc := core.NewRetryableClientWithHTTPClient(attempt)
	rc.RetryMax = sdkMaxRetries
	rc.RetryWaitMax = sdkMaxRetryInterval
	rc.CheckRetry = sdkRetryPolicy
	svc.Client = rc.StandardClient()
}

// NewExtendedClient creates a VPC API client implementing ExtendedClient,
// which includes VPC, zone, public gateway, and address prefix operations
// used by the BFF service.
func NewExtendedClient(cfg ClientConfig) (ExtendedClient, error) {
	c, err := NewClient(cfg)
	if err != nil {
		return nil, err
	}
	return c.(*vpcClient), nil
}

// NewClient creates a new VPC API client.
func NewClient(cfg ClientConfig) (Client, error) {
	if cfg.APIKey == "" {
		return nil, fmt.Errorf("VPC API key is required")
	}
	if cfg.Region == "" {
		return nil, fmt.Errorf("VPC region is required")
	}

	maxConcurrent := cfg.MaxConcurrent
	if maxConcurrent <= 0 {
		maxConcurrent = 10
	}

	authenticator := &core.IamAuthenticator{ApiKey: cfg.APIKey}
	service, err := vpcv1.NewVpcV1(&vpcv1.VpcV1Options{
		Authenticator: authenticator,
		URL:           fmt.Sprintf("https://%s.iaas.cloud.ibm.com/v1", cfg.Region),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create VPC SDK service: %w", err)
	}
	// Retry with backoff, and bound each attempt so a stalled connection
	// cannot hold a reconcile open indefinitely.
	enableSafeRetries(service.Service)

	// Initialize Global Tagging client (best-effort — nil tagger disables tagging)
	var tagger *globaltaggingv1.GlobalTaggingV1
	tagService, tagErr := globaltaggingv1.NewGlobalTaggingV1(&globaltaggingv1.GlobalTaggingV1Options{
		Authenticator: &core.IamAuthenticator{ApiKey: cfg.APIKey},
	})
	if tagErr == nil {
		tagService.Service.GetHTTPClient().Timeout = httpTimeout
		tagger = tagService
	}

	return &vpcClient{
		service:         service,
		tagger:          tagger,
		resourceGroupID: cfg.ResourceGroupID,
		clusterID:       cfg.ClusterID,
		limiter:         NewRateLimiter(maxConcurrent),
	}, nil
}

// tagResource attaches user tags to a VPC resource. It is best-effort:
// failures are logged, not returned. Use AttachTags when the result matters.
func (c *vpcClient) tagResource(ctx context.Context, crn string, tagNames []string) {
	if c.tagger == nil || crn == "" || len(tagNames) == 0 {
		return
	}
	if err := c.AttachTags(ctx, crn, tagNames); err != nil {
		fmt.Printf("WARN: failed to tag resource %s: %v\n", crn, err)
	}
}

// derefString safely dereferences a *string, returning "" if nil.
func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// derefInt64 safely dereferences a *int64, returning 0 if nil.
func derefInt64(i *int64) int64 {
	if i == nil {
		return 0
	}
	return *i
}

// Compile-time interface check
var _ Client = (*vpcClient)(nil)
var _ ExtendedClient = (*vpcClient)(nil)

// Suppress unused import warnings during scaffolding
var _ = context.Background

// ── VPN types ──

// VPNService covers the managed IBM VPN for VPC: gateways and their connections.
type VPNService interface {
	CreateVPNGateway(ctx context.Context, opts CreateVPNGatewayOptions) (*VPNGateway, error)
	GetVPNGateway(ctx context.Context, gatewayID string) (*VPNGateway, error)
	ListVPNGateways(ctx context.Context) ([]VPNGateway, error)
	DeleteVPNGateway(ctx context.Context, gatewayID string) error
	CreateVPNConnection(ctx context.Context, gatewayID string, opts CreateVPNConnectionOptions) (*VPNConnection, error)
	ListVPNConnections(ctx context.Context, gatewayID string) ([]VPNConnection, error)
	SetVPNConnectionAdminState(ctx context.Context, gatewayID, connectionID string, up bool) (*VPNConnection, error)
	SetVPNConnectionPSK(ctx context.Context, gatewayID, connectionID, psk string) (*VPNConnection, error)
	DeleteVPNConnection(ctx context.Context, gatewayID, connectionID string) error
}

// VPNGateway is a VPN gateway of the VPC VPN service.
type VPNGateway struct {
	ID        string
	CRN       string
	Name      string
	Mode      string // route or policy
	Status    string // the lifecycle state: stable, pending, updating, ...
	SubnetID  string
	Zone      string
	PublicIPs []string
}

// VPNConnection is one tunnel definition on a VPN gateway.
type VPNConnection struct {
	ID           string
	Name         string
	Mode         string // route or policy
	Status       string // up, down
	PeerAddress  string
	AdminStateUp bool
	PSK          string // the pre-shared key; VPC returns it in plain text
	LocalCIDRs   []string
	PeerCIDRs    []string
}

// CreateVPNGatewayOptions holds parameters for creating a VPN gateway.
type CreateVPNGatewayOptions struct {
	Name      string
	SubnetID  string
	Mode      string // route or policy
	ClusterID string // for tagging
	OwnerKind string // for tagging
	OwnerName string // for tagging
}

// CreateVPNConnectionOptions holds parameters for creating a VPN connection.
type CreateVPNConnectionOptions struct {
	Name         string
	Mode         string // the gateway's mode: route or policy
	PeerAddress  string // an IP address or a host name
	PSK          string
	AdminStateUp bool
	LocalCIDRs   []string // policy mode only
	PeerCIDRs    []string // policy mode only
}
