import { consoleFetch } from '@openshift-console/dynamic-plugin-sdk';
import {
  VPC,
  Zone,
  SecurityGroup,
  SecurityGroupRule,
  NetworkACL,
  NetworkACLRule,
  Subnet,
  VirtualNetworkInterface,
  FloatingIP,
  ClusterInfo,
  NetworkDefinition,
  CreateNetworkRequest,
  NetworkTypesInfo,
  AddressPrefix,
  RoutingTable,
  Route,
  CreateRouteRequest,
  CreateSecurityGroupRequest,
  CreateNetworkACLRequest,
  CreateFloatingIPRequest,
  Tenant,
  TenantDetail,
  UnassignedTenantResource,
  UpdateFloatingIPRequest,
  ReservedIP,
  NamespaceInfo,
  CreateNamespaceRequest,
  PublicGateway,
  PublicAddressRange,
  CreatePARRequest,
  SubnetMetrics,
  ObservabilitySummary,
  NetworkGateway,
  OneToOneRule,
  SiteVPN,
  VPCSite,
  VPCLoadBalancer,
  LBPool,
  LBMemberPreview,
  LBMembersView,
  FirewallRulesView,
  FirewallEffective,
  FirewallPolicy,
  FirewallPreview,
  WorkloadGroup,
  WorkloadGroupPreview,
  CreateNetworkGatewayRequest,
  VPCVirtualMachine,
  CreateVPCVMRequest,
  ApiResponse,
  ApiError,
  TraceflowResult,
  TraceflowProbeResponse,
  TraceQuery,
  FlowWindow,
  FlowVMResponse,
  CaptureInfo,
  CaptureRequest,
  FlowTopResponse,
  FlowStatus,
} from './types';
import { toNetworkGateway } from './networkGatewayAdapter';
import type { TopologyMap, VMPath } from './topologyPath';

const BASE_URL = '/api/proxy/plugin/vpc-cni-lite/bff/api/v1';

/** Error codes for a thrown HTTP error whose body carries none (the auth gate's 401/403). */
const STATUS_CODES: Record<number, string> = {
  401: 'UNAUTHORIZED',
  403: 'FORBIDDEN',
  404: 'NOT_FOUND',
};

/**
 * BFF API client for VPC networking resources
 */
class VPCNetworkClient {
  private baseUrl: string;

  constructor(baseUrl: string = BASE_URL) {
    this.baseUrl = baseUrl;
  }

  /**
   * Helper method to make API calls
   */
  private async request<T>(
    method: string,
    endpoint: string,
    body?: Record<string, unknown>,
  ): Promise<ApiResponse<T>> {
    try {
      const url = `${this.baseUrl}${endpoint}`;
      const options: RequestInit = {
        method,
        headers: {
          'Content-Type': 'application/json',
        },
      };

      if (body) {
        options.body = JSON.stringify(body);
      }

      const response = await consoleFetch(url, options);

      if (!response.ok) {
        try {
          const body = await response.json();
          // BFF wraps errors as { error: { code, message } }
          const apiError: ApiError = body.error || body;
          return {
            error: {
              code: apiError.code || 'HTTP_ERROR',
              message: apiError.message || `HTTP ${response.status}: ${response.statusText}`,
            },
          };
        } catch {
          return {
            error: {
              code: 'HTTP_ERROR',
              message: `HTTP ${response.status}: ${response.statusText}`,
            },
          };
        }
      }

      const data = (await response.json()) as T;
      return { data };
    } catch (err) {
      const status = this.extractStatus(err);
      if (status === undefined) {
        return { error: { code: 'NETWORK_ERROR', message: this.extractErrorMessage(err) } };
      }
      return {
        error: {
          code: this.extractCode(err) ?? STATUS_CODES[status] ?? `HTTP_${status}`,
          message: this.extractErrorMessage(err),
          status,
        },
      };
    }
  }

  /**
   * The HTTP status of a thrown consoleFetch error. The SDK rejects on any
   * non-2xx with an HttpError whose `code` is the status and whose
   * `response` is the Response.
   */
  private extractStatus(err: unknown): number | undefined {
    if (!err || typeof err !== 'object') return undefined;
    const obj = err as { code?: unknown; status?: unknown; response?: { status?: unknown } };
    for (const v of [obj.response?.status, obj.code, obj.status]) {
      if (typeof v === 'number' && v >= 100 && v < 600) return v;
    }
    return undefined;
  }

