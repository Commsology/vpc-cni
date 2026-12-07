/**
 * Domain model for the tiered topology.
 *
 * buildModel turns the BFF topology map into networks, subnets, gateways,
 * VMs and externals with health rollups and a stable display order.
 * Pure functions only — no React, no layout coordinates.
 */
import { TIER, NetworkManagement, NetworkTypeLabel, VMLineData } from './types';
import { HealthState } from '../health/types';
import { pathStateHealth } from '../health/topologyHealth';
import { HopState, MapGateway, MapGatewayHA, MapLoadBalancer, MapNetwork, MapVM, MapVMLine, NetworkServices, SubnetSource, TopologyMap } from '../api/topologyPath';

export const POD_NETWORK_ID = 'pod-network';
export const OTHER_NETWORKS_ID = 'other-networks';

export const vmNodeId = (namespace: string, name: string): string => `vm/${namespace}/${name}`;
export const gatewayNodeId = (namespace: string, name: string): string => `gw/${namespace}/${name}`;
export const subnetNodeId = (subnetId: string): string => `subnet/${subnetId}`;
export const fipNodeId = (address: string): string => `fip-${address}`;
export const lbNodeId = (namespace: string, name: string): string => `lb/${namespace}/${name}`;
const groupId = (ownerId: string): string => `group-${ownerId}`; // mirrors layout.ts's groupNodeId (avoids a model↔layout import cycle)

/** A broken hop is the alarm and a warning is amber; "not checked" and "none" are neutral. */
export function hopHealth(state: HopState): HealthState {
  if (state === 'ok') return 'ready';
  if (state === 'broken') return 'attention';
  if (state === 'warning') return 'warning';
  return 'na';
}

const HOP_SEVERITY: Record<HopState, number> = { broken: 4, warning: 3, 'not-checked': 2, ok: 1, none: 0 };

/** The worst wire state, ranked broken > warning > not-checked > ok > none. No states is `none`. */
export function worstHop(states: HopState[]): HopState {
  let worst: HopState = 'none';
  for (const s of states) if (HOP_SEVERITY[s] > HOP_SEVERITY[worst]) worst = s;
  return worst;
}

/** The state to draw: `none` stays `none` so it shows no dot. */
export const displayState = (state: HopState): HealthState | 'none' => (state === 'none' ? 'none' : hopHealth(state));

/** A VM line keeps the server's text; `none` stays `none` so it shows no dot. */
export function vmLine(line?: MapVMLine): VMLineData {
  return line ? { state: displayState(line.state), text: line.text } : { state: 'none', text: '' };
}

/**
 * A VM is stopped when it has no path. `running` is not used: the server sets
 * it false for any VM not in phase Running, such as one starting or failing.
 */
export const vmIsStopped = (vm: MapVM): boolean => vm.state === 'none' || vm.out?.text === 'stopped';

/** The word beside a VM's dot: Stopped, Starting, or the name of its path state. */
export function vmStateWord(vm: MapVM): string {
  if (vmIsStopped(vm)) return 'Stopped';
  if (vm.out?.text === 'starting') return 'Starting';
  return pathStateHealth(hopHealth(vm.state)).summary;
}

export interface VMModel {
  id: string;
  vm: MapVM;
  networkId: string;       // the network the card sits under
  networkIds: string[];    // every network the VM has an interface on
  hop: HopState;           // the wire state; roll-ups rank on it
  state: HealthState;
}

export type NetworkTopologyKind = 'localnet' | 'layer2';

