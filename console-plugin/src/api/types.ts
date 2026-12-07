// IBM VPC and Networking Resource Types

// Common base types
export interface ResourceMetadata {
  id: string;
  name?: string;
  crn?: string;
  href?: string;
  createdAt?: string;
  createdBy?: string;
  modified?: string;
  modifiedBy?: string;
  region?: string;
  tags?: string[];
}

// VPC Types
export interface VPC extends ResourceMetadata {
  displayName?: string;
  isDefault?: boolean;
  status?: 'available' | 'pending' | 'deleting' | 'failed';
  addressPrefixes?: AddressPrefix[];
  classicAccess?: boolean;
}

export interface AddressPrefix {
  cidr: string;
  isDefault: boolean;
  name: string;
  zone: string;
}

export interface Zone extends ResourceMetadata {
  displayName?: string;
  status?: 'available' | 'unavailable';
  zone?: string;
  region?: string;
}

// Subnet Types
export interface Subnet extends ResourceMetadata {
  displayName?: string;
  ipv4CidrBlock: string;
  availableIpv4AddressCount: number;
  totalIpv4AddressCount: number;
  status?: 'available' | 'pending' | 'deleting' | 'failed';
  vpc: {
    id: string;
    name?: string;
  };
  zone: {
    id: string;
    name?: string;
  };
  networkAcl?: {
    id: string;
    name?: string;
  };
  publicGateway?: {
    id: string;
    name?: string;
  };
  flowLogCollectorId?: string;
  flowLogActive?: boolean;
}

export interface FlowLogCollector {
  id: string;
  name: string;
  targetSubnetId?: string;
  cosBucketCrn?: string;
  isActive: boolean;
  lifecycleState: string;
}

// Virtual Network Interface Types
export interface VirtualNetworkInterface extends ResourceMetadata {
  allowIpSpoofing: boolean;
  enableInfrastructureNat: boolean;
  subnet?: Subnet;
  primaryIp?: NetworkInterfaceIp;
  secondaryIps?: NetworkInterfaceIp[];
  securityGroups?: SecurityGroup[];
  status?: 'available' | 'pending' | 'deleting' | 'failed';
  type?: 'primary' | 'secondary';
}

export interface NetworkInterfaceIp {
  address: string;
  autoDelete: boolean;
  href?: string;
  name?: string;
  primary: boolean;
  reservationHref?: string;
}

// VLAN Attachment Types
export interface VLANAttachment extends ResourceMetadata {
  vlan: number;
  virtualNetworkInterface?: VirtualNetworkInterface;
  subnet?: Subnet;
  status?: 'available' | 'pending' | 'deleting' | 'failed';
}

// Floating IP Types
export interface FloatingIP extends ResourceMetadata {
  address: string;
  status?: 'available' | 'reserved' | 'associating' | 'associated' | 'disassociating' | 'unassociated' | 'failed';
  zone: Zone;
  target?: {
    id: string;
    href?: string;
    name?: string;
    resourceType?: string;
  };
  vpc?: VPC;
}

// Public Gateway Types
export interface PublicGateway {
  id: string;
  name: string;
  status: string;
  zone: Zone;
  floatingIp?: { address: string };
  createdAt?: string;
}

// Security Group Types
export interface SecurityGroup extends ResourceMetadata {
  displayName?: string;
  description?: string;
  vpc: {
    id: string;
    name?: string;
  };
  rules?: SecurityGroupRule[];
  status?: 'available' | 'pending' | 'deleting' | 'failed';
  targets?: SecurityGroupTarget[];
}

export interface SecurityGroupRule {
  id?: string;
  direction: 'inbound' | 'outbound';
  protocol: 'tcp' | 'udp' | 'icmp' | 'all';
  portMin?: number;
  portMax?: number;
  icmpType?: number;
  icmpCode?: number;
  remote?: string;
  remoteType?: string;
  createdAt?: string;
}

export interface SecurityGroupTarget {
  id: string;
  name?: string;
  resourceType: 'instance_interface' | 'network_interface' | 'load_balancer' | 'endpoint_gateway';
}

// Network ACL Types
export interface NetworkACL extends ResourceMetadata {
  displayName?: string;
  vpc: {
    id: string;
    name?: string;
  };
  rules?: NetworkACLRule[];
  subnets?: Subnet[];
  status?: 'available' | 'pending' | 'deleting' | 'failed';
}

export interface NetworkACLRule {
  id?: string;
  name?: string;
  action: 'allow' | 'deny';
  direction: 'inbound' | 'outbound';
  ipVersion: 'ipv4' | 'ipv6';
  protocol: 'tcp' | 'udp' | 'icmp' | 'all';
  source?: string;
  destination?: string;
  portMin?: number;
  portMax?: number;
  icmpType?: number;
  icmpCode?: number;
  priority?: number;
  createdAt?: string;
}

// Reserved IP Types
export interface ReservedIP {
  id: string;
  name: string;
  address: string;
  autoDelete: boolean;
  owner: string;
  target?: { id: string; name: string };
  createdAt?: string;
}

// Kubernetes CR Types (matching the Go structs)

export interface VPCSubnet extends ResourceMetadata {
  apiVersion?: string;
  kind?: string;
  spec?: {
    vpcId: string;
    subnetId: string;
    zone: string;
    cidrBlock: string;
  };
  status?: {
    synced: boolean;
    lastSyncTime?: string;
    syncError?: string;
    availableIps: number;
  };
}

export interface VirtualNetworkInterfaceResource extends ResourceMetadata {
  apiVersion?: string;
  kind?: string;
  spec?: {
    vpcId: string;
    vniId: string;
    subnetId: string;
    securityGroupIds?: string[];
    isPrimary: boolean;
  };
  status?: {
    synced: boolean;
    lastSyncTime?: string;
    syncError?: string;
    primaryIp?: string;
    secondaryIps?: string[];
  };
}

export interface VLANAttachmentResource extends ResourceMetadata {
  apiVersion?: string;
  kind?: string;
  metadata?: {
    name?: string;
    namespace?: string;
    creationTimestamp?: string;
    labels?: Record<string, string>;
  };
  spec?: {
    bmServerID: string;
    vlanID: number;
    subnetRef: string;
    subnetID?: string;
    allowToFloat?: boolean;
    nodeName?: string;
  };
  status?: {
    syncStatus?: string;
    attachmentID?: string;
    attachmentStatus?: string;
    lastSyncTime?: string;
    message?: string;
  };
}

