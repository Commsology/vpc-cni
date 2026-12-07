/**
 * Tiered layout engine for the network topology diagram.
 *
 * Transforms a TopologyModel into React Flow nodes and edges arranged as a
 * six-tier data path:
 *   - Tier 0: internet + FIP/PAR chips
 *   - Tier 1: synthetic VPC router (implicit inter-subnet routing)
 *   - Tier 2: VPC subnet cards (backing a LocalNet chain, or standalone)
 *   - Tier 3: LocalNet cards (+ their VMs), chained below their subnet
 *   - Tier 4: gateways, centered over the networks they route
 *   - Tier 5: L2 networks (+ their VMs), row-wrapped
 */
import { Node, Edge } from 'reactflow';
import {
  NODE_TYPES,
  VMNodeData,
  GatewayData,
  FloatingIPData,
  LoadBalancerData,
  PARData,
  TIER,
  NetworkNodeData,
  VMGroupData,
  InternetData,
  SubnetNodeData,
  VPCRouterData,
} from './types';
import { createTierEdge } from './edges';
import { TopologyModel, NetworkModel, SubnetModel, GatewayModel, VMModel, fipNodeId, vmLine, vmStateWord, vmIsStopped, displayState, hopHealth, worstHop, LoadBalancerModel } from './model';
import { HealthState } from '../health/types';

export interface LayoutResult {
  nodes: Node[];
  edges: Edge[];
}

export interface TopologyViewState {
  expandedGroups: Set<string>; // network/subnet ids with an expanded VM group
  groupPages: Map<string, number>; // network/subnet id → 0-based page
}

export interface GroupCallbacks {
  onGroupPage: (networkId: string, page: number) => void;
}

export const groupNodeId = (networkId: string): string => `group-${networkId}`;

export const VPC_ROUTER_NODE_ID = 'vpc-router';

// lbSource is the node a load balancer's clients come from: the internet for a
// public one, its gateway for one a gateway runs, else the VPC router.
function lbSource(lb: LoadBalancerModel, model: TopologyModel): string {
  if (lb.exposure === 'public') return 'internet';
  if (lb.gatewayId && model.gateways.some((g) => g.id === lb.gatewayId)) return lb.gatewayId;
  return model.subnets.length > 0 ? VPC_ROUTER_NODE_ID : '';
}

function gridHeight(count: number): number {
  if (count <= 0) return 0;
  const rows = Math.ceil(count / TIER.vmGridColumns);
  return rows * TIER.vmCardHeight + (rows - 1) * TIER.vmGridGapY;
}

function clampPageFor(ownerId: string, count: number, view: TopologyViewState): number {
  const pageCount = Math.max(1, Math.ceil(count / TIER.vmPageSize));
  return Math.min(view.groupPages.get(ownerId) ?? 0, pageCount - 1);
}

function workloadHeightFor(ownerId: string, vms: VMModel[], view: TopologyViewState): number {
  const n = vms.length;
  if (n === 0) return 0;
  if (n <= TIER.vmGroupThreshold) return gridHeight(n);
  if (!view.expandedGroups.has(ownerId)) return TIER.groupHeaderHeight;
  const page = clampPageFor(ownerId, n, view);
  const onPage = Math.min(TIER.vmPageSize, n - page * TIER.vmPageSize);
  return TIER.groupHeaderHeight + TIER.vmGridGapY + gridHeight(onPage);
}

function countStates(vms: VMModel[]): Partial<Record<HealthState, number>> {
  const counts: Partial<Record<HealthState, number>> = {};
  for (const vm of vms) {
    if (vm.hop === 'none') continue; // a VM with no path (for example, stopped) has no state to count
    counts[vm.state] = (counts[vm.state] ?? 0) + 1;
  }
  return counts;
}

function makeVMData(vm: VMModel): VMNodeData {
  return {
    nodeType: NODE_TYPES.VM,
    name: vm.vm.name,
    namespace: vm.vm.namespace,
    stopped: vmIsStopped(vm.vm),
    state: displayState(vm.hop),
    stateWord: vmStateWord(vm.vm),
    out: vmLine(vm.vm.out),
    in: vmLine(vm.vm.in),
  };
}

