import { useCallback, useEffect, useRef, useState } from 'react';
import { useK8sWatchResource } from '@openshift-console/dynamic-plugin-sdk';
import { apiClient } from './client';
import {
  VPC,
  Zone,
  SecurityGroup,
  NetworkACL,
  Subnet,
  VirtualNetworkInterface,
  FloatingIP,
  Tenant,
  TenantDetail,
  UnassignedTenantResource,
  ClusterInfo,
  VPCSubnet,
  VirtualNetworkInterfaceResource,
  VLANAttachmentResource,
  FloatingIPResource,
  NetworkDefinition,
  NetworkTypesInfo,
  AddressPrefix,
  RoutingTable,
  Route,
  ReservedIP,
  PublicGateway,
  NamespaceInfo,
  SubnetMetrics,
  ObservabilitySummary,
  NetworkGateway,
  SiteVPN,
  VPCSite,
  VPCLoadBalancer,
  LBMembersView,
  FirewallRulesView,
  FirewallEffective,
  WorkloadGroup,
  FirewallPolicy,
  VPCVirtualMachine,
  ApiResponse,
  ApiError,
} from './types';
import {
  VPCSubnetModel,
  VirtualNetworkInterfaceModel,
  VLANAttachmentModel,
  FloatingIPModel,
} from './k8s';

// Generic hook for BFF API calls
function useBFFData<T>(
  fetchFn: () => Promise<ApiResponse<T>>,
  dependencies: unknown[] = [],
): {
  data: T | null;
  loading: boolean;
  error: ApiError | null;
  refetch: () => void;
} {
  const [data, setData] = useState<T | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<ApiError | null>(null);
  const [fetchCount, setFetchCount] = useState(0);
  const refetch = useCallback(() => setFetchCount((c) => c + 1), []);

  useEffect(() => {
    let mounted = true;

    const fetchData = async () => {
      setLoading(true);
      const response = await fetchFn();
      if (mounted) {
        if (response.error) {
          setError(response.error);
          setData(null);
        } else {
          setData(response.data || null);
          setError(null);
        }
        setLoading(false);
      }
    };

    fetchData();

    return () => {
      mounted = false;
    };
  }, [...dependencies, fetchCount]);

  return { data, loading, error, refetch };
}

// Cluster Info Hook
export function useClusterInfo(): {
  clusterInfo: ClusterInfo | null;
  loading: boolean;
  error: ApiError | null;
  isROVS: boolean;
} {
  const { data: clusterInfo, loading, error } = useBFFData(
    () => apiClient.getClusterInfo(),
    [],
  );
  return {
    clusterInfo,
    loading,
    error,
    isROVS: clusterInfo?.clusterMode === 'rovs',
  };
}

// VPC Hooks
export function useVPCs(region?: string): {
  vpcs: VPC[] | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data: vpcs, loading, error } = useBFFData(
    () => apiClient.listVPCs(region),
    [region],
  );
  return { vpcs, loading, error };
}

export function useVPC(vpcId: string): {
  vpc: VPC | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data: vpc, loading, error } = useBFFData(
    () => apiClient.getVPC(vpcId),
    [vpcId],
  );
  return { vpc, loading, error };
}

// Zone Hooks
export function useZones(region?: string): {
  zones: Zone[] | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data: zones, loading, error } = useBFFData(
    () => apiClient.listZones(region),
    [region],
  );
  return { zones, loading, error };
}

export function useZone(zoneId: string): {
  zone: Zone | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data: zone, loading, error } = useBFFData(
    () => apiClient.getZone(zoneId),
    [zoneId],
  );
  return { zone, loading, error };
}

// Subnet Hooks
export function useSubnets(vpcId?: string): {
  subnets: Subnet[] | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data: subnets, loading, error } = useBFFData(
    () => apiClient.listSubnets(vpcId),
    [vpcId],
  );
  return { subnets, loading, error };
}

export function useSubnet(subnetId: string): {
  subnet: Subnet | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data: subnet, loading, error } = useBFFData(
    () => apiClient.getSubnet(subnetId),
    [subnetId],
  );
  return { subnet, loading, error };
}

// Reserved IP Hooks
export function useSubnetReservedIPs(subnetId: string): {
  reservedIPs: ReservedIP[] | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data: reservedIPs, loading, error } = useBFFData(
    () => apiClient.listSubnetReservedIPs(subnetId),
    [subnetId],
  );
  return { reservedIPs, loading, error };
}