export interface FloatingIPResource extends ResourceMetadata {
  apiVersion?: string;
  kind?: string;
  spec?: {
    vpcId: string;
    floatingIpId: string;
    address: string;
    zone: string;
  };
  status?: {
    synced: boolean;
    lastSyncTime?: string;
    syncError?: string;
    targetId?: string;
    targetName?: string;
  };
}

// Network Tier and IP Assignment Mode Types
export type IPAssignmentMode = 'static_reserved' | 'dhcp' | 'none';
export type NetworkTier = 'recommended' | 'advanced' | 'expert';

export interface NetworkCombination {
  id: string;
  topology: 'LocalNet' | 'Layer2';
  scope: 'ClusterUserDefinedNetwork' | 'UserDefinedNetwork';
  role: 'Primary' | 'Secondary';
  tier: NetworkTier;
  ip_mode: IPAssignmentMode;
  label: string;
  description: string;
  ip_mode_description: string;
  requires_vpc: boolean;
}

// Network Definition Types (CUDN/UDN)
export type NetworkManagement = 'managed' | 'managed-adopted' | 'not-managed' | 'layer2';

export interface NetworkDefinition {
  name: string;
  namespace?: string;
  kind: 'ClusterUserDefinedNetwork' | 'UserDefinedNetwork';
  topology: 'LocalNet' | 'Layer2';
  role?: 'Primary' | 'Secondary';
  tier?: NetworkTier;
  ip_mode?: IPAssignmentMode;
  subnet_id?: string;
  subnet_name?: string;
  subnet_status?: string;
  vpc_id?: string;
  zone?: string;
  cidr?: string;
  vlan_id?: string;
  vlan_attachments?: string;
  readiness?: NetworkReadiness;
  management?: NetworkManagement;
}

export interface CreateNetworkRequest {
  name: string;
  namespace?: string;
  topology: 'LocalNet' | 'Layer2';
  role?: 'Primary' | 'Secondary';
  vpc_id?: string;
  zone?: string;
  cidr?: string;
  existing_subnet_id?: string;
  vlan_id?: string;
  security_group_ids?: string;
  acl_id?: string;
  public_gateway_id?: string;
  target_namespaces?: string[];
}

export interface NetworkTypesInfo {
  topologies: string[];
  scopes: string[];
  roles: string[];
  combinations: NetworkCombination[];
}

// Routing Table and Route Types
export interface RoutingTable {
  id: string;
  name: string;
  isDefault: boolean;
  lifecycleState: string;
  routeCount: number;
  createdAt?: string;
}

export interface Route {
  id: string;
  name: string;
  destination: string;
  action: 'delegate' | 'delegate_vpc' | 'deliver' | 'drop';
  nextHop?: string;
  zone: string;
  priority: number;
  origin: 'service' | 'user';
  lifecycleState: string;
  createdAt?: string;
}

export interface CreateRouteRequest {
  name?: string;
  destination: string;
  action: string;
  nextHopIp?: string;
  zone: string;
  priority?: number;
}

// Request types for BFF create endpoints (flat payloads, not nested response shapes)
export interface CreateSecurityGroupRequest {
  name: string;
  vpc_id: string;
  description?: string;
}

export interface CreateNetworkACLRequest {
  name: string;
  vpc_id: string;
}

export interface CreateFloatingIPRequest {
  name: string;
  zone: string;
  tenant?: string;
}

export interface UpdateFloatingIPRequest {
  target_id: string;
}

// Namespace Types
export interface NamespaceInfo {
  name: string;
  hasPrimaryLabel: boolean;
}

export interface CreateNamespaceRequest {
  name: string;
  labels?: Record<string, string>;
}

// API Response Wrappers
export interface ApiResponse<T> {
  data?: T;
  error?: ApiError;
  metadata?: {
    totalCount?: number;
    offset?: number;
    limit?: number;
  };
}

export interface ApiError {
  code: string;
  message: string;
  /** HTTP status, when the BFF answered at all. */
  status?: number;
  details?: Record<string, unknown>;
}

// Cluster Info Types
export interface ClusterInfo {
  clusterMode: 'rovs' | 'unmanaged';
  vpcId?: string;
  features: FeatureFlags;
}

export interface FeatureFlags {
  vniManagement: boolean;
  vlanAttachmentManagement: boolean;
  subnetManagement: boolean;
  securityGroupManagement: boolean;
  networkACLManagement: boolean;
  floatingIPManagement: boolean;
  routeManagement: boolean;
  parManagement: boolean;
  cudnManagement: boolean;
  udnManagement: boolean;
  layer2Support: boolean;
  multiNetworkVMs: boolean;
  routerMetrics: boolean;
  sriovAvailable: boolean;
}

// Permissions
export interface UserPermissions {
  isAdmin: boolean;
  canWrite: boolean;
  canDelete: boolean;
  resources?: string[];
}

// ── VPCGateway ──

export interface Gateway {
  name: string;
  namespace: string;
  zone: string;
  phase: string;
  uplinkNetwork: string;
  transitNetwork: string;
  vniID?: string;
  reservedIP?: string;
  floatingIP?: string;
  vpcRouteCount: number;
  natRuleCount: number;
  syncStatus: string;
  createdAt?: string;
  // PAR fields
  parEnabled: boolean;
  parPrefixLength?: number;
  publicAddressRangeID?: string;
  publicAddressRangeCIDR?: string;
  ingressRoutingTableID?: string;
}

export interface CreateGatewayRequest {
  name: string;
  namespace?: string;
  zone: string;
  uplinkNetwork: string;
  transitAddress: string;
  transitCIDR?: string;
  transitNetwork?: string;
  // PAR fields
  parEnabled?: boolean;
  parPrefixLength?: number;
  parID?: string;
}

// ── VPCRouter ──

export interface DHCPReservation {
  mac: string;
  ip: string;
  hostname?: string;
}

export interface DHCPDNSConfig {
  nameservers?: string[];
  searchDomains?: string[];
  localDomain?: string;
}