  /** The BFF envelope's error code ({ error: { code } }) from a thrown HttpError. */
  private extractCode(err: unknown): string | undefined {
    const json = (err as { json?: { error?: unknown } } | null)?.json;
    const inner = json?.error;
    if (inner && typeof inner === 'object') {
      const code = (inner as { code?: unknown }).code;
      if (typeof code === 'string' && code) return code;
    }
    return undefined;
  }

  /**
   * Safely extract an error message from any thrown value.
   * consoleFetch may throw Error, Response-like objects, HttpError with .json,
   * plain objects, or strings — this handles all shapes.
   */
  private extractErrorMessage(err: unknown): string {
    if (typeof err === 'string') {
      return err;
    }
    if (err && typeof err === 'object') {
      const obj = err as Record<string, unknown>;
      // HttpError with json body (OpenShift Console SDK throws this on non-2xx)
      if (obj.json && typeof obj.json === 'object') {
        const json = obj.json as Record<string, unknown>;
        if (json.error && typeof json.error === 'object') {
          const inner = json.error as Record<string, unknown>;
          if (typeof inner.message === 'string') return inner.message;
        }
        if (typeof json.message === 'string') return json.message;
      }
      // Plain object with message (Error instances, HttpError, etc.)
      if (typeof obj.message === 'string' && obj.message) return obj.message;
      // Response-like with status/statusText
      if (typeof obj.status === 'number' && typeof obj.statusText === 'string') {
        return `HTTP ${obj.status}: ${obj.statusText}`;
      }
      // HttpError with only a numeric status and response
      if (typeof obj.status === 'number') {
        return `HTTP error ${obj.status}`;
      }
      // Last resort: try JSON.stringify to avoid [object Object]
      try {
        const s = JSON.stringify(err);
        if (s && s !== '{}') return s;
      } catch {
        // ignore
      }
    }
    return 'An unexpected error occurred';
  }

  // VPC Operations
  async listVPCs(region?: string): Promise<ApiResponse<VPC[]>> {
    const endpoint = region ? `/vpcs?region=${region}` : '/vpcs';
    return this.request<VPC[]>('GET', endpoint);
  }

  async getVPC(vpcId: string): Promise<ApiResponse<VPC>> {
    return this.request<VPC>('GET', `/vpcs/${vpcId}`);
  }

  async createVPC(vpc: Partial<VPC>): Promise<ApiResponse<VPC>> {
    return this.request<VPC>('POST', '/vpcs', vpc as Record<string, unknown>);
  }

  async updateVPC(vpcId: string, vpc: Partial<VPC>): Promise<ApiResponse<VPC>> {
    return this.request<VPC>('PATCH', `/vpcs/${vpcId}`, vpc as Record<string, unknown>);
  }

  async deleteVPC(vpcId: string): Promise<ApiResponse<void>> {
    return this.request<void>('DELETE', `/vpcs/${vpcId}`);
  }

  // Zone Operations
  async listZones(region?: string): Promise<ApiResponse<Zone[]>> {
    const endpoint = region ? `/zones?region=${region}` : '/zones';
    return this.request<Zone[]>('GET', endpoint);
  }

  async getZone(zoneId: string): Promise<ApiResponse<Zone>> {
    return this.request<Zone>('GET', `/zones/${zoneId}`);
  }

  // Subnet Operations
  async listSubnets(vpcId?: string): Promise<ApiResponse<Subnet[]>> {
    const endpoint = vpcId ? `/subnets?vpcId=${vpcId}` : '/subnets';
    return this.request<Subnet[]>('GET', endpoint);
  }

  async getSubnet(subnetId: string): Promise<ApiResponse<Subnet>> {
    return this.request<Subnet>('GET', `/subnets/${subnetId}`);
  }

  async createSubnet(subnet: Partial<Subnet>): Promise<ApiResponse<Subnet>> {
    return this.request<Subnet>('POST', '/subnets', subnet as Record<string, unknown>);
  }

  async updateSubnet(subnetId: string, subnet: Partial<Subnet>): Promise<ApiResponse<Subnet>> {
    return this.request<Subnet>('PATCH', `/subnets/${subnetId}`, subnet as Record<string, unknown>);
  }

  async deleteSubnet(subnetId: string): Promise<ApiResponse<void>> {
    return this.request<void>('DELETE', `/subnets/${subnetId}`);
  }

  async listSubnetReservedIPs(subnetId: string): Promise<ApiResponse<ReservedIP[]>> {
    return this.request<ReservedIP[]>('GET', `/subnets/${subnetId}/reserved-ips`);
  }