// Subnet Metrics Hook (polling)
const SUBNET_METRICS_POLL_INTERVAL = 30000;

export function useSubnetMetrics(name: string, namespace?: string, range = '1h') {
  return useBFFDataPolling<SubnetMetrics>(
    () => name ? apiClient.getSubnetMetrics(name, namespace, range) : Promise.resolve({ data: undefined }),
    SUBNET_METRICS_POLL_INTERVAL,
    [name, namespace, range],
  );
}

// Observability Summary Hook
export function useObservabilitySummary(range?: string): {
  summary: ObservabilitySummary | null;
  loading: boolean;
  error: ApiError | null;
  refetch: () => void;
} {
  const { data: summary, loading, error, refetch } = useBFFData(
    () => apiClient.getObservabilitySummary(range),
    [range],
  );
  return { summary, loading, error, refetch };
}

// Virtual Network Interface Hooks
export function useVNIs(subnetId?: string): {
  vnis: VirtualNetworkInterface[] | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data: vnis, loading, error } = useBFFData(
    () => apiClient.listVNIs(subnetId),
    [subnetId],
  );
  return { vnis, loading, error };
}

export function useVNI(vniId: string): {
  vni: VirtualNetworkInterface | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data: vni, loading, error } = useBFFData(
    () => apiClient.getVNI(vniId),
    [vniId],
  );
  return { vni, loading, error };
}

// Site Hooks
export function useSites(): { sites: VPCSite[] | null; loading: boolean; error: ApiError | null; refetch: () => void } {
  const { data: sites, loading, error, refetch } = useBFFData(() => apiClient.listSites(), []);
  return { sites, loading, error, refetch };
}

// Site VPN Hooks
export function useSiteVPNs(): { siteVPNs: SiteVPN[] | null; loading: boolean; error: ApiError | null; refetch: () => void } {
  const { data: siteVPNs, loading, error, refetch } = useBFFData(() => apiClient.listSiteVPNs(), []);
  return { siteVPNs, loading, error, refetch };
}

export function useSiteVPN(name: string, namespace: string): {
  siteVPN: SiteVPN | null;
  loading: boolean;
  error: ApiError | null;
  refetch: () => void;
} {
  const { data: siteVPN, loading, error, refetch } = useBFFData(() => apiClient.getSiteVPN(name, namespace), [name, namespace]);
  return { siteVPN, loading, error, refetch };
}

// Load balancer Hooks
export function useLoadBalancers(): { loadBalancers: VPCLoadBalancer[] | null; loading: boolean; error: ApiError | null; refetch: () => void } {
  const { data: loadBalancers, loading, error, refetch } = useBFFData(() => apiClient.listLoadBalancers(), []);
  return { loadBalancers, loading, error, refetch };
}

export function useLoadBalancer(name: string, namespace: string): {
  loadBalancer: VPCLoadBalancer | null;
  loading: boolean;
  error: ApiError | null;
  refetch: () => void;
} {
  const { data: loadBalancer, loading, error, refetch } = useBFFData(() => apiClient.getLoadBalancer(name, namespace), [name, namespace]);
  return { loadBalancer, loading, error, refetch };
}

export function useLoadBalancerMembers(name: string, namespace: string): {
  members: LBMembersView | null;
  loading: boolean;
  error: ApiError | null;
  refetch: () => void;
} {
  const { data: members, loading, error, refetch } = useBFFData(() => apiClient.getLoadBalancerMembers(name, namespace), [name, namespace]);
  return { members, loading, error, refetch };
}

// Firewall Hooks
export function useFirewallRules(): { view: FirewallRulesView | null; loading: boolean; error: ApiError | null; refetch: () => void } {
  const { data: view, loading, error, refetch } = useBFFData(() => apiClient.getFirewallRules(), []);
  return { view, loading, error, refetch };
}

export function useWorkloadGroups(): { groups: WorkloadGroup[] | null; loading: boolean; error: ApiError | null; refetch: () => void } {
  const { data: groups, loading, error, refetch } = useBFFData(() => apiClient.listWorkloadGroups(), []);
  return { groups, loading, error, refetch };
}