export interface DHCPOptionsConfig {
  router?: string;
  mtu?: number;
  ntpServers?: string[];
  custom?: string[];
}

export interface DHCPRange {
  start: string;
  end: string;
}

export interface RouterDHCPConfig {
  enabled: boolean;
  leaseTime?: string;
  dns?: DHCPDNSConfig;
  options?: DHCPOptionsConfig;
}

export interface RouterNetworkDHCP {
  enabled: boolean;
  hasOverride: boolean;
  poolStart?: string;
  poolEnd?: string;
  rangeOverride?: DHCPRange;
  leaseTime?: string;
  reservations?: DHCPReservation[];
  reservationCount: number;
  dns?: DHCPDNSConfig;
  options?: DHCPOptionsConfig;
}

export interface RouterIDS {
  enabled: boolean;
  mode: string;
  interfaces?: string;
  customRules?: string;
  syslogTarget?: string;
  image?: string;
  nfqueueNum?: number;
}

export interface Router {
  name: string;
  namespace: string;
  gateway: string;
  phase: string;
  transitIP?: string;
  networks: RouterNetwork[];
  advertisedRoutes?: string[];
  functions?: string[];
  idsMode?: string;
  ids?: RouterIDS;
  metricsEnabled?: boolean;
  latencyProbingEnabled?: boolean;
  trafficAnalysisEnabled?: boolean;
  mode?: string;
  xdpEnabled?: boolean;
  sriovEnabled?: boolean;
  dpdkEnabled?: boolean;
  frrEnabled?: boolean;
  frrProtocols?: string[];
  dhcp?: RouterDHCPConfig;
  syncStatus: string;
  createdAt?: string;
}

export interface RouterNetwork {
  name: string;
  address: string;
  connected: boolean;
  dhcp?: RouterNetworkDHCP;
}

export interface CreateRouterNetworkDHCP {
  override: 'inherit' | 'enabled' | 'disabled';
  rangeStart?: string;
  rangeEnd?: string;
  leaseTime?: string;
  reservations?: DHCPReservation[];
  dns?: DHCPDNSConfig;
  options?: DHCPOptionsConfig;
}

export interface CreateRouterRequest {
  name: string;
  namespace?: string;
  mode?: string;
  sriov?: {
    resourceName: string;
    networkName: string;
    networkNamespace?: string;
    vfDriver?: string;
  };
  dpdk?: {
    enabled: boolean;
    hugepagesSize?: string;
    hugepagesCount?: number;
  };
  frr?: {
    enabled: boolean;
    protocols?: string[];
    asn?: number;
    neighbors?: { address: string; remoteASN: number }[];
  };
  gateway: string;
  networks?: { name: string; address: string; dhcp?: CreateRouterNetworkDHCP }[];
  dhcp?: {
    enabled: boolean;
    leaseTime?: string;
    dns?: DHCPDNSConfig;
    options?: DHCPOptionsConfig;
  };
  ids?: {
    enabled: boolean;
    mode: string;
    interfaces?: string;
    customRules?: string;
    syslogTarget?: string;
  };
}

// ── DHCP Lease ──

export interface DHCPLease {
  expiresAt: number;
  mac: string;
  ip: string;
  hostname: string;
  clientId?: string;
}

// ── Public Address Range (PAR) ──

export interface PublicAddressRange {
  id: string;
  name: string;
  cidr: string;
  zone: string;
  lifecycleState: string;
  createdAt?: string;
  gatewayName?: string;
  gatewayNamespace?: string;
}

export interface CreatePARRequest {
  name: string;
  zone: string;
  prefixLength: number;
}

// ── Router Metrics Types ──

export interface DataPoint {
  t: number;
  v: number;
}

export interface InterfaceSummary {
  name: string;
  rxBps: number;
  txBps: number;
  rxErrors: number;
  txErrors: number;
  rxDrops: number;
  txDrops: number;
}

export interface RouterHealthSummary {
  status: string;
  uptimeSeconds: number;
  interfaces: InterfaceSummary[];
  conntrackUsage: number;
  conntrackMax: number;
  conntrackPercentage: number;
  dhcpPools: DHCPPoolMetrics[];
  processes: Record<string, boolean>;
}

export interface InterfaceTimeSeries {
  name: string;
  rxBps: DataPoint[];
  txBps: DataPoint[];
  rxPps: DataPoint[];
  txPps: DataPoint[];
}

export interface ConntrackTimeSeries {
  entries: DataPoint[];
  max: number;
  percentage: number;
}

export interface DHCPPoolMetrics {
  name: string;
  activeLeases: number;
  poolSize: number;
  utilization: number;
}

export interface NFTRuleMetrics {
  table: string;
  chain: string;
  comment: string;
  packets: number;
  bytes: number;
}

// ── Subnet Metrics ──

export interface SubnetMetrics {
  throughputRx: DataPoint[];
  throughputTx: DataPoint[];
  dhcpPoolSize: number;
  dhcpActiveLeases: number;
  dhcpUtilizationPct: number;
}

// ── Observability Summary ──

export interface TimePoint { t: number; v: number; }
export interface ThroughputSummary { rxBps: number; txBps: number; rxSeries: TimePoint[]; txSeries: TimePoint[]; }
export interface ErrorRateSummary { rxPerSec: number; txPerSec: number; series: TimePoint[]; }
export interface ConntrackEntry { gateway: string; entries: number; max: number; pct: number; }
export interface DHCPEntry { network: string; active: number; poolSize: number; utilizationPct: number; }
export interface ObservabilitySummary {
  thanosAvailable: boolean;
  gatewaysReporting: number;
  throughput: ThroughputSummary;
  errorRate: ErrorRateSummary;
  conntrack: ConntrackEntry[];
  dhcp: DHCPEntry[];
}

// ── VPCL2Bridge ──

export interface L2Bridge {
  name: string;
  namespace: string;
  type: 'gretap-wireguard' | 'l2vpn' | 'evpn-vxlan';
  gatewayRef: string;
  networkRef: {
    name: string;
    kind: string;
    namespace?: string;
  };
  remoteEndpoint: string;
  phase: string;
  tunnelEndpoint?: string;
  remoteMACsLearned: number;
  localMACsAdvertised: number;
  bytesIn: number;
  bytesOut: number;
  lastHandshake?: string;
  tunnelMTU: number;
  mssClamp: boolean;
  podName?: string;
  syncStatus: string;
  createdAt?: string;
}