  async getSubnetMetrics(
    name: string,
    namespace?: string,
    range?: string,
  ): Promise<ApiResponse<SubnetMetrics>> {
    const params = new URLSearchParams();
    if (namespace) params.set('namespace', namespace);
    if (range) params.set('range', range);
    const qs = params.toString();
    return this.request<SubnetMetrics>('GET', `/subnets/${name}/metrics${qs ? `?${qs}` : ''}`);
  }

  async getObservabilitySummary(range?: string, step?: string): Promise<ApiResponse<ObservabilitySummary>> {
    const params = new URLSearchParams();
    if (range) params.set('range', range);
    if (step) params.set('step', step);
    const qs = params.toString();
    return this.request<ObservabilitySummary>('GET', `/observability/summary${qs ? `?${qs}` : ''}`);
  }

  // Virtual Network Interface Operations
  async listVNIs(subnetId?: string): Promise<ApiResponse<VirtualNetworkInterface[]>> {
    const endpoint = subnetId ? `/vnis?subnetId=${subnetId}` : '/vnis';
    return this.request<VirtualNetworkInterface[]>('GET', endpoint);
  }

  async getVNI(vniId: string): Promise<ApiResponse<VirtualNetworkInterface>> {
    return this.request<VirtualNetworkInterface>('GET', `/vnis/${vniId}`);
  }

  async createVNI(vni: Partial<VirtualNetworkInterface>): Promise<ApiResponse<VirtualNetworkInterface>> {
    return this.request<VirtualNetworkInterface>('POST', '/vnis', vni as Record<string, unknown>);
  }

  async updateVNI(vniId: string, vni: Partial<VirtualNetworkInterface>): Promise<ApiResponse<VirtualNetworkInterface>> {
    return this.request<VirtualNetworkInterface>('PATCH', `/vnis/${vniId}`, vni as Record<string, unknown>);
  }

  async deleteVNI(vniId: string): Promise<ApiResponse<void>> {
    return this.request<void>('DELETE', `/vnis/${vniId}`);
  }

  // Floating IP Operations
  async listFloatingIPs(vpcId?: string, zone?: string): Promise<ApiResponse<FloatingIP[]>> {
    let endpoint = '/floating-ips';
    const params: string[] = [];
    if (vpcId) params.push(`vpcId=${vpcId}`);
    if (zone) params.push(`zone=${zone}`);
    if (params.length > 0) endpoint += `?${params.join('&')}`;
    return this.request<FloatingIP[]>('GET', endpoint);
  }

  async getFloatingIP(floatingIpId: string): Promise<ApiResponse<FloatingIP>> {
    return this.request<FloatingIP>('GET', `/floating-ips/${floatingIpId}`);
  }

  async createFloatingIP(floatingIp: CreateFloatingIPRequest): Promise<ApiResponse<FloatingIP>> {
    return this.request<FloatingIP>('POST', '/floating-ips', floatingIp as unknown as Record<string, unknown>);
  }

  async updateFloatingIP(floatingIpId: string, req: UpdateFloatingIPRequest): Promise<ApiResponse<FloatingIP>> {
    return this.request<FloatingIP>('PATCH', `/floating-ips/${floatingIpId}`, req as unknown as Record<string, unknown>);
  }

  async deleteFloatingIP(floatingIpId: string): Promise<ApiResponse<void>> {
    return this.request<void>('DELETE', `/floating-ips/${floatingIpId}`);
  }

  // Site operations. confirm is the site name the admin typed.
  async listSites(): Promise<ApiResponse<VPCSite[]>> {
    return this.request<VPCSite[]>('GET', '/sites');
  }

  async activateSite(name: string, confirm: string): Promise<ApiResponse<VPCSite>> {
    return this.request<VPCSite>('POST', `/sites/${encodeURIComponent(name)}/activate`, { confirm });
  }

  async deactivateSite(name: string, confirm: string): Promise<ApiResponse<VPCSite>> {
    return this.request<VPCSite>('POST', `/sites/${encodeURIComponent(name)}/deactivate`, { confirm });
  }

  // Site VPN Operations
  async listSiteVPNs(): Promise<ApiResponse<SiteVPN[]>> {
    return this.request<SiteVPN[]>('GET', '/site-vpns');
  }

  async getSiteVPN(name: string, namespace: string): Promise<ApiResponse<SiteVPN>> {
    return this.request<SiteVPN>('GET', `/site-vpns/${encodeURIComponent(name)}?namespace=${encodeURIComponent(namespace)}`);
  }