export function useFirewallEffective(namespace: string, vm: string): {
  effective: FirewallEffective | null;
  loading: boolean;
  error: ApiError | null;
  refetch: () => void;
} {
  const { data: effective, loading, error, refetch } = useBFFData(
    () => apiClient.getFirewallEffective(namespace, vm),
    [namespace, vm],
  );
  return { effective, loading, error, refetch };
}

// Tenant Hooks
export function useTenants(): { tenants: Tenant[] | null; loading: boolean; error: ApiError | null; refetch: () => void } {
  const { data: tenants, loading, error, refetch } = useBFFData(() => apiClient.listTenants(), []);
  return { tenants, loading, error, refetch };
}

export function useTenant(name: string): { tenant: TenantDetail | null; loading: boolean; error: ApiError | null } {
  const { data: tenant, loading, error } = useBFFData(() => apiClient.getTenant(name), [name]);
  return { tenant, loading, error };
}

export function useUnassignedTenantResources(): {
  items: UnassignedTenantResource[] | null;
  loading: boolean;
  error: ApiError | null;
  refetch: () => void;
} {
  const { data: items, loading, error, refetch } = useBFFData(() => apiClient.listUnassignedTenantResources(), []);
  return { items, loading, error, refetch };
}

export function assignTenantResource(name: string, kind: string, id: string) {
  return apiClient.assignTenantResource(name, kind, id);
}

// Floating IP Hooks
export function useFloatingIPs(vpcId?: string, zone?: string): {
  floatingIps: FloatingIP[] | null;
  loading: boolean;
  error: ApiError | null;
  refetch: () => void;
} {
  const { data: floatingIps, loading, error, refetch } = useBFFData(
    () => apiClient.listFloatingIPs(vpcId, zone),
    [vpcId, zone],
  );
  return { floatingIps, loading, error, refetch };
}

export function useFloatingIP(floatingIpId: string): {
  floatingIp: FloatingIP | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data: floatingIp, loading, error } = useBFFData(
    () => apiClient.getFloatingIP(floatingIpId),
    [floatingIpId],
  );
  return { floatingIp, loading, error };
}

// Public Gateway Hooks
export function usePublicGateways(vpcId?: string): {
  publicGateways: PublicGateway[] | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data: publicGateways, loading, error } = useBFFData(
    () => apiClient.listPublicGateways(vpcId),
    [vpcId],
  );
  return { publicGateways, loading, error };
}

// Security Group Hooks
export function useSecurityGroups(vpcId?: string): {
  securityGroups: SecurityGroup[] | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data: securityGroups, loading, error } = useBFFData(
    () => apiClient.listSecurityGroups(vpcId),
    [vpcId],
  );
  return { securityGroups, loading, error };
}

export function useSecurityGroup(sgId: string): {
  securityGroup: SecurityGroup | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data: securityGroup, loading, error } = useBFFData(
    () => apiClient.getSecurityGroup(sgId),
    [sgId],
  );
  return { securityGroup, loading, error };
}

// Network ACL Hooks
export function useNetworkACLs(vpcId?: string): {
  networkAcls: NetworkACL[] | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data: networkAcls, loading, error } = useBFFData(
    () => apiClient.listNetworkACLs(vpcId),
    [vpcId],
  );
  return { networkAcls, loading, error };
}

export function useNetworkACL(aclId: string): {
  networkAcl: NetworkACL | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data: networkAcl, loading, error } = useBFFData(
    () => apiClient.getNetworkACL(aclId),
    [aclId],
  );
  return { networkAcl, loading, error };
}

// Network Definition Hooks
export function useNetworkDefinitions(paused?: boolean): {
  networks: NetworkDefinition[] | null;
  loading: boolean;
  error: ApiError | null;
  refetch: () => void;
} {
  const [networks, setNetworks] = useState<NetworkDefinition[] | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<ApiError | null>(null);
  const [fetchCount, setFetchCount] = useState(0);

  const refetch = useCallback(() => setFetchCount((c) => c + 1), []);

  useEffect(() => {
    if (paused) return;
    let mounted = true;

    const fetchData = async () => {
      if (fetchCount === 0) setLoading(true);
      const [cudnResp, udnResp] = await Promise.all([
        apiClient.listCUDNs(),
        apiClient.listUDNs(),
      ]);
      if (mounted) {
        const all: NetworkDefinition[] = [];
        if (cudnResp.data) all.push(...cudnResp.data);
        if (udnResp.data) all.push(...udnResp.data);
        setNetworks(all);
        setError(cudnResp.error || udnResp.error || null);
        setLoading(false);
      }
    };

    fetchData();
    const interval = setInterval(fetchData, 10000);
    return () => { mounted = false; clearInterval(interval); };
  }, [fetchCount, paused]);

  return { networks, loading, error, refetch };
}