function makeGatewayData(gw: GatewayModel, networkNames: Map<string, string>): GatewayData {
  return {
    nodeType: NODE_TYPES.GATEWAY,
    name: gw.name,
    namespace: gw.namespace,
    mode: gw.hasUplink ? 'Gateway' : 'Router',
    uplinkNetwork: gw.uplinkNetworkId ? networkNames.get(gw.uplinkNetworkId) : undefined,
    floatingIp: gw.fipAddress,
    parCidr: gw.parCidr,
    networks: gw.networkIds.map((id) => ({ name: networkNames.get(id) ?? id })),
    connectedSubnetIds: [...gw.networkIds, ...(gw.uplinkNetworkId ? [gw.uplinkNetworkId] : [])],
    ha: gw.ha,
    state: gw.state,
    held: gw.siteHold,
  };
}

/** Places a network/subnet's VMs — either inline in a grid or behind a paginated group node. */
function placeWorkloads(
  ownerId: string,
  vms: VMModel[],
  x: number,
  wlY: number,
  view: TopologyViewState,
  callbacks: GroupCallbacks,
  nodes: Node[],
  edges: Edge[],
): void {
  const placeVMs = (list: VMModel[], startY: number) => {
    list.forEach((vm, i) => {
      const col = i % TIER.vmGridColumns;
      const row = Math.floor(i / TIER.vmGridColumns);
      nodes.push({
        id: vm.id,
        type: NODE_TYPES.VM,
        position: { x: x + col * (TIER.vmCardWidth + TIER.vmGridGapX), y: startY + row * (TIER.vmCardHeight + TIER.vmGridGapY) },
        data: makeVMData(vm),
        style: { width: TIER.vmCardWidth, height: TIER.vmCardHeight },
      });
    });
  };
  if (vms.length <= TIER.vmGroupThreshold) {
    placeVMs(vms, wlY);
    for (const vm of vms) {
      edges.push(createTierEdge(`att-${ownerId}-${vm.id}`, ownerId, vm.id, vm.state === 'attention' ? vm.state : undefined));
    }
  } else {
    const expanded = view.expandedGroups.has(ownerId);
    const page = clampPageFor(ownerId, vms.length, view);
    const data: VMGroupData = {
      nodeType: NODE_TYPES.VM_GROUP,
      networkId: ownerId,
      total: vms.length,
      counts: countStates(vms),
      expanded,
      page,
      pageCount: Math.ceil(vms.length / TIER.vmPageSize),
      rollupState: hopHealth(worstHop(vms.map((v) => v.hop))),
      onPageChange: callbacks.onGroupPage,
    };
    nodes.push({ id: groupNodeId(ownerId), type: NODE_TYPES.VM_GROUP, position: { x, y: wlY }, data, style: { width: TIER.cardWidth, height: TIER.groupHeaderHeight } });
    edges.push(createTierEdge(`att-${ownerId}-group`, ownerId, groupNodeId(ownerId), data.rollupState === 'attention' ? data.rollupState : undefined));
    if (expanded) placeVMs(vms.slice(page * TIER.vmPageSize, (page + 1) * TIER.vmPageSize), wlY + TIER.groupHeaderHeight + TIER.vmGridGapY);
  }
}

function subnetNode(sub: SubnetModel, x: number, y: number): Node {
  const data: SubnetNodeData = {
    nodeType: NODE_TYPES.SUBNET,
    subnetModelId: sub.id,
    name: sub.name,
    subnetId: sub.subnetId,
    cidr: sub.cidr,
    publicGatewayId: sub.publicGatewayId,
    publicGatewayName: sub.publicGatewayName,
    networkAclName: sub.networkAclName,
    rollupState: sub.state,
  };
  return { id: sub.id, type: NODE_TYPES.SUBNET, position: { x, y }, data, style: { width: TIER.cardWidth, height: TIER.subnetCardHeight } };
}

function networkNode(net: NetworkModel, x: number, y: number): Node {
  const data: NetworkNodeData = {
    nodeType: NODE_TYPES.NETWORK,
    networkId: net.id,
    name: net.name,
    kind: net.kind,
    topologyKind: net.topologyKind,
    management: net.management,
    provisioned: net.provisioned,
    vmCount: net.vmCount,
    isUplink: net.isUplink,
    state: net.ownState,
    rollupState: net.rollupState,
    stateCounts: net.stateCounts,
    typeLabel: net.typeLabel,
    vlan: net.vlan,
    subnetName: net.subnetName,
    subnetSource: net.subnetSource,
    cidr: net.cidr,
    gatewayName: net.gatewayName,
    services: net.services,
  };
  return { id: net.id, type: NODE_TYPES.NETWORK, position: { x, y }, data, style: { width: TIER.cardWidth, height: TIER.networkCardHeight } };
}

