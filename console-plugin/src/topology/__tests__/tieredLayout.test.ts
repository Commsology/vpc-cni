import { buildModel, vmNodeId, gatewayNodeId, subnetNodeId } from '../model';
import {
  computeTieredLayout,
  computeTieredPathNodeIds,
  groupNodeId,
  problemNodeIds,
  TopologyViewState,
  VPC_ROUTER_NODE_ID,
} from '../layout';
import { NODE_TYPES, TIER, NetworkNodeData, VMGroupData, VMNodeData } from '../types';
import { TopologyMap, MapNetwork, MapVM } from '../../api/topologyPath';

const noView: TopologyViewState = { expandedGroups: new Set(), groupPages: new Map() };
const callbacks = { onGroupPage: jest.fn() };

const mapNet = (name: string, over: Partial<MapNetwork> = {}): MapNetwork => ({
  key: `cudn/${name}`,
  name,
  namespace: '',
  kind: 'ClusterUserDefinedNetwork',
  topology: 'Localnet',
  management: 'managed',
  state: 'ok',
  subnetId: '',
  cidr: '',
  vlan: '',
  subnetName: '',
  subnetSource: '',
  gatewayName: '',
  ...over,
});

const mapVM = (name: string, keys: string[], over: Partial<MapVM> = {}): MapVM => ({
  namespace: 'ns',
  name,
  state: 'ok',
  running: true,
  interfaces: keys.map((k, i) => ({ name: `net${i}`, networkKey: k, ip: `10.0.${i}.5`, mac: `02:00:00:00:00:0${i}` })),
  out: { state: 'none', text: 'internal only' },
  in: { state: 'none', text: 'no inbound path' },
  ...over,
});

const vm = (name: string) => vmNodeId('ns', name);
const GW = gatewayNodeId('gws', 'gw-a');

/**
 * One managed uplink LocalNet (net-up), `localnetCount` further managed
 * LocalNets (net-NN) carrying `vmsPerNet` VMs each, `l2Count` Layer2 networks
 * (l2-N), and one gateway with uplink net-up serving every L2 network.
 */
function makeMap(localnetCount: number, vmsPerNet: number, l2Count = 1, pgw = ''): TopologyMap {
  const networks: MapNetwork[] = [mapNet('net-up', { subnetId: 'sn-up' })];
  const vms: MapVM[] = [];
  const subnets: TopologyMap['subnets'] = [
    { id: 'sn-up', name: 'sn-up', cidr: '10.0.99.0/28', publicGatewayName: pgw, networkAclName: 'acl' },
  ];
  for (let n = 0; n < localnetCount; n++) {
    const name = `net-${String(n).padStart(2, '0')}`;
    networks.push(mapNet(name, { subnetId: `sn${n}` }));
    subnets.push({ id: `sn${n}`, name: `sn-${n}`, cidr: `10.0.${n}.0/24`, publicGatewayName: pgw, networkAclName: 'acl' });
    for (let v = 0; v < vmsPerNet; v++) vms.push(mapVM(`vm-${n}-${v}`, [`cudn/${name}`]));
  }
  const l2Keys: string[] = [];
  for (let l = 0; l < l2Count; l++) {
    networks.push(mapNet(`l2-${l}`, { topology: 'Layer2', management: 'layer2' }));
    l2Keys.push(`cudn/l2-${l}`);
  }
  return {
    networks,
    vms,
    subnets,
    gateways: [
      { namespace: 'gws', name: 'gw-a', state: 'ok', networkKeys: [...l2Keys, 'cudn/net-up'], uplinkNetworkKey: 'cudn/net-up', floatingIp: '', parCidr: '' },
    ],
    internet: { floatingIps: [], pars: [] },
  };
}

const SN0 = subnetNodeId('sn0');
const SNUP = subnetNodeId('sn-up');
const NET0 = 'cudn/net-00';