export interface NetworkModel {
  id: string;
  name: string;
  kind: 'CUDN' | 'UDN' | 'Pod';
  topologyKind: NetworkTopologyKind;
  management: NetworkManagement;
  typeLabel: NetworkTypeLabel;
  vlan: string;                         // '' = no VLAN
  subnetName: string;
  subnetSource: SubnetSource;
  gatewayName: string;                  // '' = no gateway (Layer 2 only)
  services?: NetworkServices;           // absent = no gateway serves the network
  cidr?: string;
  provisioned: boolean;
  subnetModelId?: string;               // SubnetModel.id of the backing VPC subnet card
  isUplink: boolean;
  gatewayIds: string[];
  vms: VMModel[];                       // VMs whose card sits under this network
  vmCount: number;                      // every VM with an interface here
  ownHop: HopState;                     // the network's own wire state
  ownState: HealthState;
  rollupHop: HopState;                  // own + worst VM; just own for a network this tool does not manage
  rollupState: HealthState;
  stateCounts: Partial<Record<HealthState, number>>; // each VM under the card; `none` is not counted
}

export interface SubnetModel {
  id: string;
  name: string;
  subnetId: string;
  cidr?: string;
  publicGatewayId?: string; // '' = VPC data present, none attached; undefined = VPC data unavailable
  publicGatewayName?: string;
  networkAclName?: string;
  localnetId: string;       // NetworkModel.id this subnet backs
  state: HealthState;
}

export interface GatewayModel {
  id: string;
  name: string;
  namespace: string;
  networkIds: string[];
  uplinkNetworkId?: string;
  fipAddress?: string;
  parCidr?: string;
  hasUplink: boolean;
  ha?: MapGatewayHA;
  state: HealthState;
  siteHold?: string;
}

export interface LoadBalancerModel {
  id: string;
  name: string;
  namespace: string;
  exposure: string;
  address: string;
  // gatewayId is the node of the gateway that runs it; "" for a VPC load balancer.
  gatewayId: string;
  memberVMIds: string[];
  state: HealthState;
}

export interface StandaloneFIPModel {
  id: string;
  address: string;
}

export interface TopologyModel {
  networks: NetworkModel[];
  subnets: SubnetModel[];
  gateways: GatewayModel[];
  loadBalancers: LoadBalancerModel[];
  standaloneFips: StandaloneFIPModel[];
  hasExternal: boolean;
  counts: { networks: number; vms: number; gateways: number };
}


const isManaged = (m: NetworkManagement): boolean => m === 'managed' || m === 'managed-adopted';

function networkModelOf(n: MapNetwork): NetworkModel {
  const layer2 = n.management === 'layer2' || n.topology.toLowerCase() === 'layer2';
  return {
    id: n.key,
    name: n.name,
    kind: n.kind === 'UserDefinedNetwork' ? 'UDN' : 'CUDN',
    topologyKind: layer2 ? 'layer2' : 'localnet',
    management: n.management,
    typeLabel: layer2 ? 'Layer 2' : 'LocalNet',
    vlan: n.vlan,
    subnetName: n.subnetName,
    subnetSource: n.subnetSource,
    gatewayName: n.gatewayName,
    services: n.services,
    cidr: n.cidr || undefined,
    provisioned: !!n.subnetId,
    isUplink: false,
    gatewayIds: [],
    vms: [],
    vmCount: 0,
    ownHop: n.state,
    ownState: hopHealth(n.state),
    rollupHop: 'none',
    rollupState: 'na',
    stateCounts: {},
  };
}

function catchAllNetworkModel(id: string, name: string, management: 'pod' | 'other'): NetworkModel {
  return {
    id,
    name,
    kind: 'Pod',
    topologyKind: 'layer2',
    management,
    typeLabel: management === 'pod' ? 'Pod' : 'Other',
    vlan: '',
    subnetName: '',
    subnetSource: '',
    gatewayName: '',
    provisioned: false,
    isUplink: false,
    gatewayIds: [],
    vms: [],
    vmCount: 0,
    ownHop: 'none',
    ownState: 'na',
    rollupHop: 'none',
    rollupState: 'na',
    stateCounts: {},
  };
}