export interface CreateL2BridgeRequest {
  name: string;
  namespace?: string;
  type: string;
  gatewayRef: string;
  networkRef: {
    name: string;
    kind: string;
    namespace?: string;
  };
  remoteEndpoint: string;
  wireguard?: {
    privateKeySecretName: string;
    privateKeySecretKey: string;
    peerPublicKey: string;
    listenPort?: number;
    tunnelAddressLocal: string;
    tunnelAddressRemote: string;
  };
  l2vpn?: {
    nsxManagerHost: string;
    l2vpnServiceID: string;
    credentialsSecretName: string;
    credentialsSecretKey: string;
    edgeImage?: string;
  };
  evpn?: {
    asn: number;
    peerASN: number;
    vni: number;
    routeReflector?: string;
    frrImage?: string;
  };
  tunnelMTU?: number;
  mssClamp?: boolean;
}

// ── VPCVPNGateway ──

export interface VPNTunnelStatus {
  name: string;
  status: string;
  lastHandshake?: string;
  bytesIn: number;
  bytesOut: number;
}

export interface VPNRemoteAccess {
  enabled: boolean;
  addressPool?: string;
  dnsServers?: string[];
  maxClients?: number;
}

export interface VPNGateway {
  name: string;
  namespace: string;
  protocol: 'wireguard' | 'ipsec' | 'openvpn';
  gatewayRef: string;
  phase: string;
  tunnelEndpoint?: string;
  activeTunnels: number;
  totalTunnels: number;
  connectedClients: number;
  issuedClients?: number;
  tunnels?: VPNTunnelStatus[];
  advertisedRoutes?: string[];
  tunnelMTU?: number;
  mssClamp?: boolean;
  remoteAccess?: VPNRemoteAccess;
  podName?: string;
  syncStatus: string;
  message?: string;
  createdAt?: string;
}

export interface IssuedClient {
  clientName: string;
  secretName: string;
  serialHex: string;
  issuedAt: string;
  expiresAt: string;
  revoked: boolean;
}

// ── VPCDNSPolicy ──

export interface DNSPolicy {
  name: string;
  namespace: string;
  routerRef: string;
  phase: string;
  syncStatus: string;
  filterRulesLoaded: number;
  upstreamServers?: string[];
  filteringEnabled: boolean;
  localDNSEnabled?: boolean;
  localDNSDomain?: string;
  networks?: string[];
  dhcpMode?: string;
  configMapName?: string;
  message?: string;
  createdAt?: string;
}

export interface CreateDNSPolicyRequest {
  name: string;
  namespace?: string;
  routerRef: string;
  upstream?: {
    servers: string[];
  };
  filtering?: {
    enabled: boolean;
    blocklists?: string[];
    allowlist?: string[];
    denylist?: string[];
  };
  localDNS?: {
    enabled: boolean;
    domain?: string;
  };
  networks?: string[];
  dhcpMode?: string;
  image?: string;
}

export interface DNSPolicyStats {
  totalQueries: number;
  blockedQueries: number;
  blockedRatio: number;
  topBlocked?: DNSTopDomain[];
  topQueried?: DNSTopDomain[];
  queryBuckets?: DNSQueryBucket[];
}

export interface DNSTopDomain {
  domain: string;
  count: number;
}

export interface DNSQueryBucket {
  timestamp: string;
  total: number;
  blocked: number;
}

// ── Alert Timeline ──

export interface AlertTimelineEntry {
  timestamp: string;
  severity: 'info' | 'warning' | 'critical';
  source: 'k8s-event' | 'prometheus-alert' | 'anomaly-detection';
  message: string;
  resourceRef?: {
    kind: string;
    name: string;
    namespace: string;
  };
}

// ── Anomaly Detection ──

export type AnomalyType =
  | 'throughput-spike'
  | 'throughput-drop'
  | 'conntrack-exhaustion'
  | 'dhcp-pool-exhaustion'
  | 'latency-degradation'
  | 'probe-failure'
  | 'vpc-api-degradation'
  | 'reconcile-failure'
  | 'process-down'
  | 'nft-rule-unused';

export type AnomalySeverity = 'info' | 'warning' | 'critical';

export interface AnomalyResourceRef {
  kind: string;
  name: string;
  namespace: string;
}

export interface Anomaly {
  id: string;
  timestamp: string;
  type: AnomalyType;
  severity: AnomalySeverity;
  metric: string;
  value: number;
  threshold: number;
  affectedResources: AnomalyResourceRef[];
  message: string;
  labels: Record<string, string>;
}

export interface AnomalySummary {
  total: number;
  byType: Record<string, number>;
  bySeverity: Record<string, number>;
}

export interface EventRef {
  timestamp: string;
  reason: string;
  message: string;
  kind: string;
  name: string;
  namespace: string;
}

export interface CorrelatedIncident {
  id: string;
  timestamp: string;
  severity: AnomalySeverity;
  rootCause: string;
  affectedComponents: string[];
  anomalies: Anomaly[];
  events: EventRef[];
  active: boolean;
  resolvedAt?: string;
}

// ── Traceflow ──

export type TraceDecision = 'allow' | 'deny' | 'forward' | 'not-checked';
export type TraceVerdict = 'allowed' | 'blocked' | 'cannot-tell';

/** One place on a traced path. Every hop is worked out from the rules. */
export interface TraceflowHop {
  layer: string;
  kind: string;
  name: string;
  /** out, in, or reply (a network ACL checked for the answer). */
  direction: string;
  decision: TraceDecision;
  rule?: string;
  reason: string;
  link?: string;
  evidence: string;
}

export interface TraceflowResult {
  verdict: TraceVerdict;
  path: string;
  hops: TraceflowHop[];
  /** Index of the first hop that blocks, or -1. */
  firstBlock: number;
  vpcDataAt: string;
}

export type ProbeOutcome = 'reached' | 'refused' | 'no-answer' | 'failed';
export type ProbeAgreement = 'agrees' | 'differs' | 'not-compared';