describe('computeTieredLayout six tiers', () => {
  const model = buildModel(makeMap(1, 2, 1, 'pgw-fra'));
  const { nodes, edges } = computeTieredLayout(model, noView, callbacks);
  const yOf = (id: string) => nodes.find((n) => n.id === id)!.position.y;

  it('stacks: internet < router < subnet < localnet < gateway < l2', () => {
    expect(yOf('internet')).toBeLessThan(yOf(VPC_ROUTER_NODE_ID));
    expect(yOf(VPC_ROUTER_NODE_ID)).toBeLessThan(yOf(SN0));
    expect(yOf(SN0)).toBeLessThan(yOf(NET0));
    expect(yOf(NET0)).toBeLessThan(yOf(GW));
    expect(yOf(GW)).toBeLessThan(yOf('cudn/l2-0'));
  });

  it('draws the data-path edges and no internet→gateway shortcut', () => {
    const has = (s: string, t: string) => edges.some((e) => e.source === s && e.target === t);
    expect(has('internet', VPC_ROUTER_NODE_ID)).toBe(true);
    expect(has(VPC_ROUTER_NODE_ID, SN0)).toBe(true);
    expect(has(VPC_ROUTER_NODE_ID, SNUP)).toBe(true);
    expect(has(SN0, NET0)).toBe(true);
    expect(has('cudn/net-up', GW)).toBe(true);
    expect(has(GW, 'cudn/l2-0')).toBe(true);
    expect(has('internet', GW)).toBe(false);
    expect(has(GW, 'cudn/net-up')).toBe(false); // uplink is an up-edge, not a routed-down edge
  });

  it('starts content at the top of the canvas', () => {
    expect(Math.min(...nodes.map((n) => n.position.y))).toBe(0);
  });
});

describe('internal-only router (nil uplink)', () => {
  it('renders the gateway with L2 edges only — no uplink edge, no internet node', () => {
    const map: TopologyMap = {
      networks: [mapNet('l2-a', { topology: 'Layer2', management: 'layer2' }), mapNet('l2-b', { topology: 'Layer2', management: 'layer2' })],
      vms: [],
      subnets: [],
      gateways: [{ namespace: 'gws', name: 'gw-int', state: 'ok', networkKeys: ['cudn/l2-a', 'cudn/l2-b'], uplinkNetworkKey: '', floatingIp: '', parCidr: '' }],
      internet: { floatingIps: [], pars: [] },
    };
    const { nodes, edges } = computeTieredLayout(buildModel(map), noView, callbacks);
    const id = gatewayNodeId('gws', 'gw-int');
    expect(nodes.find((n) => n.id === 'internet')).toBeUndefined();
    expect(nodes.find((n) => n.id === VPC_ROUTER_NODE_ID)).toBeUndefined();
    expect(edges.some((e) => e.source === id && e.target === 'cudn/l2-a')).toBe(true);
    expect(edges.some((e) => e.source === id && e.target === 'cudn/l2-b')).toBe(true);
    expect(edges.some((e) => e.target === id)).toBe(false);
  });
});

describe('internet→router edge gating', () => {
  it('draws it from a PGW-attached subnet', () => {
    const { edges } = computeTieredLayout(buildModel(makeMap(1, 0, 1, 'pgw-fra')), noView, callbacks);
    expect(edges.some((e) => e.id === 'inet-router')).toBe(true);
  });

  it('suppresses it when no subnet has a PGW, despite a gateway uplink', () => {
    const { edges } = computeTieredLayout(buildModel(makeMap(1, 0)), noView, callbacks);
    expect(edges.some((e) => e.id === 'inet-router')).toBe(false);
  });

  it('falls back to the gateway uplink when the VPC data is unavailable', () => {
    const map = { ...makeMap(1, 0), subnets: [], vpcError: 'VPC data unavailable' };
    const { edges } = computeTieredLayout(buildModel(map), noView, callbacks);
    expect(edges.some((e) => e.id === 'inet-router')).toBe(true);
  });
});

describe('computeTieredLayout row wrapping', () => {
  it('wraps LocalNet units into rows of TIER.networksPerRow', () => {
    const model = buildModel(makeMap(TIER.networksPerRow + 1, 0));
    const { nodes } = computeTieredLayout(model, noView, callbacks);
    const localnets = nodes.filter((n) => n.type === NODE_TYPES.NETWORK && (n.data as NetworkNodeData).topologyKind === 'localnet');
    const rowYs = new Set(localnets.map((n) => n.position.y));
    expect(rowYs.size).toBe(2);
    const firstRow = localnets.filter((n) => n.position.y === Math.min(...rowYs));
    expect(firstRow).toHaveLength(TIER.networksPerRow);
  });
});