function gatewayModelOf(g: MapGateway, networkIds: Set<string>): GatewayModel {
  return {
    id: gatewayNodeId(g.namespace, g.name),
    name: g.name,
    namespace: g.namespace,
    networkIds: g.networkKeys.filter((k) => networkIds.has(k)),
    uplinkNetworkId: g.uplinkNetworkKey && networkIds.has(g.uplinkNetworkKey) ? g.uplinkNetworkKey : undefined,
    fipAddress: g.floatingIp || undefined,
    parCidr: g.parCidr || undefined,
    hasUplink: !!g.uplinkNetworkKey,
    ha: g.ha,
    state: hopHealth(g.state),
    siteHold: g.siteHold || undefined,
  };
}

export function buildModel(map: TopologyMap): TopologyModel {
  const networks = map.networks.map(networkModelOf);
  const netById = new Map(networks.map((n) => [n.id, n]));
  const vpcSubnets = new Map(map.subnets.map((s) => [s.id, s]));
  const vpcKnown = !map.vpcError;

  // ── VMs: the card sits under the first interface's network; the VM is linked to all of them ──
  const vms: VMModel[] = map.vms.map((vm) => {
    const networkIds = vm.interfaces
      .map((i) => i.networkKey)
      .filter((k, i, all) => netById.has(k) && all.indexOf(k) === i);
    if (networkIds.length === 0) {
      // An interface with no network key is the pod network; keys the map does not list are "other".
      networkIds.push(vm.interfaces.some((i) => !i.networkKey) ? POD_NETWORK_ID : OTHER_NETWORKS_ID);
    }
    return { id: vmNodeId(vm.namespace, vm.name), vm, networkId: networkIds[0], networkIds, hop: vm.state, state: hopHealth(vm.state) };
  });
  const catchAll = [
    catchAllNetworkModel(POD_NETWORK_ID, 'Cluster pod network', 'pod'),
    catchAllNetworkModel(OTHER_NETWORKS_ID, 'Other networks', 'other'),
  ];
  for (const c of catchAll) {
    if (!vms.some((v) => v.networkId === c.id)) continue;
    networks.push(c);
    netById.set(c.id, c);
  }
  for (const v of vms) {
    netById.get(v.networkId)!.vms.push(v);
    for (const id of v.networkIds) netById.get(id)!.vmCount++;
  }

  // ── Subnet cards: one per VPC subnet backing a managed LocalNet ──
  const subnets: SubnetModel[] = [];
  for (const n of map.networks) {
    const net = netById.get(n.key)!;
    if (net.topologyKind !== 'localnet' || !isManaged(net.management) || !n.subnetId) continue;
    const id = subnetNodeId(n.subnetId);
    net.subnetModelId = id;
    if (subnets.some((s) => s.id === id)) continue;
    const vpc = vpcSubnets.get(n.subnetId);
    subnets.push({
      id,
      name: vpc?.name || `${n.name}-subnet`,
      subnetId: n.subnetId,
      cidr: vpc?.cidr || n.cidr || undefined,
      publicGatewayId: vpcKnown && vpc ? vpc.publicGatewayName : undefined,
      publicGatewayName: vpc?.publicGatewayName || undefined,
      networkAclName: vpc?.networkAclName || undefined,
      localnetId: n.key,
      state: net.ownState,
    });
  }

  // ── Gateways ──
  const gateways = map.gateways
    .map((g) => gatewayModelOf(g, new Set(netById.keys())))
    .sort((a, b) => a.name.localeCompare(b.name));
  for (const gw of gateways) {
    if (gw.uplinkNetworkId) netById.get(gw.uplinkNetworkId)!.isUplink = true;
    for (const nid of [...gw.networkIds, ...(gw.uplinkNetworkId ? [gw.uplinkNetworkId] : [])]) {
      const net = netById.get(nid)!;
      if (!net.gatewayIds.includes(gw.id)) net.gatewayIds.push(gw.id);
    }
  }

  // ── Health rollups ──
  for (const net of networks) {
    const vmHops = net.vms.map((v) => v.hop);
    net.rollupHop = net.management === 'not-managed' ? net.ownHop : worstHop([net.ownHop, ...vmHops]);
    net.rollupState = hopHealth(net.rollupHop);
    for (const h of vmHops) {
      if (h === 'none') continue;
      const s = hopHealth(h);
      net.stateCounts[s] = (net.stateCounts[s] ?? 0) + 1;
    }
  }

  // ── Display order: per-gateway blocks (uplink first, then by name), then unrouted by name, catch-all cards last ──
  const orderIndex = new Map<string, number>();
  let idx = 0;
  for (const gw of gateways) {
    const block = networks
      .filter((n) => n.gatewayIds[0] === gw.id && !orderIndex.has(n.id))
      .sort((a, b) => Number(b.isUplink) - Number(a.isUplink) || a.name.localeCompare(b.name));
    for (const n of block) orderIndex.set(n.id, idx++);
  }
  const rest = networks
    .filter((n) => !orderIndex.has(n.id) && !catchAll.includes(n))
    .sort((a, b) => a.name.localeCompare(b.name));
  for (const n of rest) orderIndex.set(n.id, idx++);
  for (const c of catchAll) if (netById.has(c.id)) orderIndex.set(c.id, idx++);
  networks.sort((a, b) => orderIndex.get(a.id)! - orderIndex.get(b.id)!);

  const orderedSubnets: SubnetModel[] = [];
  for (const net of networks) {
    const s = subnets.find((x) => x.id === net.subnetModelId);
    if (s && !orderedSubnets.includes(s)) orderedSubnets.push(s);
  }

  // ── Floating IPs no gateway owns ──
  const gatewayFips = new Set(gateways.map((g) => g.fipAddress).filter((a): a is string => !!a));
  const standaloneFips = map.internet.floatingIps
    .filter((a, i, all) => !gatewayFips.has(a) && all.indexOf(a) === i)
    .map((address) => ({ id: fipNodeId(address), address }));

  const loadBalancers = (map.loadBalancers || []).map(loadBalancerModelOf);

  return {
    networks,
    subnets: orderedSubnets,
    gateways,
    loadBalancers,
    standaloneFips,
    hasExternal:
      loadBalancers.length > 0 ||
      gateways.some((g) => g.hasUplink || g.fipAddress || g.parCidr) ||
      standaloneFips.length > 0 ||
      orderedSubnets.some((s) => !!s.publicGatewayId),
    counts: { networks: networks.length, vms: vms.length, gateways: gateways.length },
  };
}