export function computeTieredLayout(
  model: TopologyModel,
  view: TopologyViewState,
  callbacks: GroupCallbacks,
): LayoutResult {
  const nodes: Node[] = [];
  const edges: Edge[] = [];
  const stride = TIER.cardWidth + TIER.columnGap;
  const networkNames = new Map(model.networks.map((n) => [n.id, n.name]));

  const localnets = model.networks.filter((n) => n.topologyKind === 'localnet');
  const l2nets = model.networks.filter((n) => n.topologyKind === 'layer2');
  const subnetById = new Map(model.subnets.map((s) => [s.id, s]));
  const hasRouter = model.subnets.length > 0;

  // ── Vertical cursor: reserve external and router tiers only when present ──
  let y = 0;
  if (model.hasExternal) y += TIER.externalHeight + TIER.tierGap;
  const routerY = y;
  if (hasRouter) y += TIER.routerHeight + TIER.tierGap;

  // ── Upper grid: one column unit per LocalNet chain, then standalone subnets ──
  interface UpperUnit { subnet?: SubnetModel; localnet: NetworkModel; }
  const units: UpperUnit[] = localnets.map((net) => ({
    subnet: net.subnetModelId ? subnetById.get(net.subnetModelId) : undefined,
    localnet: net,
  }));
  const unitPos = new Map<string, { x: number; y: number }>(); // keyed by subnet id AND localnet id
  for (let r = 0; r * TIER.networksPerRow < units.length; r++) {
    const row = units.slice(r * TIER.networksPerRow, (r + 1) * TIER.networksPerRow);
    const rowHasSubnet = row.some((u) => u.subnet);
    const localnetY = y + (rowHasSubnet ? TIER.subnetCardHeight + TIER.chainGap : 0);
    let rowBottom = y;
    row.forEach((u, c) => {
      const x = c * stride;
      let bottom = y;
      if (u.subnet) {
        // Two LocalNet units can share the same backing subnet. The
        // first unit to reach this subnet places its card and router edge;
        // later units skip both — the sub-<sid>-<nid> edge below still gets
        // drawn per unit so every sharing localnet connects to the one card.
        if (!unitPos.has(u.subnet.id)) {
          unitPos.set(u.subnet.id, { x, y });
          nodes.push(subnetNode(u.subnet, x, y));
          edges.push(createTierEdge(`rt-${u.subnet.id}`, VPC_ROUTER_NODE_ID, u.subnet.id));
        }
        bottom = y + TIER.subnetCardHeight;
      }
      unitPos.set(u.localnet.id, { x, y: localnetY });
      nodes.push(networkNode(u.localnet, x, localnetY));
      if (u.subnet) edges.push(createTierEdge(`sub-${u.subnet.id}-${u.localnet.id}`, u.subnet.id, u.localnet.id));
      bottom = localnetY + TIER.networkCardHeight;
      if (u.localnet.vms.length > 0) {
        placeWorkloads(u.localnet.id, u.localnet.vms, x, bottom + TIER.workloadGap, view, callbacks, nodes, edges);
        bottom += TIER.workloadGap + workloadHeightFor(u.localnet.id, u.localnet.vms, view);
      }
      rowBottom = Math.max(rowBottom, bottom);
    });
    y = rowBottom + TIER.rowGap;
  }
  if (units.length > 0) y = y - TIER.rowGap + TIER.tierGap;

  // ── Gateway tier (lower-grid x is fixed by ordering, so compute it first) ──
  const l2X = new Map<string, number>();
  l2nets.forEach((net, i) => l2X.set(net.id, (i % TIER.networksPerRow) * stride));
  const gwPos = new Map<string, number>();
  if (model.gateways.length > 0) {
    const gatewayY = y;
    const gatewayHeight = TIER.gatewayHeight + (model.gateways.some((g) => g.ha) ? TIER.gatewayHaExtra : 0);
    const desired = model.gateways
      .map((gw) => {
        const xs: number[] = [];
        for (const nid of gw.networkIds) {
          const x = l2X.get(nid);
          if (x !== undefined) xs.push(x);
        }
        if (gw.uplinkNetworkId) {
          const p = unitPos.get(gw.uplinkNetworkId);
          if (p) xs.push(p.x);
        }
        return { gw, desiredX: xs.length ? xs.reduce((a, b) => a + b, 0) / xs.length : 0 };
      })
      .sort((a, b) => a.desiredX - b.desiredX);
    let prevRight = -Infinity;
    for (const { gw, desiredX } of desired) {
      const x = Math.max(desiredX, prevRight);
      gwPos.set(gw.id, x);
      prevRight = x + stride;
      nodes.push({ id: gw.id, type: NODE_TYPES.GATEWAY, position: { x, y: gatewayY }, data: makeGatewayData(gw, networkNames), style: { width: TIER.cardWidth, height: gatewayHeight } });
      if (gw.uplinkNetworkId && unitPos.has(gw.uplinkNetworkId)) {
        edges.push(createTierEdge(`uplink-${gw.uplinkNetworkId}-${gw.id}`, gw.uplinkNetworkId, gw.id));
      }
      for (const nid of gw.networkIds) {
        if (nid === gw.uplinkNetworkId || !l2X.has(nid)) continue;
        const net = model.networks.find((n) => n.id === nid);
        const s = net?.rollupState;
        edges.push(createTierEdge(`route-${gw.id}-${nid}`, gw.id, nid, s === 'attention' ? s : undefined));
      }
    }
    y = gatewayY + gatewayHeight + TIER.tierGap;
  }

  // ── L2 tier: row-wrapped, with the VMs that sit on them ──
  const netPos = new Map<string, { x: number; y: number }>();
  let rowY = y;
  for (let r = 0; r * TIER.networksPerRow < l2nets.length; r++) {
    const row = l2nets.slice(r * TIER.networksPerRow, (r + 1) * TIER.networksPerRow);
    row.forEach((net, c) => {
      const pos = { x: c * stride, y: rowY };
      netPos.set(net.id, pos);
      nodes.push(networkNode(net, pos.x, pos.y));
    });
    const maxWl = Math.max(0, ...row.map((net) => workloadHeightFor(net.id, net.vms, view)));
    for (const net of row) {
      if (net.vms.length > 0) placeWorkloads(net.id, net.vms, netPos.get(net.id)!.x, rowY + TIER.networkCardHeight + TIER.workloadGap, view, callbacks, nodes, edges);
    }
    rowY += TIER.networkCardHeight + (maxWl > 0 ? TIER.workloadGap + maxWl : 0) + TIER.rowGap;
  }

  // ── VPC router node, centered over subnet cards ──
  if (hasRouter) {
    const centers = model.subnets.map((s) => unitPos.get(s.id)).filter((p): p is { x: number; y: number } => !!p).map((p) => p.x + TIER.cardWidth / 2);
    const rcx = centers.length ? centers.reduce((a, b) => a + b, 0) / centers.length : TIER.cardWidth / 2;
    const routerData: VPCRouterData = { nodeType: NODE_TYPES.VPC_ROUTER };
    nodes.push({ id: VPC_ROUTER_NODE_ID, type: NODE_TYPES.VPC_ROUTER, position: { x: rcx - TIER.routerWidth / 2, y: routerY }, data: routerData, style: { width: TIER.routerWidth, height: TIER.routerHeight } });
  }

  // ── Tier 0: internet + FIP/PAR chips ──
  if (model.hasExternal) {
    const centers = Array.from(gwPos.values()).map((x) => x + TIER.cardWidth / 2);
    const routerNode = nodes.find((n) => n.id === VPC_ROUTER_NODE_ID);
    const cx = centers.length
      ? centers.reduce((a, b) => a + b, 0) / centers.length
      : routerNode ? routerNode.position.x + TIER.routerWidth / 2 : TIER.cardWidth / 2;
    const internetData: InternetData = { nodeType: NODE_TYPES.INTERNET };
    nodes.push({
      id: 'internet',
      type: NODE_TYPES.INTERNET,
      position: { x: cx - TIER.internetWidth / 2, y: 0 },
      data: internetData,
      style: { width: TIER.internetWidth, height: TIER.internetHeight },
    });

    let chipX = cx + TIER.internetWidth / 2 + TIER.columnGap;
    const chipY = (TIER.externalHeight - TIER.fipHeight) / 2;

    for (const gw of model.gateways) {
      if (gw.fipAddress) {
        const fipId = fipNodeId(gw.fipAddress);
        const fipData: FloatingIPData = { nodeType: NODE_TYPES.FLOATING_IP, address: gw.fipAddress, gatewayName: gw.name };
        nodes.push({ id: fipId, type: NODE_TYPES.FLOATING_IP, position: { x: chipX, y: chipY }, data: fipData, style: { width: TIER.fipWidth, height: TIER.fipHeight } });
        edges.push(createTierEdge(`fip-${fipId}-${gw.id}`, fipId, gw.id));
        chipX += TIER.fipWidth + 16;
      }
      if (gw.parCidr) {
        const parId = `par-${gw.id}`;
        const parData: PARData = { nodeType: NODE_TYPES.PAR, cidr: gw.parCidr, gatewayName: gw.name };
        nodes.push({ id: parId, type: NODE_TYPES.PAR, position: { x: chipX, y: chipY }, data: parData, style: { width: TIER.parWidth, height: TIER.parHeight } });
        edges.push(createTierEdge(`par-${parId}-${gw.id}`, parId, gw.id));
        chipX += TIER.parWidth + 16;
      }
    }

    for (const fip of model.standaloneFips) {
      const fipData: FloatingIPData = { nodeType: NODE_TYPES.FLOATING_IP, address: fip.address };
      nodes.push({ id: fip.id, type: NODE_TYPES.FLOATING_IP, position: { x: chipX, y: chipY }, data: fipData, style: { width: TIER.fipWidth, height: TIER.fipHeight } });
      chipX += TIER.fipWidth + 16;
    }

    // A load balancer sits between who connects and its VMs: the internet for
    // a public one, its gateway for one a gateway runs, the VPC router for a
    // private one.
    for (const lb of model.loadBalancers) {
      const lbData: LoadBalancerData = {
        nodeType: NODE_TYPES.LOAD_BALANCER, name: lb.name, namespace: lb.namespace, exposure: lb.exposure,
        address: lb.address, memberCount: lb.memberVMIds.length, state: lb.state,
      };
      nodes.push({ id: lb.id, type: NODE_TYPES.LOAD_BALANCER, position: { x: chipX, y: chipY }, data: lbData, style: { width: TIER.lbWidth, height: TIER.fipHeight } });
      const from = lbSource(lb, model);
      if (from) edges.push(createTierEdge(`lb-in-${lb.id}`, from, lb.id));
      chipX += TIER.lbWidth + 16;
    }

    const pgwKnown = model.subnets.some((s) => s.publicGatewayId !== undefined);
    const internetReachesVpc = pgwKnown
      ? model.subnets.some((s) => !!s.publicGatewayId)
      : model.gateways.some((g) => g.hasUplink);
    if (hasRouter && internetReachesVpc) {
      edges.push(createTierEdge('inet-router', 'internet', VPC_ROUTER_NODE_ID));
    }
  }

  // A load balancer links to each member VM that is drawn (not inside a collapsed group).
  for (const lb of model.loadBalancers) {
    for (const vmId of lb.memberVMIds) {
      if (nodes.some((n) => n.id === vmId)) {
        edges.push(createTierEdge(`lb-${lb.id}-${vmId}`, lb.id, vmId, lb.state === 'attention' ? lb.state : undefined));
      }
    }
  }

  // A VM on several networks sits under the first and is linked to the rest.
  for (const net of model.networks) {
    for (const v of net.vms) {
      for (const nid of v.networkIds.slice(1)) {
        if (nodes.some((n) => n.id === nid) && nodes.some((n) => n.id === v.id)) {
          edges.push(createTierEdge(`att-${nid}-${v.id}`, nid, v.id, v.state === 'attention' ? v.state : undefined));
        }
      }
    }
  }

  return { nodes, edges };
}