describe('computeTieredLayout networks this tool does not manage', () => {
  it('places an unmanaged LocalNet in the LocalNet tier with no subnet card', () => {
    const map: TopologyMap = {
      networks: [mapNet('theirs', { management: 'not-managed', state: 'none' })],
      vms: [mapVM('v', ['cudn/theirs'])],
      subnets: [],
      gateways: [],
      internet: { floatingIps: [], pars: [] },
    };
    const { nodes } = computeTieredLayout(buildModel(map), noView, callbacks);
    const n = nodes.find((x) => x.id === 'cudn/theirs')!;
    expect((n.data as NetworkNodeData).management).toBe('not-managed');
    expect(nodes.some((x) => x.type === NODE_TYPES.SUBNET)).toBe(false);
    expect(nodes.some((x) => x.id === vm('v'))).toBe(true);
  });
});

describe('computeTieredLayout VM on several networks', () => {
  const map: TopologyMap = {
    networks: ['north', 'south', 'icl'].map((n) => mapNet(`vsrx-${n}`, { management: 'not-managed', state: 'none' })),
    vms: [mapVM('vsrx', ['cudn/vsrx-north', 'cudn/vsrx-south', 'cudn/vsrx-icl'])],
    subnets: [],
    gateways: [],
    internet: { floatingIps: [], pars: [] },
  };
  const { nodes, edges } = computeTieredLayout(buildModel(map), noView, callbacks);

  it('draws the VM once and links it to all three networks', () => {
    expect(nodes.filter((n) => n.id === vm('vsrx'))).toHaveLength(1);
    for (const n of ['north', 'south', 'icl']) {
      expect(edges.some((e) => e.source === `cudn/vsrx-${n}` && e.target === vm('vsrx'))).toBe(true);
    }
  });

  it('carries the running state, the state word and the out and in lines on the card, and no interfaces', () => {
    const d = nodes.find((n) => n.id === vm('vsrx'))!.data as VMNodeData;
    expect(d.name).toBe('vsrx');
    expect(d.namespace).toBe('ns');
    expect(d.stopped).toBe(false);
    expect(d.stateWord).toBe('OK');
    expect(d.out).toEqual({ state: 'none', text: 'internal only' });
    expect(d.in).toEqual({ state: 'none', text: 'no inbound path' });
    expect(d).not.toHaveProperty('interfaces');
  });

  it('gives each line the colour of its own direction', () => {
    const m: TopologyMap = {
      ...map,
      vms: [
        mapVM('t7', ['cudn/vsrx-north'], {
          state: 'broken',
          out: { state: 'ok', text: 'gateway floating IP 203.0.113.41' },
          in: { state: 'broken', text: 'tcp 8080 blocked: gateway security group +1 more' },
        }),
      ],
    };
    const d = computeTieredLayout(buildModel(m), noView, callbacks).nodes.find((n) => n.id === vm('t7'))!.data as VMNodeData;
    expect(d.stateWord).toBe('Blocked');
    expect(d.out).toEqual({ state: 'ready', text: 'gateway floating IP 203.0.113.41' });
    expect(d.in).toEqual({ state: 'attention', text: 'tcp 8080 blocked: gateway security group +1 more' });
  });
});