/** What one real test packet got, measured, next to the rules-based verdict. */
export interface TraceflowProbe {
  sent: boolean;
  evidence: string;
  from?: string;
  command?: string;
  outcome?: ProbeOutcome;
  detail?: string;
  /** The verdict for the part of the path the packet crossed. */
  scopeVerdict?: TraceVerdict;
  agreement: ProbeAgreement;
  explanation: string;
  note: string;
  at: string;
}

export interface TraceflowProbeResponse {
  trace: TraceflowResult;
  probe: TraceflowProbe;
}

/** src and dst are "ns/vm", "ns/vm/interface" or one address. */
export interface TraceQuery {
  src: string;
  dst: string;
  proto: 'tcp' | 'udp' | 'icmp';
  port?: number;
  srcPort?: number;
}

// ── Flow monitoring (BFF /flows/*; field names match pkg/flow and cmd/flowcollector) ──

export interface FlowVMRef {
  namespace: string;
  name: string;
  /** The network attachment, "ns/name". */
  network: string;
  /** True when a VPCVirtualMachine made this VM. */
  vvm?: boolean;
}

/** One minute of traffic between a VM and one peer, from the VM's side. */
export interface FlowRow {
  minute: string;
  vm: FlowVMRef;
  peer: string;
  peerVM: FlowVMRef | null;
  servicePort: number;
  /** IP protocol number: 1 ICMP, 6 TCP, 17 UDP. */
  proto: number;
  initiator: 'vm' | 'peer';
  /** The firewall rule that decides this flow under the policies now. Absent when no policy governs the VM or the caller cannot read the policies. */
  /** notEnforced: the rule is in force nowhere (for example multi-network policy is off), so it denied nothing; reason says why. */
  firewall?: { rule?: string; allowed: boolean; notEnforced?: boolean; reason?: string };
  bytesOut: number;
  bytesIn: number;
  packetsOut: number;
  packetsIn: number;
  conns: number;
  node: string;
  /** The first interface the recorder saw this traffic on. */
  iface?: string;
}

/** A period in which a worker had no Ready recorder. */
export interface FlowGap {
  node: string;
  from: string;
  to: string;
  reason: string;
}

export interface FlowTalker {
  key: { a: string; b: string; servicePort: number; proto: number };
  aVM: FlowVMRef | null;
  bVM: FlowVMRef | null;
  bytes: number;
  packets: number;
  conns: number;
  /** The end that owns the service port (a or b); '' for ICMP. */
  server?: string;
}

export interface FlowCloudLogsStatus {
  enabled: boolean;
  lastSend: string;
  lastError: string;
  lastErrorText: string;
  queued: number;
  dropped: number;
}

export interface FlowAgentStatus {
  node: string;
  ready: boolean;
  since: string;
}

export interface FlowStatus {
  cloudLogs: FlowCloudLogsStatus;
  bytesPerDay: number;
  historyFrom: string;
  agents: FlowAgentStatus[];
  repairedHours?: string[];
  storeError?: string;
  storeErrorAt?: string;
  storePending?: number;
  storeDropped?: number;
  coverageError?: string;
  unknownAgentRecords?: number;
  agentMismatchRecords?: number;
  outOfRangeRecords?: number;
  undecodedRecords?: number;
  agentNotReadyRecords?: number;
  ambiguousAddressRecords?: number;
  /** Per worker: connections its recorder could not keep up with. */
  agentDroppedFlows?: Record<string, number>;
  agentMetricsErrors?: Record<string, string>;
  /** "ns/name address" for each VM address inside the internal ranges. */
  vmAddressInInternalRanges?: string[];
  /** Bytes actually sent to Cloud Logs in the last 24 hours (only when on). */
  cloudLogsBytesSent24h?: number;
}

export interface FlowVMResponse {
  rows: FlowRow[];
  gaps: FlowGap[];
  historyFrom: string;
  dataAt?: string;
  repairedHours: string[];
  /** Networks ("ns/name") where this VM has no known address. */
  unknownAddressNetworks?: string[];
  window?: { from: string; to: string };
}

export interface FlowTopResponse {
  talkers: FlowTalker[];
  gaps: FlowGap[];
  historyFrom: string;
  repairedHours: string[];
  window?: { from: string; to: string };
}

/** Live is the last 5 minutes; a range is UTC RFC 3339, at most 7 days. */
export type FlowWindow = { kind: 'live' } | { kind: 'range'; from: string; to: string };

// ── Network Readiness ──

export interface NetworkComponentStatus {
  type: string;
  ready: boolean;
  expected: number;
  actual: number;
  message?: string;
}

export interface NetworkReadiness {
  ready: boolean;
  state?: 'ready' | 'provisioning' | 'error';
  components: NetworkComponentStatus[];
}

export interface CreateVPNGatewayRequest {
  name: string;
  namespace?: string;
  protocol: string;
  gatewayRef: string;
  wireGuard?: {
    privateKeySecret: string;
    privateKeySecretKey: string;
    listenPort?: number;
  };
  ipsec?: {
    image?: string;
  };
  openVPN?: {
    caSecret: string;
    caSecretKey: string;
    certSecret: string;
    certSecretKey: string;
    keySecret: string;
    keySecretKey: string;
    dhSecret?: string;
    dhSecretKey?: string;
    tlsAuthSecret?: string;
    tlsAuthSecretKey?: string;
    listenPort?: number;
    proto?: string;
    cipher?: string;
    clientSubnet?: string;
  };
  tunnels: {
    name: string;
    remoteEndpoint: string;
    remoteNetworks: string[];
    peerPublicKey?: string;
    tunnelAddressLocal?: string;
    tunnelAddressRemote?: string;
    presharedKeySecret?: string;
    presharedKeySecretKey?: string;
  }[];
  mtu?: {
    tunnelMTU?: number;
    mssClamp?: boolean;
  };
  remoteAccess?: {
    enabled: boolean;
    addressPool?: string;
    dnsServers?: string[];
    maxClients?: number;
  };
  localNetworks?: { cidr: string }[];
}

// ── Traffic Analysis ──

export interface TrafficAnalysisStats {
  bytesSent: number;
  bytesReceived: number;
  packetsSent: number;
  packetsReceived: number;
  activeHosts: number;
  activeFlows: number;
  topTalkers?: TrafficTalker[];
}

export interface TrafficTalker {
  ip: string;
  name: string;
  bytesSent: number;
  bytesReceived: number;
}