  async setSiteVPNConnectionEnabled(
    namespace: string,
    name: string,
    connection: string,
    enabled: boolean,
  ): Promise<ApiResponse<SiteVPN>> {
    return this.request<SiteVPN>(
      'PUT',
      `/site-vpns/${encodeURIComponent(name)}/connections/${encodeURIComponent(connection)}/enabled?namespace=${encodeURIComponent(namespace)}`,
      { enabled },
    );
  }

  // Load balancers. The BFF writes them after checking the caller's rights in the namespace.
  async listLoadBalancers(): Promise<ApiResponse<VPCLoadBalancer[]>> {
    return this.request<VPCLoadBalancer[]>('GET', '/loadbalancers');
  }

  async getLoadBalancer(name: string, namespace: string): Promise<ApiResponse<VPCLoadBalancer>> {
    return this.request<VPCLoadBalancer>('GET', `/loadbalancers/${encodeURIComponent(name)}?namespace=${encodeURIComponent(namespace)}`);
  }

  async createLoadBalancer(lb: VPCLoadBalancer): Promise<ApiResponse<VPCLoadBalancer>> {
    return this.request<VPCLoadBalancer>('POST', '/loadbalancers', lb as unknown as Record<string, unknown>);
  }

  async updateLoadBalancer(lb: VPCLoadBalancer): Promise<ApiResponse<VPCLoadBalancer>> {
    return this.request<VPCLoadBalancer>(
      'PUT',
      `/loadbalancers/${encodeURIComponent(lb.metadata.name)}?namespace=${encodeURIComponent(lb.metadata.namespace)}`,
      lb as unknown as Record<string, unknown>,
    );
  }

  async deleteLoadBalancer(name: string, namespace: string): Promise<ApiResponse<void>> {
    return this.request<void>('DELETE', `/loadbalancers/${encodeURIComponent(name)}?namespace=${encodeURIComponent(namespace)}`);
  }

  // gateway names the gateway the pool's load balancer is in, so VMs it finds
  // by DHCP lease are previewed too.
  async previewLoadBalancerMembers(namespace: string, pool: LBPool, gateway?: string): Promise<ApiResponse<LBMemberPreview>> {
    const body = gateway ? { namespace, pool, gateway } : { namespace, pool };
    return this.request<LBMemberPreview>('POST', '/loadbalancers/preview', body as unknown as Record<string, unknown>);
  }

  async getLoadBalancerMembers(name: string, namespace: string): Promise<ApiResponse<LBMembersView>> {
    return this.request<LBMembersView>(
      'GET',
      `/loadbalancers/${encodeURIComponent(name)}/members?namespace=${encodeURIComponent(namespace)}`,
    );
  }

  // Distributed firewall (read-only views; writes go through the k8s API)
  async getFirewallRules(): Promise<ApiResponse<FirewallRulesView>> {
    return this.request<FirewallRulesView>('GET', '/firewall/rules');
  }

  async listWorkloadGroups(): Promise<ApiResponse<WorkloadGroup[]>> {
    return this.request<WorkloadGroup[]>('GET', '/firewall/groups');
  }

  async getFirewallEffective(namespace: string, vm: string): Promise<ApiResponse<FirewallEffective>> {
    return this.request<FirewallEffective>(
      'GET',
      `/firewall/effective?namespace=${encodeURIComponent(namespace)}&vm=${encodeURIComponent(vm)}`,
    );
  }

  async previewFirewallPolicy(policy: FirewallPolicy): Promise<ApiResponse<FirewallPreview>> {
    return this.request<FirewallPreview>('POST', '/firewall/preview', { policy } as unknown as Record<string, unknown>);
  }

  async previewWorkloadGroup(group: WorkloadGroup): Promise<ApiResponse<WorkloadGroupPreview>> {
    return this.request<WorkloadGroupPreview>('POST', '/firewall/preview', { group } as unknown as Record<string, unknown>);
  }

  // Tenant Operations
  async listTenants(): Promise<ApiResponse<Tenant[]>> {
    return this.request<Tenant[]>('GET', '/tenants');
  }

  async getTenant(name: string): Promise<ApiResponse<TenantDetail>> {
    return this.request<TenantDetail>('GET', `/tenants/${encodeURIComponent(name)}`);
  }

  async listUnassignedTenantResources(): Promise<ApiResponse<UnassignedTenantResource[]>> {
    return this.request<UnassignedTenantResource[]>('GET', '/tenants/unassigned');
  }

  async assignTenantResource(name: string, kind: string, id: string): Promise<ApiResponse<void>> {
    return this.request<void>('POST', `/tenants/${encodeURIComponent(name)}/assign`, { kind, id });
  }