describe('computeTieredLayout VM card size', () => {
  it('layout shows 6 VMs as cards and 7 as a group', () => {
    const six = computeTieredLayout(buildModel(makeMap(1, 6)), noView, callbacks).nodes;
    expect(six.filter((n) => n.type === NODE_TYPES.VM)).toHaveLength(6);
    expect(six.some((n) => n.type === NODE_TYPES.VM_GROUP)).toBe(false);
    const seven = computeTieredLayout(buildModel(makeMap(1, 7)), noView, callbacks).nodes;
    expect(seven.filter((n) => n.type === NODE_TYPES.VM)).toHaveLength(0);
    expect(seven.some((n) => n.type === NODE_TYPES.VM_GROUP)).toBe(true);
  });

  it('sizes VM cards 220 by 84 and keeps them inside their network column', () => {
    const nodes = computeTieredLayout(buildModel(makeMap(2, 6)), noView, callbacks).nodes;
    const cards = nodes.filter((n) => n.type === NODE_TYPES.VM);
    for (const c of cards) expect(c.style).toMatchObject({ width: 220, height: 84 });
    const net0 = nodes.find((n) => n.id === NET0)!;
    for (const c of cards.filter((n) => n.id.startsWith('vm/ns/vm-0-'))) {
      expect(c.position.x).toBeGreaterThanOrEqual(net0.position.x);
      expect(c.position.x + 220).toBeLessThanOrEqual(net0.position.x + TIER.cardWidth);
    }
  });

  it('leaves a stopped VM out of the group card counts', () => {
    const map = makeMap(1, 7);
    map.vms[0] = { ...map.vms[0], state: 'none', running: false };
    const group = computeTieredLayout(buildModel(map), noView, callbacks).nodes.find((n) => n.type === NODE_TYPES.VM_GROUP)!;
    expect((group.data as VMGroupData).counts).toEqual({ ready: 6 });
  });

  it('gives a stopped VM card no state to colour', () => {
    const map = makeMap(1, 1);
    map.vms[0] = { ...map.vms[0], state: 'none', running: false, out: { state: 'none', text: 'stopped' } };
    const card = computeTieredLayout(buildModel(map), noView, callbacks).nodes.find((n) => n.type === NODE_TYPES.VM)!;
    expect(card.data as VMNodeData).toMatchObject({ state: 'none', stateWord: 'Stopped', stopped: true });
  });

  it('colours a VM that is not running by its path state', () => {
    const map = makeMap(1, 2);
    map.vms[0] = { ...map.vms[0], state: 'broken', running: false }; // CrashLoopBackOff
    map.vms[1] = { ...map.vms[1], state: 'not-checked', running: false, out: { state: 'not-checked', text: 'starting' } };
    const cards = computeTieredLayout(buildModel(map), noView, callbacks).nodes.filter((n) => n.type === NODE_TYPES.VM);
    expect(cards[0].data as VMNodeData).toMatchObject({ state: 'attention', stateWord: 'Blocked', stopped: false });
    expect(cards[1].data as VMNodeData).toMatchObject({ state: 'na', stateWord: 'Starting', stopped: false });
  });

  it('makes the group card tall enough for two rows of counts and the click line', () => {
    const group = computeTieredLayout(buildModel(makeMap(1, 7)), noView, callbacks).nodes.find((n) => n.type === NODE_TYPES.VM_GROUP)!;
    expect(group.style!.height as number).toBeGreaterThanOrEqual(72);
  });

  it('counts the VM states on a group card', () => {
    const map = makeMap(1, 7);
    map.vms[0].state = 'broken';
    map.vms[1].state = 'warning';
    map.vms[2].state = 'not-checked';
    const group = computeTieredLayout(buildModel(map), noView, callbacks).nodes.find((n) => n.type === NODE_TYPES.VM_GROUP)!;
    expect((group.data as VMGroupData).counts).toEqual({ attention: 1, warning: 1, na: 1, ready: 4 });
  });
});