// Network Types Hook (combinations, tiers, IP modes)
export function useNetworkTypes(): {
  networkTypes: NetworkTypesInfo | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data: networkTypes, loading, error } = useBFFData(
    () => apiClient.getNetworkTypes(),
    [],
  );
  return { networkTypes, loading, error };
}

// Single Network Definition Hook (fetches CUDN or UDN by name)
export function useNetworkDefinition(
  name: string,
  kind?: string,
  namespace?: string,
): {
  network: NetworkDefinition | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data: network, loading, error } = useBFFData(
    () => {
      if (kind === 'UserDefinedNetwork' && namespace) {
        return apiClient.getUDN(namespace, name);
      }
      return apiClient.getCUDN(name);
    },
    [name, kind, namespace],
  );
  return { network, loading, error };
}

// Routing Table Hooks
export function useRoutingTables(): {
  routingTables: RoutingTable[] | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data: routingTables, loading, error } = useBFFData(
    () => apiClient.listRoutingTables(),
    [],
  );
  return { routingTables, loading, error };
}

// Address Prefix Hooks
export function useAddressPrefixes(vpcId?: string): {
  addressPrefixes: AddressPrefix[] | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data: addressPrefixes, loading, error } = useBFFData(
    () => apiClient.listAddressPrefixes(vpcId),
    [vpcId],
  );
  return { addressPrefixes, loading, error };
}

export function useRoutes(routingTableId: string): {
  routes: Route[] | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data: routes, loading, error } = useBFFData(
    () => apiClient.listRoutes(routingTableId),
    [routingTableId],
  );
  return { routes, loading, error };
}

// PAR (Public Address Range) Hooks
export function usePARs() {
  const { data: pars, loading, error, refetch } = useBFFData(
    () => apiClient.listPARs(),
    [],
  );
  return { pars, loading, error, refetch };
}

export function usePAR(id: string) {
  const { data: par, loading, error } = useBFFData(
    () => apiClient.getPAR(id),
    [id],
  );
  return { par, loading, error };
}

// Namespace Hooks
export function useNamespaces(): {
  namespaces: NamespaceInfo[] | null;
  loading: boolean;
  error: ApiError | null;
} {
  const { data, loading, error } = useBFFData(
    () => apiClient.listNamespaces(),
    [],
  );

  const filtered = data
    ?.filter((ns) => !ns.name.startsWith('openshift-') && !ns.name.startsWith('kube-'))
    .sort((a, b) => a.name.localeCompare(b.name)) || null;

  return { namespaces: filtered, loading, error };
}

// Kubernetes CR Hooks

export function useK8sVPCSubnets(namespace?: string): {
  subnets: VPCSubnet[] | null;
  loading: boolean;
  error?: Error;
} {
  const [subnets, loaded, error] = useK8sWatchResource<VPCSubnet[]>({
    groupVersionKind: {
      group: VPCSubnetModel.apiGroup,
      version: 'v1alpha1',
      kind: VPCSubnetModel.kind,
    },
    namespace,
    isList: true,
  });

  return {
    subnets: subnets as VPCSubnet[] | null,
    loading: !loaded,
    error: error as Error | undefined,
  };
}

export function useK8sVNIs(namespace?: string): {
  vnis: VirtualNetworkInterfaceResource[] | null;
  loading: boolean;
  error?: Error;
} {
  const [vnis, loaded, error] = useK8sWatchResource<VirtualNetworkInterfaceResource[]>({
    groupVersionKind: {
      group: VirtualNetworkInterfaceModel.apiGroup,
      version: 'v1alpha1',
      kind: VirtualNetworkInterfaceModel.kind,
    },
    namespace,
    isList: true,
  });

  return {
    vnis: vnis as VirtualNetworkInterfaceResource[] | null,
    loading: !loaded,
    error: error as Error | undefined,
  };
}