  // Public Gateway Operations
  async listPublicGateways(vpcId?: string): Promise<ApiResponse<PublicGateway[]>> {
    const endpoint = vpcId ? `/public-gateways?vpcId=${vpcId}` : '/public-gateways';
    return this.request<PublicGateway[]>('GET', endpoint);
  }

  // Security Group Operations
  async listSecurityGroups(vpcId?: string): Promise<ApiResponse<SecurityGroup[]>> {
    const endpoint = vpcId ? `/security-groups?vpcId=${vpcId}` : '/security-groups';
    return this.request<SecurityGroup[]>('GET', endpoint);
  }

  async getSecurityGroup(sgId: string): Promise<ApiResponse<SecurityGroup>> {
    return this.request<SecurityGroup>('GET', `/security-groups/${sgId}`);
  }

  async createSecurityGroup(sg: CreateSecurityGroupRequest): Promise<ApiResponse<SecurityGroup>> {
    return this.request<SecurityGroup>('POST', '/security-groups', sg as unknown as Record<string, unknown>);
  }

  async updateSecurityGroup(sgId: string, sg: Partial<SecurityGroup>): Promise<ApiResponse<SecurityGroup>> {
    return this.request<SecurityGroup>('PATCH', `/security-groups/${sgId}`, sg as Record<string, unknown>);
  }

  async deleteSecurityGroup(sgId: string): Promise<ApiResponse<void>> {
    return this.request<void>('DELETE', `/security-groups/${sgId}`);
  }

  async addSecurityGroupRule(sgId: string, rule: SecurityGroupRule): Promise<ApiResponse<SecurityGroupRule>> {
    return this.request<SecurityGroupRule>('POST', `/security-groups/${sgId}/rules`, rule as unknown as Record<string, unknown>);
  }

  async updateSecurityGroupRule(
    sgId: string,
    ruleId: string,
    rule: Partial<SecurityGroupRule>,
  ): Promise<ApiResponse<SecurityGroupRule>> {
    return this.request<SecurityGroupRule>('PATCH', `/security-groups/${sgId}/rules/${ruleId}`, rule as Record<string, unknown>);
  }

  async deleteSecurityGroupRule(sgId: string, ruleId: string): Promise<ApiResponse<void>> {
    return this.request<void>('DELETE', `/security-groups/${sgId}/rules/${ruleId}`);
  }

  // Network ACL Operations
  async listNetworkACLs(vpcId?: string): Promise<ApiResponse<NetworkACL[]>> {
    const endpoint = vpcId ? `/network-acls?vpcId=${vpcId}` : '/network-acls';
    return this.request<NetworkACL[]>('GET', endpoint);
  }

  async getNetworkACL(aclId: string): Promise<ApiResponse<NetworkACL>> {
    return this.request<NetworkACL>('GET', `/network-acls/${aclId}`);
  }

  async createNetworkACL(acl: CreateNetworkACLRequest): Promise<ApiResponse<NetworkACL>> {
    return this.request<NetworkACL>('POST', '/network-acls', acl as unknown as Record<string, unknown>);
  }

  async updateNetworkACL(aclId: string, acl: Partial<NetworkACL>): Promise<ApiResponse<NetworkACL>> {
    return this.request<NetworkACL>('PATCH', `/network-acls/${aclId}`, acl as Record<string, unknown>);
  }

  async deleteNetworkACL(aclId: string): Promise<ApiResponse<void>> {
    return this.request<void>('DELETE', `/network-acls/${aclId}`);
  }

  async addNetworkACLRule(aclId: string, rule: NetworkACLRule): Promise<ApiResponse<NetworkACLRule>> {
    return this.request<NetworkACLRule>('POST', `/network-acls/${aclId}/rules`, rule as unknown as Record<string, unknown>);
  }

  async updateNetworkACLRule(
    aclId: string,
    ruleId: string,
    rule: Partial<NetworkACLRule>,
  ): Promise<ApiResponse<NetworkACLRule>> {
    return this.request<NetworkACLRule>('PATCH', `/network-acls/${aclId}/rules/${ruleId}`, rule as Record<string, unknown>);
  }

  async deleteNetworkACLRule(aclId: string, ruleId: string): Promise<ApiResponse<void>> {
    return this.request<void>('DELETE', `/network-acls/${aclId}/rules/${ruleId}`);
  }

  // Cluster Info
  async getClusterInfo(): Promise<ApiResponse<ClusterInfo>> {
    return this.request<ClusterInfo>('GET', '/cluster-info');
  }

  // Topology Operations
  async getTopologyMap(refresh = false): Promise<ApiResponse<TopologyMap>> {
    return this.request<TopologyMap>('GET', `/topology/map${refresh ? '?refresh=true' : ''}`);
  }