describe('computeTieredLayout VM grouping', () => {
  const model = buildModel(makeMap(1, TIER.vmGroupThreshold + 10)); // above the threshold → group, 2 pages

  it('collapses above-threshold VM sets into a group node with no VM nodes', () => {
    const { nodes } = computeTieredLayout(model, noView, callbacks);
    const group = nodes.find((n) => n.type === NODE_TYPES.VM_GROUP);
    expect(group).toBeDefined();
    expect(group!.id).toBe(groupNodeId(NET0));
    expect(nodes.filter((n) => n.type === NODE_TYPES.VM)).toHaveLength(0);
  });

  it('expansion renders only the current page of VM cards', () => {
    const view: TopologyViewState = { expandedGroups: new Set([NET0]), groupPages: new Map([[NET0, 1]]) };
    const { nodes } = computeTieredLayout(model, view, callbacks);
    const vms = nodes.filter((n) => n.type === NODE_TYPES.VM);
    expect(vms).toHaveLength(TIER.vmGroupThreshold + 10 - TIER.vmPageSize);
    const group = nodes.find((n) => n.type === NODE_TYPES.VM_GROUP)!;
    for (const v of vms) expect(v.position.y).toBeGreaterThan(group.position.y);
  });

  it('expansion pushes the next network row down', () => {
    const model2 = buildModel(makeMap(TIER.networksPerRow + 1, TIER.vmGroupThreshold + 10));
    const collapsed = computeTieredLayout(model2, noView, callbacks);
    const expanded = computeTieredLayout(model2, { expandedGroups: new Set([NET0]), groupPages: new Map() }, callbacks);
    const localnetsOf = (r: ReturnType<typeof computeTieredLayout>) =>
      r.nodes.filter((n) => n.type === NODE_TYPES.NETWORK && (n.data as NetworkNodeData).topologyKind === 'localnet');
    expect(localnetsOf(expanded).pop()!.position.y).toBeGreaterThan(localnetsOf(collapsed).pop()!.position.y);
  });

  it('renders an exactly-threshold VM count inline with no group node', () => {
    const { nodes } = computeTieredLayout(buildModel(makeMap(1, TIER.vmGroupThreshold)), noView, callbacks);
    expect(nodes.find((n) => n.type === NODE_TYPES.VM_GROUP)).toBeUndefined();
    expect(nodes.filter((n) => n.type === NODE_TYPES.VM)).toHaveLength(TIER.vmGroupThreshold);
  });
});

describe('computeTieredLayout gateways', () => {
  it('centers a gateway over its routed L2 networks', () => {
    const { nodes } = computeTieredLayout(buildModel(makeMap(1, 0, 2)), noView, callbacks);
    const gw = nodes.find((n) => n.id === GW)!;
    const xs = ['cudn/l2-0', 'cudn/l2-1'].map((id) => nodes.find((n) => n.id === id)!.position.x);
    expect(gw.position.x).toBeGreaterThanOrEqual(Math.min(...xs));
    expect(gw.position.x).toBeLessThanOrEqual(Math.max(...xs));
  });

  it('pushes gateways that want the same x apart by at least one column stride', () => {
    const map = makeMap(1, 0);
    map.gateways.push({ namespace: 'gws', name: 'gw-b', state: 'ok', networkKeys: ['cudn/l2-0'], uplinkNetworkKey: '', floatingIp: '', parCidr: '' });
    const { nodes } = computeTieredLayout(buildModel(map), noView, callbacks);
    const g1 = nodes.find((n) => n.id === GW)!;
    const g2 = nodes.find((n) => n.id === gatewayNodeId('gws', 'gw-b'))!;
    expect(Math.abs(g2.position.x - g1.position.x)).toBeGreaterThanOrEqual(TIER.cardWidth + TIER.columnGap);
    expect(g2.position.y).toBe(g1.position.y);
  });
});

describe('computeTieredLayout network and subnet node data', () => {
  const map: TopologyMap = {
    networks: [mapNet('localnet-1', { subnetId: 'sn0', management: 'managed-adopted', state: 'broken' })],
    vms: [],
    subnets: [{ id: 'sn0', name: 'rovs-localnet-1', cidr: '192.168.8.0/24', publicGatewayName: '', networkAclName: 'acl-x' }],
    gateways: [],
    internet: { floatingIps: [], pars: [] },
  };
  const { nodes } = computeTieredLayout(buildModel(map), noView, callbacks);

  it('carries management and state on the network card', () => {
    const d = nodes.find((n) => n.id === 'cudn/localnet-1')!.data as NetworkNodeData;
    expect(d.management).toBe('managed-adopted');
    expect(d.rollupState).toBe('attention');
    expect(d.provisioned).toBe(true);
  });

  it('carries the VPC details and ACL name on the subnet card', () => {
    const d = nodes.find((n) => n.id === SN0)!.data as { cidr?: string; networkAclName?: string; subnetId?: string };
    expect(d.subnetId).toBe('sn0');
    expect(d.cidr).toBe('192.168.8.0/24');
    expect(d.networkAclName).toBe('acl-x');
  });
});