/** Path highlight for the tiered layout — operates on the model, not RF nodes. */
export function computeTieredPathNodeIds(nodeId: string, model: TopologyModel): string[] {
  const ids = new Set<string>([nodeId]);
  const netById = new Map(model.networks.map((n) => [n.id, n]));

  const addUpChainFromSubnet = (subnetId: string) => {
    ids.add(subnetId);
    ids.add(VPC_ROUTER_NODE_ID);
    ids.add('internet');
  };
  const addUpChainFromLocalnet = (netId: string) => {
    ids.add(netId);
    const net = netById.get(netId);
    if (net?.subnetModelId) addUpChainFromSubnet(net.subnetModelId);
  };
  const addGatewayContext = (gwId: string) => {
    ids.add(gwId);
    const gw = model.gateways.find((g) => g.id === gwId);
    if (!gw) return;
    if (gw.fipAddress) ids.add(fipNodeId(gw.fipAddress));
    if (gw.parCidr) ids.add(`par-${gw.id}`);
    if (gw.uplinkNetworkId) addUpChainFromLocalnet(gw.uplinkNetworkId);
    if (gw.hasUplink) ids.add('internet');
  };
  const addNetworkContext = (net: NetworkModel) => {
    ids.add(net.id);
    ids.add(groupNodeId(net.id));
    if (net.topologyKind === 'localnet') {
      if (net.subnetModelId) addUpChainFromSubnet(net.subnetModelId);
      model.gateways.filter((g) => g.uplinkNetworkId === net.id).forEach((g) => addGatewayContext(g.id));
    }
    net.gatewayIds.forEach(addGatewayContext);
  };

  for (const net of model.networks) {
    if (net.id === nodeId || groupNodeId(net.id) === nodeId) {
      addNetworkContext(net);
      net.vms.forEach((v) => ids.add(v.id));
    }
    for (const vm of net.vms) {
      if (vm.id !== nodeId) continue;
      vm.networkIds.forEach((nid) => {
        const linked = netById.get(nid);
        if (linked) addNetworkContext(linked);
      });
    }
  }

  const lb = model.loadBalancers.find((l) => l.id === nodeId);
  if (lb) {
    const from = lbSource(lb, model);
    if (from) ids.add(from);
    lb.memberVMIds.forEach((v) => ids.add(v));
  }

  for (const sub of model.subnets) {
    if (sub.id !== nodeId) continue;
    addUpChainFromSubnet(sub.id);
    ids.add(sub.localnetId);
    model.gateways.filter((g) => g.uplinkNetworkId === sub.localnetId).forEach((g) => addGatewayContext(g.id));
  }

  const gw = model.gateways.find((g) => g.id === nodeId);
  if (gw) {
    addGatewayContext(gw.id);
    for (const nid of gw.networkIds) {
      ids.add(nid);
      ids.add(groupNodeId(nid));
    }
  }

  if (nodeId === VPC_ROUTER_NODE_ID) {
    ids.add('internet');
    model.subnets.forEach((s) => ids.add(s.id));
  }
  return Array.from(ids);
}