// ── Latency Mesh ──

export interface LatencyEntry {
  source: string;
  target: string;
  protocol: string;
  latencyMs: number;
  success: boolean;
}

export interface LatencyMeshData {
  routers: string[];
  entries: LatencyEntry[];
}

// ── VPCNetworkAlert ──

export interface NetworkAlertRule {
  name: string;
  metric: string;
  condition: string;
  duration?: string;
  severity?: string;
}

export interface NetworkAlertNotification {
  type: 'event' | 'webhook' | 'pagerduty';
  url?: string;
}

export interface NetworkAlert {
  name: string;
  namespace: string;
  phase: string;
  syncStatus: string;
  prometheusRuleName?: string;
  alertManagerConfigName?: string;
  ruleCount: number;
  highestSeverity?: string;
  rules?: NetworkAlertRule[];
  notifications?: NetworkAlertNotification[];
  message?: string;
  createdAt?: string;
}

export interface CreateNetworkAlertRequest {
  name: string;
  namespace?: string;
  rules: {
    name: string;
    metric: string;
    condition: string;
    duration?: string;
    severity?: string;
    labels?: Record<string, string>;
  }[];
  notifications?: {
    type: string;
    url?: string;
    serviceKey?: {
      name: string;
      key: string;
    };
  }[];
}

// ── Overlay Mesh ──

export interface OverlayMeshNetwork {
  name: string;
  cidr: string;
}

export interface OverlayMeshPeer {
  name: string;
  ip: string;
  connected: boolean;
  lastSeen?: string;
  network?: string;
}

export interface OverlayMesh {
  name: string;
  namespace: string;
  protocol: string;
  phase?: string;
  serverEndpoint?: string;
  podName?: string;
  setupKeySecret?: string;
  connectedPeers: number;
  totalPeers: number;
  networks?: OverlayMeshNetwork[];
  peers?: OverlayMeshPeer[];
  syncStatus?: string;
  message?: string;
  createdAt?: string;
}

export interface CreateOverlayMeshRequest {
  name: string;
  namespace?: string;
  protocol: string;
  netBird?: {
    domain: string;
    turnEnabled?: boolean;
  };
  netmaker?: {
    domain: string;
    masterKeySecret: string;
    masterKeySecretKey: string;
  };
  networks: { name: string; cidr: string }[];
  persistence?: boolean;
  storageSize?: string;
}

export interface SetupKeyInfo {
  meshName: string;
  secretName: string;
  setupKey: string;
}

// ── VPCNetworkGateway ──

export interface NetworkGateway {
  name: string;
  namespace: string;
  phase: string;
  mode: string; // "Gateway" or "Router" (derived from uplink presence)

  // Spec
  uplink?: {
    network: string;
    namespace?: string;
    securityGroupIDs?: string[];
    floatingIP?: { enabled: boolean; id?: string };
    vpcRoutes?: { destination: string }[];
    publicAddressRange?: { enabled: boolean; prefixLength?: number; id?: string };
  };
  networks: {
    name: string;
    kind: string;
    namespace?: string;
    address: string;
  }[];
  dhcp?: { enabled: boolean; leaseTime?: string; autoReservations?: boolean };
  dns?: { enabled: boolean; domain?: string };
  firewall?: { enabled: boolean; rules?: any[] };
  nat?: { snat?: any[]; dnat?: any[]; noNAT?: any[]; oneToOne?: OneToOneRule[] };
  metrics?: { enabled: boolean; port?: number };

  // Status
  uplinkVNIID?: string;
  uplinkMAC?: string;
  uplinkIP?: string;
  floatingIPID?: string;
  floatingIP?: string;
  vpcRouteIDs?: string[];
  publicAddressRangeID?: string;
  publicAddressRangeCIDR?: string;
  podName?: string;
  podIP?: string;
  podReady?: boolean;
  networkStatuses?: {
    name: string;
    address: string;
    connected: boolean;
    // The DHCP/DNS server of this segment, as the router reports it.
    dnsmasq?: { running: boolean; dns?: boolean; restarts?: number; leases?: number };
  }[];
  // When a DHCP or DNS service the spec switched off stops answering.
  drainUntil?: string;
  conditions?: { type: string; status: string; reason?: string; message?: string }[];
  // spec.highAvailability is set; the status is empty until the operator reports.
  highAvailabilityEnabled?: boolean;
  highAvailability?: GatewayHAStatus;

  creationTimestamp?: string;
}

// One public address from the gateway's public address range, mapped to one VM.
export interface OneToOneRule {
  externalAddress: string;
  internalAddress: string;
}

// The operator's view of a high availability gateway: two router pods, one active.
export interface GatewayHAMember {
  index: number;
  nodeName?: string;
  // Active, Standby or Down.
  role: string;
  ready: boolean;
}

export interface GatewayHAStatus {
  activeMember: number;
  standbyReady: boolean;
  lastFailoverTime?: string;
  // PodGone, NodeLost, ProbeFailed or Manual.
  lastFailoverReason?: string;
  lastFailoverSeconds?: number;
  members?: GatewayHAMember[];
}

export interface CreateNetworkGatewayRequest {
  name: string;
  namespace: string;
  spec: any; // VPCNetworkGatewaySpec
}

export interface AddNetworkToGatewayRequest {
  name: string;
  kind: 'ClusterUserDefinedNetwork' | 'UserDefinedNetwork';
  namespace?: string;
  address: string;
}

// ── VPCVirtualMachine ──

export interface VPCVMNetwork {
  name: string;
  ip?: string;
  mac?: string;
  attached?: boolean;
  fipAddress?: string;
}

export interface VPCVirtualMachine {
  metadata: {
    name: string;
    namespace: string;
    creationTimestamp?: string;
  };
  spec?: {
    networks?: Array<{
      name?: string;
      cudnRef?: string;
      floatingIP?: boolean;
      securityGroups?: string[];
      ipConfig?: { mode?: string; address?: string; prefixLength?: number; gateway?: string };
    }>;
    virtualMachineTemplate?: Record<string, unknown>;
  };
  status?: {
    phase?: string;
    networks?: VPCVMNetwork[];
    virtualMachineName?: string;
    conditions?: Array<{
      type?: string;
      status?: string;
      reason?: string;
      message?: string;
    }>;
  };
}