describe('computeTieredPathNodeIds full chain', () => {
  const model = buildModel(makeMap(1, 2, 1, 'pgw-fra'));

  it('selecting an L2 network lights the path up to the internet', () => {
    const ids = computeTieredPathNodeIds('cudn/l2-0', model);
    for (const id of ['cudn/l2-0', GW, 'cudn/net-up', SNUP, VPC_ROUTER_NODE_ID, 'internet']) expect(ids).toContain(id);
  });

  it('selecting a VM lights its localnet chain and group node', () => {
    const ids = computeTieredPathNodeIds(vm('vm-0-0'), model);
    for (const id of [vm('vm-0-0'), NET0, SN0, VPC_ROUTER_NODE_ID, groupNodeId(NET0)]) expect(ids).toContain(id);
  });

  it('selecting a gateway lights uplink chain and routed L2s', () => {
    const ids = computeTieredPathNodeIds(GW, model);
    for (const id of [GW, 'cudn/net-up', SNUP, VPC_ROUTER_NODE_ID, 'internet', 'cudn/l2-0']) expect(ids).toContain(id);
  });

  it('selecting a subnet lights its localnet, router, and uplinked gateways', () => {
    const ids = computeTieredPathNodeIds(SNUP, model);
    for (const id of [SNUP, 'cudn/net-up', VPC_ROUTER_NODE_ID, GW]) expect(ids).toContain(id);
  });

  it('selecting the router lights internet and all subnets', () => {
    const ids = computeTieredPathNodeIds(VPC_ROUTER_NODE_ID, model);
    for (const id of ['internet', SN0, SNUP]) expect(ids).toContain(id);
  });

  it('selecting a VM on a gatewayed network lights the gateway and its chips', () => {
    const map = makeMap(1, 2);
    map.gateways[0].floatingIp = '158.1.1.1';
    map.internet.floatingIps = ['158.1.1.1'];
    map.vms.push(mapVM('vm-t1', ['cudn/net-up']));
    const ids = computeTieredPathNodeIds(vm('vm-t1'), buildModel(map));
    for (const id of [vm('vm-t1'), 'cudn/net-up', SNUP, VPC_ROUTER_NODE_ID, 'internet', GW, 'fip-158.1.1.1']) expect(ids).toContain(id);
  });
});

describe('computeTieredLayout shared subnet dedupe', () => {
  const map: TopologyMap = {
    networks: [mapNet('net-a', { subnetId: 'sn-shared' }), mapNet('net-b', { subnetId: 'sn-shared' })],
    vms: [],
    subnets: [{ id: 'sn-shared', name: 'shared-subnet', cidr: '10.5.0.0/24', publicGatewayName: '', networkAclName: '' }],
    gateways: [],
    internet: { floatingIps: [], pars: [] },
  };
  const { nodes, edges } = computeTieredLayout(buildModel(map), noView, callbacks);
  const shared = subnetNodeId('sn-shared');

  it('renders one subnet node and one router→subnet edge', () => {
    expect(nodes.filter((n) => n.id === shared)).toHaveLength(1);
    expect(edges.filter((e) => e.id === `rt-${shared}`)).toHaveLength(1);
  });

  it('draws a subnet→localnet edge for each sharing network', () => {
    expect(edges.some((e) => e.id === `sub-${shared}-cudn/net-a`)).toBe(true);
    expect(edges.some((e) => e.id === `sub-${shared}-cudn/net-b`)).toBe(true);
  });
});

describe('computeTieredLayout FIP/PAR chips', () => {
  const map = makeMap(1, 1);
  map.gateways[0].floatingIp = '198.51.100.1';
  map.gateways[0].parCidr = '192.0.2.0/28';
  map.internet = { floatingIps: ['198.51.100.1', '198.51.100.9'], pars: ['192.0.2.0/28'] };
  const model = buildModel(map);

  it('renders FIP and PAR chips wired to their gateway, and a standalone FIP chip', () => {
    const { nodes, edges } = computeTieredLayout(model, noView, callbacks);
    expect(nodes.some((n) => n.id === 'fip-198.51.100.1' && n.type === NODE_TYPES.FLOATING_IP)).toBe(true);
    expect(nodes.some((n) => n.id === 'fip-198.51.100.9' && n.type === NODE_TYPES.FLOATING_IP)).toBe(true);
    expect(nodes.some((n) => n.id === `par-${GW}` && n.type === NODE_TYPES.PAR)).toBe(true);
    expect(edges.some((e) => e.source === 'fip-198.51.100.1' && e.target === GW)).toBe(true);
    expect(edges.some((e) => e.source === `par-${GW}` && e.target === GW)).toBe(true);
  });

  it('selecting the gateway includes its FIP and PAR chips in the path', () => {
    const ids = computeTieredPathNodeIds(GW, model);
    expect(ids).toContain('fip-198.51.100.1');
    expect(ids).toContain(`par-${GW}`);
  });
});