function loadBalancerModelOf(lb: MapLoadBalancer): LoadBalancerModel {
  return {
    id: lbNodeId(lb.namespace, lb.name),
    name: lb.name,
    namespace: lb.namespace,
    exposure: lb.exposure,
    address: lb.address,
    gatewayId: lb.gateway ? gatewayNodeId(lb.namespace, lb.gateway) : '',
    memberVMIds: (lb.memberVMs || []).map((key) => {
      const [ns, ...rest] = key.split('/');
      return vmNodeId(ns, rest.join('/'));
    }),
    state: hopHealth(lb.state),
  };
}

export interface SearchMatch {
  matchedIds: Set<string>;
  expandGroups: Set<string>; // network ids whose VM group must auto-expand
  groupPages: Map<string, number>; // network id → page containing the first matched VM
}

export function matchSearch(model: TopologyModel, query: string): SearchMatch | null {
  const q = query.trim().toLowerCase();
  if (!q) return null;
  const matchedIds = new Set<string>();
  const expandGroups = new Set<string>();
  const groupPages = new Map<string, number>();
  const hit = (...fields: (string | undefined)[]) =>
    fields.some((f) => !!f && f.toLowerCase().includes(q));

  if (model.subnets.length > 0 && hit('vpc router')) matchedIds.add('vpc-router');
  for (const gw of model.gateways) {
    if (hit(gw.name, gw.fipAddress, gw.parCidr)) matchedIds.add(gw.id);
  }
  for (const net of model.networks) {
    if (hit(net.name, net.cidr, net.vlan, net.subnetName)) matchedIds.add(net.id);
    net.vms.forEach((v, i) => {
      if (hit(v.vm.name, `${v.vm.namespace}/${v.vm.name}`, ...v.vm.interfaces.flatMap((f) => [f.ip, f.mac]))) {
        matchedIds.add(v.id);
        if (net.vms.length > TIER.vmGroupThreshold) {
          expandGroups.add(net.id);
          if (!groupPages.has(net.id)) groupPages.set(net.id, Math.floor(i / TIER.vmPageSize));
        }
      }
    });
  }
  for (const sub of model.subnets) {
    if (hit(sub.name, sub.cidr, sub.subnetId, sub.publicGatewayName)) matchedIds.add(sub.id);
  }
  for (const fip of model.standaloneFips) {
    if (hit(fip.address)) matchedIds.add(fip.id);
  }
  for (const lb of model.loadBalancers) {
    if (hit(lb.name, lb.address)) matchedIds.add(lb.id);
  }
  return { matchedIds, expandGroups, groupPages };
}