  async getVMPath(namespace: string, name: string, refresh = false): Promise<ApiResponse<VMPath>> {
    const params = new URLSearchParams({ namespace, name });
    if (refresh) params.set('refresh', 'true');
    return this.request<VMPath>('GET', `/topology/vm-path?${params.toString()}`);
  }

  /** A trace worked out from the rules: no packet is sent. */
  async traceflow(q: TraceQuery): Promise<ApiResponse<TraceflowResult>> {
    const params = new URLSearchParams({ src: q.src, dst: q.dst, proto: q.proto });
    if (q.port !== undefined) params.set('port', String(q.port));
    if (q.srcPort !== undefined) params.set('srcPort', String(q.srcPort));
    return this.request<TraceflowResult>('GET', `/traceflow?${params.toString()}`);
  }

  /** Whether the real test packet is switched on (an admin sees true only when the chart turned it on). */
  async traceProbeEnabled(): Promise<boolean> {
    const resp = await this.request<{ enabled: boolean }>('GET', '/traceflow/probe');
    return !resp.error && resp.data?.enabled === true;
  }

  /** Sends one real test packet along the same path a trace worked out (admin only). */
  async traceProbe(q: TraceQuery): Promise<ApiResponse<TraceflowProbeResponse>> {
    const params = new URLSearchParams({ src: q.src, dst: q.dst, proto: q.proto });
    if (q.port !== undefined) params.set('port', String(q.port));
    if (q.srcPort !== undefined) params.set('srcPort', String(q.srcPort));
    return this.request<TraceflowProbeResponse>('POST', `/traceflow/probe?${params.toString()}`);
  }

  /** Traffic of one VM. A 404 with code FLOW_MONITORING_OFF means the feature is off. */
  async flowsVM(namespace: string, name: string, win: FlowWindow): Promise<ApiResponse<FlowVMResponse>> {
    const params = new URLSearchParams({ namespace, name });
    this.setFlowWindow(params, win);
    return this.request<FlowVMResponse>('GET', `/flows/vm?${params.toString()}`);
  }

  /** Captures of one VM (admin only). */
  async captureList(namespace: string, vm: string): Promise<ApiResponse<CaptureInfo[]>> {
    const params = new URLSearchParams({ namespace, vm });
    return this.request<CaptureInfo[]>('GET', `/captures?${params.toString()}`);
  }

  /** Starts a header-only capture of one VM, 1 to 3600 seconds (admin only). */
  async captureStart(req: CaptureRequest): Promise<ApiResponse<CaptureInfo>> {
    return this.request<CaptureInfo>('POST', '/captures', { ...req });
  }

  /** The text of a capture, or an error. */
  async captureText(namespace: string, vm: string, name: string): Promise<ApiResponse<string>> {
    try {
      const res = await consoleFetch(`${this.baseUrl}/captures/${encodeURIComponent(namespace)}/${encodeURIComponent(vm)}/${encodeURIComponent(name)}/log`);
      if (!res.ok) {
        let message = `HTTP ${res.status}`;
        try {
          const b = await res.json();
          message = (b.error || b).message || message;
        } catch { /* keep the status text */ }
        return { error: { code: res.status === 403 ? 'CAPTURE_FORBIDDEN' : 'HTTP_ERROR', message } };
      }
      return { data: await res.text() };
    } catch (err) {
      return { error: { code: 'NETWORK_ERROR', message: this.extractErrorMessage(err) } };
    }
  }

  async flowsTop(win: FlowWindow, limit = 20): Promise<ApiResponse<FlowTopResponse>> {
    const params = new URLSearchParams({ limit: String(limit) });
    this.setFlowWindow(params, win);
    return this.request<FlowTopResponse>('GET', `/flows/top?${params.toString()}`);
  }

  async flowsStatus(): Promise<ApiResponse<FlowStatus>> {
    return this.request<FlowStatus>('GET', '/flows/status');
  }

  private setFlowWindow(params: URLSearchParams, win: FlowWindow): void {
    if (win.kind === 'live') {
      params.set('window', 'live');
    } else {
      params.set('from', win.from);
      params.set('to', win.to);
    }
  }

  // Network (CUDN/UDN) Operations
  async listCUDNs(): Promise<ApiResponse<NetworkDefinition[]>> {
    return this.request<NetworkDefinition[]>('GET', '/cudns');
  }

  async getCUDN(name: string): Promise<ApiResponse<NetworkDefinition>> {
    return this.request<NetworkDefinition>('GET', `/cudns/${name}`);
  }