describe('problemNodeIds (focus on problems)', () => {
  const map: TopologyMap = {
    networks: [
      mapNet('bad', { subnetId: 'sn-bad', state: 'broken' }),
      mapNet('good', { subnetId: 'sn-good' }),
      mapNet('theirs', { management: 'not-managed', state: 'none' }),
    ],
    vms: [
      mapVM('on-bad', ['cudn/bad']),
      mapVM('on-good', ['cudn/good']),
      mapVM('broken-on-good', ['cudn/good'], { state: 'broken' }),
      mapVM('warning-on-good', ['cudn/good'], { state: 'warning' }),
      mapVM('on-theirs', ['cudn/theirs']),
    ],
    subnets: [
      { id: 'sn-bad', name: 'sn-bad', cidr: '', publicGatewayName: '', networkAclName: '' },
      { id: 'sn-good', name: 'sn-good', cidr: '', publicGatewayName: '', networkAclName: '' },
    ],
    gateways: [],
    internet: { floatingIps: [], pars: [] },
  };
  const ids = problemNodeIds(buildModel(map));

  it('keeps broken nodes and their VMs, and broken VMs', () => {
    for (const id of ['cudn/bad', subnetNodeId('sn-bad'), vm('on-bad'), vm('broken-on-good')]) expect(ids.has(id)).toBe(true);
  });

  it('keeps a VM with a warning', () => {
    expect(ids.has(vm('warning-on-good'))).toBe(true);
  });

  it('keeps the owning network and subnet of a broken VM', () => {
    for (const id of ['cudn/good', subnetNodeId('sn-good'), groupNodeId('cudn/good')]) expect(ids.has(id)).toBe(true);
  });

  it('drops healthy VMs and neutral networks', () => {
    for (const id of [vm('on-good'), 'cudn/theirs', vm('on-theirs')]) expect(ids.has(id)).toBe(false);
  });

  it('keeps the VMs, networks and subnets of a broken gateway', () => {
    const m: TopologyMap = {
      networks: [mapNet('l2', { topology: 'Layer2', management: 'layer2' }), mapNet('other', { subnetId: 'sn-o' })],
      vms: [mapVM('behind-gw', ['cudn/l2']), mapVM('elsewhere', ['cudn/other'])],
      subnets: [],
      gateways: [{ namespace: 'gws', name: 'gw-bad', state: 'broken', networkKeys: ['cudn/l2'], uplinkNetworkKey: 'cudn/other', floatingIp: '', parCidr: '' }],
      internet: { floatingIps: [], pars: [] },
    };
    const gids = problemNodeIds(buildModel(m));
    for (const id of [gatewayNodeId('gws', 'gw-bad'), 'cudn/l2', vm('behind-gw')]) expect(gids.has(id)).toBe(true);
    expect(gids.has(vm('elsewhere'))).toBe(false);
  });
});

describe('computeTieredLayout high availability gateway', () => {
  const heightOf = (map: TopologyMap) => {
    const { nodes } = computeTieredLayout(buildModel(map), noView, callbacks);
    return Number(nodes.find((n) => n.id === GW)!.style?.height);
  };
  const withHA = (): TopologyMap => {
    const map = makeMap(1, 1);
    map.gateways[0].ha = {
      activeMember: 0,
      standbyReady: true,
      members: [
        { index: 0, nodeName: 'w1', role: 'Active', ready: true },
        { index: 1, nodeName: 'w2', role: 'Standby', ready: true },
      ],
    };
    return map;
  };

  it('gives an HA gateway card room for its two pod rows', () => {
    expect(heightOf(withHA())).toBe(heightOf(makeMap(1, 1)) + TIER.gatewayHaExtra);
  });
});