export interface CreateVPCVMNetworkRequest {
  name: string;
  cudnRef: string;
  floatingIP?: boolean;
  securityGroups?: string[];
  ipConfig?: {
    mode?: 'auto' | 'static';
    address?: string;
    prefixLength?: number;
    gateway?: string;
  };
}

export interface CreateVPCVMRequest {
  name: string;
  namespace: string;
  virtualMachineTemplate: Record<string, unknown>;
  networks: CreateVPCVMNetworkRequest[];
}

// Tenant Types
export interface TenantCounts {
  vms?: number;
  gateways?: number;
  vnis?: number;
  floatingIPs?: number;
  publicAddressRanges?: number;
  loadBalancers?: number;
  siteVPNs?: number;
  networks?: number;
}

export interface TenantCondition {
  type: string;
  status: string;
  reason?: string;
  message?: string;
}

export interface Tenant {
  name: string;
  namespaces: string[];
  allow: {
    networks?: string[];
    sharedNetworks?: string[];
    securityGroupIDs?: string[];
    floatingIPIDs?: string[];
    publicAddressRangeIDs?: string[];
  };
  quota: TenantCounts;
  used: TenantCounts;
  headroom: { floatingIPs?: number; publicAddressRanges?: number; checkedAt?: string };
  conditions: TenantCondition[];
  dryRun: boolean;
  /** The caller's role in this tenant. Set only when the caller is a tenant user. */
  role?: 'admin' | 'viewer';
}

export interface TenantDetail extends Tenant {
  untagged: string[];
  wouldRefuse: string[];
}

export interface UnassignedTenantResource {
  kind: 'floatingIP' | 'publicAddressRange';
  id: string;
  name: string;
  address?: string;
  orphaned?: boolean;
  formerTenant?: string;
}

// Site VPN (VPCSiteVPN). The BFF returns the custom resource as it is stored.
// A connection names its pre-shared key with pskRef; the key itself is never sent.
export interface SiteVPNConnectionSpec {
  name: string;
  enabled?: boolean;
  peerAddress: string;
  peerNetworks: string[];
  pskRef?: { name: string; key: string };
  // Provider gateway only: a certificate login (Secret names, never contents) and address translation.
  certRef?: string;
  peerID?: string;
  peerCARef?: string;
  translate?: { local: string; mapped: string }[];
}

export interface SiteVPNConnectionStatus {
  name: string;
  id?: string;
  state?: string; // Up, Down, Connecting or Disabled
  message?: string;
  since?: string;
  lastError?: string;
}

export interface SiteVPNCondition {
  type: string;
  status: string; // True, False or Unknown
  reason?: string;
  message?: string;
}

export interface SiteVPN {
  metadata: { name: string; namespace: string; creationTimestamp?: string };
  spec: {
    provider?: 'vpc' | 'gateway'; // who runs the VPN; absent means vpc
    gatewayRef?: string; // provider gateway: the VPCNetworkGateway that runs it
    mode: string; // route or policy
    subnetRef?: string;
    localNetworks?: string[];
    connections: SiteVPNConnectionSpec[];
  };
  status?: {
    phase?: string; // Pending, Provisioning, Ready, Degraded or Failed
    message?: string;
    zone?: string;
    publicIPs?: string[];
    vpnGatewayID?: string;
    connections?: SiteVPNConnectionStatus[];
    gateway?: string;
    activeMember?: number;
    conditions?: SiteVPNCondition[];
  };
}

// Distributed firewall. Field names match pkg/firewall (view.go, preview.go)
// and the BFF handler in cmd/bff/internal/handler/firewall.go.
export type FWCategory = 'Emergency' | 'Infrastructure' | 'Environment' | 'Application' | 'Default';
export type FWDirection = 'in' | 'out' | 'both';

export interface FWLayerStatus {
  layer: string; // OVN or VPC SG
  state: string; // Enforced, Pending or NotEnforceable
  reason?: string;
  objects?: string[];
}

export interface FWPeer {
  group?: string;
  cidr?: string;
  any?: boolean;
}

export interface FWService {
  protocol: string;
  port: number;
  endPort?: number;
}

export interface FWRule {
  name: string;
  action: string; // allow or deny
  direction: FWDirection;
  peers: FWPeer[];
  services?: FWService[];
  disabled?: boolean;
  enforce?: string; // Auto or PerimeterToo
}

export interface FirewallPolicy {
  apiVersion: 'vpc.rovs.ibm.com/v1alpha1';
  kind: 'FirewallPolicy';
  metadata: {
    name: string;
    creationTimestamp?: string;
    resourceVersion?: string;
    labels?: Record<string, string>;
    annotations?: Record<string, string>;
  };
  spec: {
    category: FWCategory;
    sequence: number;
    appliedTo: string[];
    defaultAction?: string;
    acknowledge?: boolean;
    suspended?: boolean;
    rules?: FWRule[];
  };
  status?: {
    observedGeneration?: number;
    rules?: { name: string; layers?: FWLayerStatus[] }[];
    conditions?: { type: string; status: string; reason?: string; message?: string }[];
  };
}

export interface GroupMember {
  vm: string;
  namespace: string;
  network: string;
  ip?: string;
  pending?: boolean;
  // primary is true for the pod network or a primary user-defined network.
  primary?: boolean;
}

export interface WorkloadGroup {
  apiVersion: 'vpc.rovs.ibm.com/v1alpha1';
  kind: 'WorkloadGroup';
  metadata: { name: string; creationTimestamp?: string; resourceVersion?: string };
  spec: {
    selector?: { matchLabels?: Record<string, string>; matchExpressions?: unknown[] };
    namespaces?: string[];
    networks?: string[];
    cidrs?: string[];
  };
  status?: {
    members?: GroupMember[];
    conditions?: { type: string; status: string; reason?: string; message?: string }[];
  };
}