/** A problem is a blocked step or a warning. */
export const isProblem = (state: HealthState): boolean => state === 'attention' || state === 'warning';

/**
 * Ids kept by "Focus on problems": every blocked or warning item keeps its
 * parents. That is problem networks and gateways with their VMs, and problem
 * VMs; each kept VM keeps its owning network card, that network's subnet and
 * its group node. A network this tool does not manage is never judged, so it
 * is only kept as the parent of a problem VM.
 */
export function problemNodeIds(model: TopologyModel): Set<string> {
  const ids = new Set<string>();
  const keepNetwork = (net: NetworkModel) => {
    ids.add(net.id);
    ids.add(groupNodeId(net.id));
    if (net.subnetModelId) ids.add(net.subnetModelId);
  };
  const keepVMs = (net: NetworkModel) => {
    keepNetwork(net);
    net.vms.forEach((v) => ids.add(v.id));
  };
  for (const net of model.networks) {
    if (isProblem(net.ownState)) keepVMs(net);
    for (const v of net.vms) {
      if (!isProblem(v.state)) continue;
      ids.add(v.id);
      keepNetwork(net);
    }
  }
  for (const gw of model.gateways) {
    if (!isProblem(gw.state)) continue;
    ids.add(gw.id);
    model.networks.filter((n) => gw.networkIds.includes(n.id)).forEach(keepVMs);
  }
  for (const lb of model.loadBalancers) {
    if (!isProblem(lb.state)) continue;
    ids.add(lb.id);
    lb.memberVMIds.forEach((v) => ids.add(v));
    model.networks.filter((n) => n.vms.some((v) => lb.memberVMIds.includes(v.id))).forEach(keepNetwork);
  }
  return ids;
}