  async createCUDN(network: CreateNetworkRequest): Promise<ApiResponse<NetworkDefinition>> {
    return this.request<NetworkDefinition>('POST', '/cudns', network as unknown as Record<string, unknown>);
  }

  async deleteCUDN(name: string): Promise<ApiResponse<void>> {
    return this.request<void>('DELETE', `/cudns/${name}`);
  }

  async getUDN(namespace: string, name: string): Promise<ApiResponse<NetworkDefinition>> {
    return this.request<NetworkDefinition>('GET', `/udns/${namespace}/${name}`);
  }

  async listUDNs(namespace?: string): Promise<ApiResponse<NetworkDefinition[]>> {
    const endpoint = namespace ? `/udns?namespace=${namespace}` : '/udns';
    return this.request<NetworkDefinition[]>('GET', endpoint);
  }

  async createUDN(network: CreateNetworkRequest): Promise<ApiResponse<NetworkDefinition>> {
    return this.request<NetworkDefinition>('POST', '/udns', network as unknown as Record<string, unknown>);
  }

  async deleteUDN(namespace: string, name: string): Promise<ApiResponse<void>> {
    return this.request<void>('DELETE', `/udns/${namespace}/${name}`);
  }

  async getNetworkTypes(): Promise<ApiResponse<NetworkTypesInfo>> {
    return this.request<NetworkTypesInfo>('GET', '/network-types');
  }

  // Namespace Operations
  async listNamespaces(label?: string): Promise<ApiResponse<NamespaceInfo[]>> {
    const endpoint = label ? `/namespaces?label=${encodeURIComponent(label)}` : '/namespaces';
    return this.request<NamespaceInfo[]>('GET', endpoint);
  }

  async createNamespace(req: CreateNamespaceRequest): Promise<ApiResponse<NamespaceInfo>> {
    return this.request<NamespaceInfo>('POST', '/namespaces', req as unknown as Record<string, unknown>);
  }

  // Address Prefix Operations
  async listAddressPrefixes(vpcId?: string): Promise<ApiResponse<AddressPrefix[]>> {
    const endpoint = vpcId ? `/address-prefixes?vpc_id=${vpcId}` : '/address-prefixes';
    return this.request<AddressPrefix[]>('GET', endpoint);
  }

  async createAddressPrefix(opts: {
    vpcId?: string;
    cidr: string;
    zone: string;
    name?: string;
  }): Promise<ApiResponse<AddressPrefix>> {
    return this.request<AddressPrefix>('POST', '/address-prefixes', opts as unknown as Record<string, unknown>);
  }

  // Routing Table and Route Operations
  async listRoutingTables(): Promise<ApiResponse<RoutingTable[]>> {
    return this.request<RoutingTable[]>('GET', '/routing-tables');
  }

  async getRoutingTable(rtId: string): Promise<ApiResponse<RoutingTable>> {
    return this.request<RoutingTable>('GET', `/routing-tables/${rtId}`);
  }

  async listRoutes(rtId: string): Promise<ApiResponse<Route[]>> {
    return this.request<Route[]>('GET', `/routing-tables/${rtId}/routes`);
  }

  async createRoute(rtId: string, route: CreateRouteRequest): Promise<ApiResponse<Route>> {
    return this.request<Route>('POST', `/routing-tables/${rtId}/routes`, route as unknown as Record<string, unknown>);
  }

  async deleteRoute(rtId: string, routeId: string): Promise<ApiResponse<void>> {
    return this.request<void>('DELETE', `/routing-tables/${rtId}/routes/${routeId}`);
  }

  // PAR (Public Address Range) Operations
  async listPARs(): Promise<ApiResponse<PublicAddressRange[]>> {
    return this.request<PublicAddressRange[]>('GET', '/pars');
  }

  async getPAR(id: string): Promise<ApiResponse<PublicAddressRange>> {
    return this.request<PublicAddressRange>('GET', `/pars/${id}`);
  }

  async createPAR(req: CreatePARRequest): Promise<ApiResponse<PublicAddressRange>> {
    return this.request<PublicAddressRange>('POST', '/pars', req as unknown as Record<string, unknown>);
  }

  async deletePAR(id: string): Promise<ApiResponse<void>> {
    return this.request<void>('DELETE', `/pars/${id}`);
  }