// One line of the global rule list (RuleRow). For a Default policy's default
// action, `rule` is empty.
export interface FirewallRuleRow {
  position: number;
  category: FWCategory;
  policy: string;
  sequence: number;
  rule: string;
  appliedTo: string[];
  direction: FWDirection;
  action: string;
  peers: string[]; // "group:web", "10.0.0.0/8" or "any"
  services: string[]; // "TCP 443"; empty means all
  disabled: boolean;
  suspended: boolean;
  // running is true when the rule takes part in the operator's current pass.
  running: boolean;
  layers?: FWLayerStatus[];
  problem?: string;
  // Kind of each generated object, by name: NetworkPolicy or MultiNetworkPolicy.
  objectKinds?: Record<string, string>;
}

// One rule of a VPCNetworkGateway's own firewall. Rows keep the order the
// router pod applies them (lowest priority first, spec order for a tie).
export interface GatewayRuleRow {
  gateway: string;
  namespace: string;
  name: string;
  action: string;
  direction: string; // ingress or egress
  source?: string;
  destination?: string;
  protocol: string;
  port?: number;
  enabled: boolean;
  priority: number;
  // The gateway's status.phase. Its rules run only while it is Ready.
  phase: string;
}

export interface FirewallProblem {
  policy: string;
  reason: string;
}

export interface FirewallRulesView {
  rows: FirewallRuleRow[];
  gateway: GatewayRuleRow[];
  problems: FirewallProblem[];
}

export interface FirewallEffective {
  groups: string[];
  in: FirewallRuleRow[];
  out: FirewallRuleRow[];
}

export interface FirewallPreview {
  error?: string;
  rules: { rule: string; layers: { layer: string; network: string; why: string }[]; waiting: string[] }[];
  // Policies enforced today that saving would put in conflict.
  displaced?: string[];
  objects: { added: number; changed: number; removed: number };
}

export interface WorkloadGroupPreview {
  members: GroupMember[];
}

// Load balancers. Field names match api/v1alpha1/vpcloadbalancer_types.go and
// the BFF handler in cmd/bff/internal/handler/loadbalancers.go.
export type LBExposure = 'public' | 'vpc' | 'segment';
export type LBProtocol = 'tcp' | 'udp' | 'http' | 'https';

export interface LBRule {
  name: string;
  match: { host?: string; path?: string; header?: string; headerValue?: string };
  action: string; // forward, redirect or reject
  pool?: string;
  redirectURL?: string;
  redirectCode?: number;
}

export interface LBListener {
  name: string;
  protocol: LBProtocol;
  port: number;
  pool: string;
  tls?: { secretsManagerCRN?: string; secretRef?: string };
  rules?: LBRule[];
  maxConnections?: number;
  idleTimeoutSeconds?: number;
}

export interface LBLabelSelector {
  matchLabels?: Record<string, string>;
  matchExpressions?: unknown[];
}

export interface LBMembers {
  selector: LBLabelSelector;
  network: string;
  port: number;
  weight?: number;
  static?: { address: string; port?: number; weight?: number }[];
}

export interface LBMonitor {
  type: string;
  path?: string;
  port?: number;
  intervalSeconds?: number;
  timeoutSeconds?: number;
  maxRetries?: number;
  expectedCodes?: string;
}

export interface LBPool {
  name: string;
  protocol: LBProtocol;
  algorithm?: string;
  persistence?: string;
  proxyProtocol?: string;
  members: LBMembers;
  monitor: LBMonitor;
  backupPool?: string;
}

export interface LBMemberStatus {
  vm?: string;
  address: string;
  port: number;
  weight: number;
  health: string; // ok, faulted or unknown
}

export interface LBPoolStatus {
  name: string;
  members?: LBMemberStatus[];
}

export interface VPCLoadBalancer {
  apiVersion?: string;
  kind?: string;
  metadata: {
    name: string;
    namespace: string;
    resourceVersion?: string;
    generation?: number;
    creationTimestamp?: string;
    labels?: Record<string, string>;
  };
  spec: {
    exposure: LBExposure;
    engine?: string;
    placement: { network?: string; subnetID?: string; gateway?: string; vip?: string };
    listeners: LBListener[];
    pools: LBPool[];
    sourceNAT?: string;
    securityGroupIDs?: string[];
  };
  status?: {
    phase?: string; // Pending, Provisioning, Ready, Degraded or Failed
    message?: string;
    engine?: string;
    gateway?: { name: string; address?: string; reachable?: string };
    vpcLoadBalancer?: {
      id?: string;
      name?: string;
      hostname?: string;
      privateIPs?: string[];
      publicIPs?: string[];
      provisioningStatus?: string;
    };
    pools?: LBPoolStatus[];
    conditions?: { type: string; status: string; reason?: string; message?: string }[];
  };
}

export interface LBMemberPreview {
  members: { vm: string; address: string }[];
  // The gateway router could not be read: VMs it finds by DHCP lease are missing.
  leasesUnreadable?: boolean;
}

export interface LBMembersView {
  source: 'vpc' | 'status';
  stale: boolean;
  message?: string;
  pools: LBPoolStatus[];
}

// Site (VPCSite): this cluster's site in a prod and DR pair. The BFF returns the
// custom resource as it is stored.
export interface SiteGateway {
  namespace: string;
  name: string;
  ready: boolean;
  held?: string;
}

export interface VPCSite {
  metadata: { name: string; resourceVersion?: string };
  spec: {
    name: string;
    state: 'Active' | 'Standby';
    epoch: number;
    standbyMode?: 'Warm' | 'PilotLight';
    link?: { transitGatewayID: string; connectionID: string; peerConnectionID: string; sharedPrefixes: string[] };
  };
  status?: {
    phase?: string;
    state?: string;
    epoch?: number;
    networksReady?: boolean;
    link?: { healthy?: boolean; deniedOwn?: string[]; deniedPeer?: string[] };
    readiness?: string[];
    warnings?: string[];
    gateways?: SiteGateway[];
    publicAddresses?: { name: string; type: string; address?: string; applied: boolean }[];
    lastActivation?: { epoch: number; time: string; seconds: number };
  };
}

/** What an admin asks a traffic capture to record. Headers only, never payloads. */
export interface CaptureRequest {
  namespace: string;
  vm: string;
  seconds: number;
  proto?: 'tcp' | 'udp' | 'icmp';
  port?: number;
  peer?: string;
}

/** One capture of a VM; state is waiting, running or finished. */
export interface CaptureInfo {
  name: string;
  pod: string;
  namespace: string;
  vm: string;
  state: 'waiting' | 'running' | 'finished';
}