/**
 * True if `id` refers to any node the tiered layout can render from this
 * model: a network, a subnet card, a network's VM group (`group-<id>`), a VM,
 * a gateway, a gateway's FIP/PAR chip, a standalone FIP, or the VPC router
 * card (`vpc-router`, layout's VPC_ROUTER_NODE_ID — inlined to avoid a
 * model↔layout import cycle). Used to detect a selection that has gone stale
 * after a poll.
 */
export function modelHasId(model: TopologyModel, id: string): boolean {
  for (const net of model.networks) {
    if (net.id === id || groupId(net.id) === id) return true;
    if (net.vms.some((v) => v.id === id)) return true;
  }
  if (model.subnets.some((s) => s.id === id)) return true;
  for (const gw of model.gateways) {
    if (gw.id === id) return true;
    if (gw.fipAddress && fipNodeId(gw.fipAddress) === id) return true;
    if (gw.parCidr && `par-${gw.id}` === id) return true;
  }
  if (model.standaloneFips.some((f) => f.id === id)) return true;
  if (model.loadBalancers.some((l) => l.id === id)) return true;
  if (id === 'vpc-router' && model.subnets.length > 0) return true;
  return false;
}

export interface FocusTarget {
  id: string;
  networkId?: string; // set when the target is a VM, for group expansion
  vmIndex?: number; // the VM's index within its network, for pagination
}

/**
 * Resolves a `?focus` deep-link value against the domain model (not the
 * rendered layout), so a VM inside a collapsed group can still be found.
 * Matches network name, gateway name, subnet name or VM name (or
 * namespace/name) first, falling back to an exact id match.
 */
export function resolveFocusTarget(model: TopologyModel, focusValue: string): FocusTarget | null {
  if (model.subnets.length > 0) {
    const fv = focusValue.toLowerCase();
    if (focusValue === 'vpc-router' || fv === 'vpc router') return { id: 'vpc-router' };
  }
  for (const net of model.networks) {
    if (net.name === focusValue || net.id === focusValue) return { id: net.id };
  }
  for (const gw of model.gateways) {
    if (gw.name === focusValue || gw.id === focusValue) return { id: gw.id };
  }
  for (const sub of model.subnets) {
    if (sub.name === focusValue || sub.id === focusValue) return { id: sub.id };
  }
  for (const net of model.networks) {
    const vmIndex = net.vms.findIndex(
      (v) => v.vm.name === focusValue || `${v.vm.namespace}/${v.vm.name}` === focusValue || v.id === focusValue,
    );
    if (vmIndex >= 0) return { id: net.vms[vmIndex].id, networkId: net.id, vmIndex };
  }
  for (const fip of model.standaloneFips) {
    if (fip.address === focusValue || fip.id === focusValue) return { id: fip.id };
  }
  return null;
}