export function useK8sVLANAttachments(namespace?: string): {
  attachments: VLANAttachmentResource[] | null;
  loading: boolean;
  error?: Error;
} {
  const [attachments, loaded, error] = useK8sWatchResource<VLANAttachmentResource[]>({
    groupVersionKind: {
      group: VLANAttachmentModel.apiGroup,
      version: 'v1alpha1',
      kind: VLANAttachmentModel.kind,
    },
    namespace,
    isList: true,
  });

  return {
    attachments: attachments as VLANAttachmentResource[] | null,
    loading: !loaded,
    error: error as Error | undefined,
  };
}

export function useK8sFloatingIPs(namespace?: string): {
  floatingIps: FloatingIPResource[] | null;
  loading: boolean;
  error?: Error;
} {
  const [floatingIps, loaded, error] = useK8sWatchResource<FloatingIPResource[]>({
    groupVersionKind: {
      group: FloatingIPModel.apiGroup,
      version: 'v1alpha1',
      kind: FloatingIPModel.kind,
    },
    namespace,
    isList: true,
  });

  return {
    floatingIps: floatingIps as FloatingIPResource[] | null,
    loading: !loaded,
    error: error as Error | undefined,
  };
}

// ── Polling BFF Data Hook (auto-refresh) ──

function useBFFDataPolling<T>(
  fetchFn: () => Promise<ApiResponse<T>>,
  intervalMs: number,
  dependencies: unknown[] = [],
): {
  data: T | null;
  loading: boolean;
  error: ApiError | null;
} {
  const [data, setData] = useState<T | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<ApiError | null>(null);
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;

    const fetchData = async () => {
      const response = await fetchFn();
      if (!mountedRef.current) return;
      if (response.error) {
        setError(response.error);
      } else {
        setData(response.data || null);
        setError(null);
      }
      setLoading(false);
    };

    fetchData();
    const interval = setInterval(fetchData, intervalMs);

    return () => {
      mountedRef.current = false;
      clearInterval(interval);
    };
  }, dependencies); // eslint-disable-line react-hooks/exhaustive-deps

  return { data, loading, error };
}

// Network Gateway Hooks
export function useNetworkGateways(namespace?: string): {
  networkGateways: NetworkGateway[] | null;
  loading: boolean;
  error: ApiError | null;
  refetch: () => void;
} {
  const { data: networkGateways, loading, error, refetch } = useBFFData<NetworkGateway[]>(
    () => apiClient.listNetworkGateways(namespace),
    [namespace],
  );
  return { networkGateways, loading, error, refetch };
}

export function useNetworkGateway(name: string, namespace: string): {
  networkGateway: NetworkGateway | null;
  loading: boolean;
  error: ApiError | null;
  refetch: () => void;
} {
  const { data: networkGateway, loading, error, refetch } = useBFFData<NetworkGateway>(
    () => apiClient.getNetworkGateway(name, namespace),
    [name, namespace],
  );
  return { networkGateway, loading, error, refetch };
}

// VPC Virtual Machine Hooks
export function useVPCVMs(namespace?: string): {
  vpcVMs: VPCVirtualMachine[] | null;
  loading: boolean;
  error: ApiError | null;
  refetch: () => void;
} {
  const { data: vpcVMs, loading, error, refetch } = useBFFData<VPCVirtualMachine[]>(
    () => apiClient.listVPCVMs(namespace),
    [namespace],
  );
  return { vpcVMs, loading, error, refetch };
}

export function useVPCVM(namespace: string, name: string): {
  vpcVM: VPCVirtualMachine | null;
  loading: boolean;
  error: ApiError | null;
} {
  // Poll so the detail page reflects the async reconcile (Provisioning -> Ready
  // or Failed) without a manual refresh.
  const { data: vpcVM, loading, error } = useBFFDataPolling<VPCVirtualMachine>(
    () => apiClient.getVPCVM(namespace, name),
    5000,
    [namespace, name],
  );
  return { vpcVM, loading, error };
}

// Every FirewallPolicy object. Used to find which groups a policy names, even
// a policy with no rules (the rules view has no row for it).
export function useFirewallPolicies(): { policies: FirewallPolicy[] | null; loading: boolean; error?: Error } {
  const [policies, loaded, error] = useK8sWatchResource<FirewallPolicy[]>({
    groupVersionKind: { group: 'vpc.rovs.ibm.com', version: 'v1alpha1', kind: 'FirewallPolicy' },
    isList: true,
  });
  return { policies: loaded && !error ? (policies as FirewallPolicy[]) : null, loading: !loaded && !error, error: error as Error | undefined };
}