  // Network Gateway Operations. The BFF returns raw VPCNetworkGateway custom
  // resources; toNetworkGateway flattens them into the console model (the list
  // page rendered empty names/phases without it).
  async listNetworkGateways(namespace?: string): Promise<ApiResponse<NetworkGateway[]>> {
    const params = namespace ? `?namespace=${encodeURIComponent(namespace)}` : '';
    const resp = await this.request<NetworkGateway[]>('GET', `/network-gateways${params}`);
    if (Array.isArray(resp.data)) {
      return { ...resp, data: resp.data.map(toNetworkGateway) };
    }
    return resp;
  }

  async getNetworkGateway(name: string, namespace: string): Promise<ApiResponse<NetworkGateway>> {
    const resp = await this.request<NetworkGateway>('GET', `/network-gateways/${encodeURIComponent(name)}?namespace=${encodeURIComponent(namespace)}`);
    if (resp.data) {
      return { ...resp, data: toNetworkGateway(resp.data) };
    }
    return resp;
  }

  async createNetworkGateway(data: CreateNetworkGatewayRequest): Promise<ApiResponse<NetworkGateway>> {
    // The BFF treats the request body as a raw VPCNetworkGateway object and
    // reads metadata.name, so send a proper k8s object — a flat { name, ... }
    // leaves metadata.name empty and the API server rejects the create.
    const body = {
      apiVersion: 'vpc.rovs.ibm.com/v1alpha1',
      kind: 'VPCNetworkGateway',
      metadata: { name: data.name, namespace: data.namespace },
      spec: data.spec,
    };
    const resp = await this.request<NetworkGateway>('POST', `/network-gateways?namespace=${encodeURIComponent(data.namespace)}`, body as unknown as Record<string, unknown>);
    if (resp.data) {
      return { ...resp, data: toNetworkGateway(resp.data) };
    }
    return resp;
  }

  async deleteNetworkGateway(name: string, namespace: string): Promise<ApiResponse<void>> {
    return this.request<void>('DELETE', `/network-gateways/${encodeURIComponent(name)}?namespace=${encodeURIComponent(namespace)}`);
  }

  async switchoverNetworkGateway(name: string, namespace: string): Promise<ApiResponse<{ requested: boolean }>> {
    return this.request<{ requested: boolean }>('POST', `/network-gateways/${encodeURIComponent(name)}/switchover?namespace=${encodeURIComponent(namespace)}`);
  }

  async setNetworkGatewayOneToOne(name: string, namespace: string, mappings: OneToOneRule[]): Promise<ApiResponse<unknown>> {
    return this.request<unknown>('PUT', `/network-gateways/${encodeURIComponent(name)}/one-to-one?namespace=${encodeURIComponent(namespace)}`, { mappings });
  }

  async addNetworkToGateway(
    gatewayName: string,
    gatewayNamespace: string,
    network: { name: string; kind: string; namespace?: string; address: string },
  ): Promise<ApiResponse<NetworkGateway>> {
    return this.request<NetworkGateway>(
      'POST',
      `/network-gateways/${encodeURIComponent(gatewayName)}/networks?namespace=${encodeURIComponent(gatewayNamespace)}`,
      network as unknown as Record<string, unknown>,
    );
  }

  async getNetworkGatewayLeases(name: string, namespace: string): Promise<ApiResponse<any[]>> {
    return this.request<any[]>('GET', `/network-gateways/${encodeURIComponent(name)}/leases?namespace=${encodeURIComponent(namespace)}`);
  }

  async getNetworkGatewayMetricsSummary(name: string, namespace: string): Promise<ApiResponse<any>> {
    return this.request<any>('GET', `/network-gateways/${encodeURIComponent(name)}/metrics/summary?namespace=${encodeURIComponent(namespace)}`);
  }

  // VPC Virtual Machine Operations
  async listVPCVMs(namespace?: string): Promise<ApiResponse<VPCVirtualMachine[]>> {
    const params = namespace ? `?namespace=${encodeURIComponent(namespace)}` : '';
    return this.request<VPCVirtualMachine[]>('GET', `/vpcvms${params}`);
  }

  async getVPCVM(namespace: string, name: string): Promise<ApiResponse<VPCVirtualMachine>> {
    return this.request<VPCVirtualMachine>(
      'GET',
      `/vpcvms/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}`,
    );
  }

  async createVPCVM(body: CreateVPCVMRequest): Promise<ApiResponse<VPCVirtualMachine>> {
    return this.request<VPCVirtualMachine>('POST', '/vpcvms', body as unknown as Record<string, unknown>);
  }

  async deleteVPCVM(namespace: string, name: string): Promise<ApiResponse<void>> {
    return this.request<void>('DELETE', `/vpcvms/${namespace}/${name}`);
  }
}

// Export singleton instance
export const apiClient = new VPCNetworkClient();
export default apiClient;
