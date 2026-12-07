import {
  buildModel,
  hopHealth,
  vmStateWord,
  vmLine,
  worstHop,
  matchSearch,
  modelHasId,
  resolveFocusTarget,
  vmNodeId,
  gatewayNodeId,
  subnetNodeId,
  POD_NETWORK_ID,
  OTHER_NETWORKS_ID,
} from '../model';
import { TopologyMap, MapNetwork, MapVM, MapGateway, MapSubnet } from '../../api/topologyPath';

const net = (name: string, over: Partial<MapNetwork> = {}): MapNetwork => ({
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

const vm = (ns: string, name: string, keys: string[], over: Partial<MapVM> = {}): MapVM => ({
  namespace: ns,
  name,
  state: 'ok',
  running: true,
  interfaces: keys.map((k, i) => ({ name: `net${i}`, networkKey: k, ip: `10.0.${i}.5`, mac: `02:00:00:00:00:0${i}` })),
  out: { state: 'none', text: 'internal only' },
  in: { state: 'none', text: 'no inbound path' },
  ...over,
});

const gw = (name: string, over: Partial<MapGateway> = {}): MapGateway => ({
  namespace: 'gws',
  name,
  state: 'ok',
  networkKeys: [],
  uplinkNetworkKey: '',
  floatingIp: '',
  parCidr: '',
  ...over,
});

const subnet = (id: string, over: Partial<MapSubnet> = {}): MapSubnet => ({
  id,
  name: `${id}-name`,
  cidr: '10.0.0.0/24',
  publicGatewayName: '',
  networkAclName: 'acl-1',
  ...over,
});

const mapOf = (over: Partial<TopologyMap> = {}): TopologyMap => ({
  networks: [],
  vms: [],
  gateways: [],
  subnets: [],
  internet: { floatingIps: [], pars: [] },
  ...over,
});

// A vSRX case: a VM not made by this tool, on three networks this
// tool does not manage.
const vsrxMap = mapOf({
  networks: [
    net('vsrx-north', { management: 'not-managed', state: 'none' }),
    net('vsrx-south', { management: 'not-managed', state: 'none' }),
    net('vsrx-icl', { management: 'not-managed', state: 'none' }),
  ],
  vms: [vm('vsrx-test', 'vsrx', ['cudn/vsrx-north', 'cudn/vsrx-south', 'cudn/vsrx-icl'])],
});

describe('buildModel VMs', () => {
  const model = buildModel(vsrxMap);

  it('places a VM not made by this tool under its first network and links it to all three', () => {
    const north = model.networks.find((n) => n.id === 'cudn/vsrx-north')!;
    expect(north.vms.map((v) => v.id)).toEqual([vmNodeId('vsrx-test', 'vsrx')]);
    const v = north.vms[0];
    expect(v.networkId).toBe('cudn/vsrx-north');
    expect(v.networkIds).toEqual(['cudn/vsrx-north', 'cudn/vsrx-south', 'cudn/vsrx-icl']);
    expect(model.networks.find((n) => n.id === 'cudn/vsrx-south')!.vms).toHaveLength(0);
  });

  it('counts the VM once on the page and once on each network it touches', () => {
    expect(model.counts).toEqual({ networks: 3, vms: 1, gateways: 0 });
    for (const n of model.networks) expect(n.vmCount).toBe(1);
  });

  it('puts a VM with no network of its own on a synthetic pod network', () => {
    const m = buildModel(mapOf({ vms: [vm('ns', 'podvm', [''])] }));
    const pod = m.networks.find((n) => n.id === POD_NETWORK_ID)!;
    expect(pod.management).toBe('pod');
    expect(pod.topologyKind).toBe('layer2');
    expect(pod.vms.map((v) => v.id)).toEqual([vmNodeId('ns', 'podvm')]);
  });

  it('puts a VM whose network keys are all unknown on an "Other networks" card, not the pod network', () => {
    const m = buildModel(mapOf({ vms: [vm('ns', 'lost', ['cudn/gone'])] }));
    expect(m.networks.some((n) => n.id === POD_NETWORK_ID)).toBe(false);
    const other = m.networks.find((n) => n.id === OTHER_NETWORKS_ID)!;
    expect(other.name).toBe('Other networks');
    expect(other.management).toBe('other');
    expect(other.vms.map((v) => v.id)).toEqual([vmNodeId('ns', 'lost')]);
  });

  it('draws no pod network when every VM has a network', () => {
    expect(buildModel(vsrxMap).networks.some((n) => n.id === POD_NETWORK_ID)).toBe(false);
  });
});

describe('worstHop', () => {
  it('ranks broken > warning > not-checked > ok > none', () => {
    expect(worstHop(['ok', 'broken', 'warning'])).toBe('broken');
    expect(worstHop(['ok', 'warning', 'not-checked'])).toBe('warning');
    expect(worstHop(['none', 'ok', 'not-checked'])).toBe('not-checked');
    expect(worstHop(['none', 'ok'])).toBe('ok');
    expect(worstHop([])).toBe('none');
  });
});

describe('hopHealth', () => {
  it('maps warning to warning, broken to attention and the rest to neutral', () => {
    expect(hopHealth('warning')).toBe('warning');
    expect(hopHealth('broken')).toBe('attention');
    expect(hopHealth('ok')).toBe('ready');
    expect(hopHealth('not-checked')).toBe('na');
    expect(hopHealth('none')).toBe('na');
  });
});

describe('buildModel network facts', () => {
  const m = buildModel(
    mapOf({
      networks: [
        net('vsrx-north', {
          management: 'not-managed',
          state: 'none',
          vlan: '190',
          subnetName: 'vsrx-north-sn',
          subnetSource: 'seen-through-vms',
          cidr: '10.20.30.0/24',
        }),
        net('l2', { topology: 'Layer2', management: 'layer2', gatewayName: 'gw-a' }),
      ],
      vms: [vm('ns', 'podvm', ['']), vm('ns', 'lost', ['cudn/gone'])],
    }),
  );
  const byId = (id: string) => m.networks.find((n) => n.id === id)!;

  it('carries the type, VLAN and VPC subnet of a LocalNet', () => {
    expect(byId('cudn/vsrx-north')).toMatchObject({
      typeLabel: 'LocalNet',
      vlan: '190',
      subnetName: 'vsrx-north-sn',
      subnetSource: 'seen-through-vms',
      cidr: '10.20.30.0/24',
    });
  });

  it('carries the type and gateway of a Layer 2 network', () => {
    expect(byId('cudn/l2')).toMatchObject({ typeLabel: 'Layer 2', gatewayName: 'gw-a' });
  });

  it('finds a network by its VLAN or VPC subnet name in search', () => {
    expect(matchSearch(m, '190')!.matchedIds).toContain('cudn/vsrx-north');
    expect(matchSearch(m, 'north-sn')!.matchedIds).toContain('cudn/vsrx-north');
  });

  it('types the pod network as Pod and the catch-all as Other', () => {
    expect(byId(POD_NETWORK_ID).typeLabel).toBe('Pod');
    expect(byId(OTHER_NETWORKS_ID).typeLabel).toBe('Other');
  });
});

describe('vmStateWord', () => {
  const word = (over: Partial<MapVM>) => vmStateWord(vm('ns', 'v', [], over));
  it('says Blocked for a VM that is not running but blocked, such as one in CrashLoopBackOff', () => {
    expect(word({ running: false, state: 'broken' })).toBe('Blocked');
  });
  it('says Stopped when the state is none or the out line says stopped', () => {
    expect(word({ running: false, state: 'none', out: { state: 'none', text: 'stopped' } })).toBe('Stopped');
    expect(word({ running: false, state: 'none' })).toBe('Stopped');
    expect(word({ running: false, state: 'not-checked', out: { state: 'none', text: 'stopped' } })).toBe('Stopped');
  });
  it('says Starting for a VM that is not running yet', () => {
    expect(word({ running: false, state: 'not-checked', out: { state: 'not-checked', text: 'starting' } })).toBe('Starting');
  });
  it('does not crash on a VM from an older server with no out or in line', () => {
    const old = vm('ns', 'v', []) as Partial<MapVM>;
    delete old.out;
    delete old.in;
    expect(vmStateWord(old as MapVM)).toBe('OK');
    expect(vmLine(undefined)).toEqual({ state: 'none', text: '' });
    expect(() => buildModel(mapOf({ networks: [net('a')], vms: [vm('ns', 'v', ['cudn/a']), old as MapVM] }))).not.toThrow();
  });
  it('names each state', () => {
    expect(word({ state: 'broken' })).toBe('Blocked');
    expect(word({ state: 'warning' })).toBe('Warning');
    expect(word({ state: 'not-checked' })).toBe('Not checked');
    expect(word({ state: 'ok' })).toBe('OK');
  });
  it('says Starting when the out line says starting', () => {
    expect(word({ state: 'not-checked', out: { state: 'not-checked', text: 'starting' } })).toBe('Starting');
  });
});

describe('buildModel health states', () => {
  it('counts the states of the VMs under a network, not the network itself', () => {
    const m = buildModel(
      mapOf({
        networks: [net('mine')],
        vms: [vm('ns', 'v1', ['cudn/mine'], { state: 'broken' }), vm('ns', 'v2', ['cudn/mine'])],
      }),
    );
    expect(m.networks[0].stateCounts).toEqual({ attention: 1, ready: 1 });
  });

  it('does not count a stopped VM in "On this network"', () => {
    const m = buildModel(
      mapOf({
        networks: [net('mine')],
        vms: [vm('ns', 'v1', ['cudn/mine']), vm('ns', 'v2', ['cudn/mine'], { state: 'none', running: false })],
      }),
    );
    expect(m.networks[0].stateCounts).toEqual({ ready: 1 });
  });

  it('keeps the wire state on each VM and network', () => {
    const m = buildModel(
      mapOf({ networks: [net('mine', { state: 'not-checked' })], vms: [vm('ns', 'v1', ['cudn/mine'], { state: 'none', running: false })] }),
    );
    expect(m.networks[0].ownHop).toBe('not-checked');
    expect(m.networks[0].vms[0].hop).toBe('none');
  });

  it('rolls ok and not-checked VMs on a managed network up to Not checked', () => {
    const m = buildModel(
      mapOf({
        networks: [net('mine')],
        vms: [vm('ns', 'v1', ['cudn/mine']), vm('ns', 'v2', ['cudn/mine'], { state: 'not-checked' })],
      }),
    );
    expect(m.networks[0].rollupHop).toBe('not-checked');
    expect(m.networks[0].rollupState).toBe('na');
  });

  it('does not count a Layer 2 or pod network itself as Not checked', () => {
    const m = buildModel(
      mapOf({
        networks: [net('l2', { topology: 'Layer2', management: 'layer2', state: 'none' })],
        vms: [vm('ns', 'on-l2', ['cudn/l2']), vm('ns', 'on-pod', [''])],
      }),
    );
    expect(m.networks.find((n) => n.id === 'cudn/l2')!.stateCounts).toEqual({ ready: 1 });
    expect(m.networks.find((n) => n.id === POD_NETWORK_ID)!.stateCounts).toEqual({ ready: 1 });
  });

  it('rolls a warning VM into a managed network as warning', () => {
    const m = buildModel(mapOf({ networks: [net('mine')], vms: [vm('ns', 'v1', ['cudn/mine'], { state: 'warning' })] }));
    expect(m.networks[0].rollupState).toBe('warning');
  });

  it('maps only broken to attention; not-checked and none stay neutral', () => {
    const m = buildModel(
      mapOf({
        networks: [net('a', { state: 'broken' }), net('b', { state: 'not-checked' }), net('c', { state: 'none' }), net('d', { state: 'ok' })],
      }),
    );
    const s = (name: string) => m.networks.find((n) => n.name === name)!.ownState;
    expect(s('a')).toBe('attention');
    expect(s('b')).toBe('na');
    expect(s('c')).toBe('na');
    expect(s('d')).toBe('ready');
  });

  it('rolls a broken VM into a managed network but not into a network this tool does not manage', () => {
    const m = buildModel(
      mapOf({
        networks: [net('mine'), net('theirs', { management: 'not-managed', state: 'none' })],
        vms: [vm('ns', 'v1', ['cudn/mine'], { state: 'broken' }), vm('ns', 'v2', ['cudn/theirs'], { state: 'broken' })],
      }),
    );
    expect(m.networks.find((n) => n.name === 'mine')!.rollupState).toBe('attention');
    expect(m.networks.find((n) => n.name === 'theirs')!.rollupState).toBe('na');
  });
});

describe('buildModel subnets and gateways', () => {
  const map = mapOf({
    networks: [
      net('up', { subnetId: 'sn-up', cidr: '10.0.9.0/28' }),
      net('lan', { subnetId: 'sn-lan', management: 'managed-adopted' }),
      net('l2', { topology: 'Layer2', management: 'layer2', state: 'ok' }),
      net('theirs', { management: 'not-managed', state: 'none' }),
    ],
    subnets: [
      subnet('sn-up', { publicGatewayName: 'pgw-fra' }),
      subnet('sn-lan', { cidr: '10.0.1.0/24', publicGatewayName: '', networkAclName: 'acl-lan' }),
    ],
    gateways: [
      gw('gw-a', { networkKeys: ['cudn/l2', 'cudn/up'], uplinkNetworkKey: 'cudn/up', floatingIp: '158.1.1.1', parCidr: '192.0.2.0/28' }),
    ],
    internet: { floatingIps: ['158.1.1.1', '158.1.1.2'], pars: ['192.0.2.0/28'] },
  });
  const model = buildModel(map);

  it('gives each managed LocalNet a subnet card with the VPC details, and the others none', () => {
    const up = model.subnets.find((s) => s.id === subnetNodeId('sn-up'))!;
    expect(up.name).toBe('sn-up-name');
    expect(up.publicGatewayId).toBe('pgw-fra');
    const lan = model.subnets.find((s) => s.id === subnetNodeId('sn-lan'))!;
    expect(lan.publicGatewayId).toBe(''); // VPC data present, none attached
    expect(lan.networkAclName).toBe('acl-lan');
    expect(lan.cidr).toBe('10.0.1.0/24');
    expect(model.networks.find((n) => n.name === 'l2')!.subnetModelId).toBeUndefined();
    expect(model.networks.find((n) => n.name === 'theirs')!.subnetModelId).toBeUndefined();
    expect(model.subnets).toHaveLength(2);
  });

  it('leaves the public gateway unknown when the VPC data is unavailable', () => {
    const m = buildModel({ ...map, subnets: [], vpcError: 'VPC data unavailable' });
    const up = m.subnets.find((s) => s.id === subnetNodeId('sn-up'))!;
    expect(up.publicGatewayId).toBeUndefined();
    expect(up.cidr).toBe('10.0.9.0/28'); // falls back to the network's own CIDR
  });

  it('reuses one subnet card when two networks share a subnet', () => {
    const m = buildModel(
      mapOf({
        networks: [net('a', { subnetId: 'sn-x' }), net('b', { subnetId: 'sn-x' })],
        subnets: [subnet('sn-x')],
      }),
    );
    expect(m.subnets).toHaveLength(1);
    for (const n of m.networks) expect(n.subnetModelId).toBe(subnetNodeId('sn-x'));
  });

  it('resolves gateway networks, uplink, floating IP and PAR', () => {
    const g = model.gateways[0];
    expect(g.id).toBe(gatewayNodeId('gws', 'gw-a'));
    expect(g.networkIds).toEqual(['cudn/l2', 'cudn/up']);
    expect(g.uplinkNetworkId).toBe('cudn/up');
    expect(g.hasUplink).toBe(true);
    expect(g.fipAddress).toBe('158.1.1.1');
    expect(g.parCidr).toBe('192.0.2.0/28');
    expect(model.networks.find((n) => n.name === 'up')!.isUplink).toBe(true);
    expect(model.networks.find((n) => n.name === 'l2')!.gatewayIds).toEqual([g.id]);
  });

  it('treats a gateway with no uplink as an internal router', () => {
    const m = buildModel(mapOf({ networks: [net('l2', { topology: 'Layer2', management: 'layer2' })], gateways: [gw('r', { networkKeys: ['cudn/l2'] })] }));
    expect(m.gateways[0].hasUplink).toBe(false);
    expect(m.hasExternal).toBe(false);
  });

  it('lists only floating IPs that no gateway owns as standalone', () => {
    expect(model.standaloneFips.map((f) => f.address)).toEqual(['158.1.1.2']);
  });

  it('orders gateway networks before unrouted ones and flags external presence', () => {
    const names = model.networks.map((n) => n.name);
    expect(names.indexOf('up')).toBeLessThan(names.indexOf('lan'));
    expect(model.hasExternal).toBe(true);
  });
});

describe('modelHasId', () => {
  const model = buildModel(
    mapOf({
      networks: [net('a', { subnetId: 'sn-a' })],
      subnets: [subnet('sn-a')],
      vms: [vm('ns', 'v1', ['cudn/a'])],
      gateways: [gw('g', { networkKeys: ['cudn/a'], floatingIp: '1.2.3.4' })],
      internet: { floatingIps: ['1.2.3.4', '5.6.7.8'], pars: [] },
    }),
  );

  it('finds networks, subnets, VMs, gateways, FIP chips, groups and the router', () => {
    for (const id of [
      'cudn/a',
      subnetNodeId('sn-a'),
      vmNodeId('ns', 'v1'),
      gatewayNodeId('gws', 'g'),
      'group-cudn/a',
      'vpc-router',
      'fip-1.2.3.4',
      'fip-5.6.7.8',
    ]) {
      expect(modelHasId(model, id)).toBe(true);
    }
  });

  it('returns false for an id absent from the model', () => {
    expect(modelHasId(model, 'nonexistent')).toBe(false);
  });
});

describe('resolveFocusTarget', () => {
  const model = buildModel(
    mapOf({
      networks: [net('a', { subnetId: 'sn-a' })],
      subnets: [subnet('sn-a')],
      vms: [vm('ns', 'v1', ['cudn/a']), vm('ns', 'v2', ['cudn/a'])],
      gateways: [gw('g', { networkKeys: ['cudn/a'] })],
    }),
  );

  it('resolves a network by name or key', () => {
    expect(resolveFocusTarget(model, 'a')).toEqual({ id: 'cudn/a' });
    expect(resolveFocusTarget(model, 'cudn/a')).toEqual({ id: 'cudn/a' });
  });

  it('resolves a gateway by name', () => {
    expect(resolveFocusTarget(model, 'g')).toEqual({ id: gatewayNodeId('gws', 'g') });
  });

  it('resolves a VM by name or namespace/name with its network and index', () => {
    const expected = { id: vmNodeId('ns', 'v2'), networkId: 'cudn/a', vmIndex: 1 };
    expect(resolveFocusTarget(model, 'v2')).toEqual(expected);
    expect(resolveFocusTarget(model, 'ns/v2')).toEqual(expected);
  });

  it('resolves the router by id or text', () => {
    expect(resolveFocusTarget(model, 'vpc-router')).toEqual({ id: 'vpc-router' });
    expect(resolveFocusTarget(model, 'VPC Router')).toEqual({ id: 'vpc-router' });
  });

  it('does not resolve the router when there are no subnets', () => {
    expect(resolveFocusTarget(buildModel(vsrxMap), 'vpc-router')).toBeNull();
  });

  it('returns null when nothing matches', () => {
    expect(resolveFocusTarget(model, 'no-such-thing')).toBeNull();
  });
});

describe('matchSearch', () => {
  const vms = [1, 2, 3, 4, 5, 6, 7].map((i) =>
    vm('ns', `vm-${i}`, [], {
      interfaces: [{ name: 'n0', networkKey: 'cudn/a', ip: `10.0.1.${i}`, mac: `02:00:00:00:00:0${i}` }],
    }),
  );
  const model = buildModel(
    mapOf({
      networks: [net('a', { subnetId: 'sn-a', cidr: '10.0.1.0/24' })],
      subnets: [subnet('sn-a', { name: 'sn-a-name', cidr: '10.0.1.0/24' })],
      vms,
      gateways: [gw('gw-a')],
    }),
  );

  it('returns null for an empty or whitespace query', () => {
    expect(matchSearch(model, '')).toBeNull();
    expect(matchSearch(model, '   ')).toBeNull();
  });

  it('matches VMs by name, IP and MAC, case-insensitively', () => {
    expect(matchSearch(model, 'VM-3')!.matchedIds).toContain(vmNodeId('ns', 'vm-3'));
    expect(matchSearch(model, '10.0.1.4')!.matchedIds).toContain(vmNodeId('ns', 'vm-4'));
    expect(matchSearch(model, '02:00:00:00:00:05')!.matchedIds).toContain(vmNodeId('ns', 'vm-5'));
  });

  it('still finds a VM by MAC, though the card no longer shows it', () => {
    const m = matchSearch(model, '02:00:00:00:00:07')!;
    expect([...m.matchedIds]).toEqual([vmNodeId('ns', 'vm-7')]);
  });

  it('expands the group of a matched VM and picks its page', () => {
    const m = matchSearch(model, 'vm-7')!;
    expect(m.expandGroups.has('cudn/a')).toBe(true);
    expect(m.groupPages.get('cudn/a')).toBe(0);
  });

  it('matches networks, subnet cards by name and CIDR, and gateways', () => {
    expect(matchSearch(model, '10.0.1.0')!.matchedIds).toContain('cudn/a');
    expect(matchSearch(model, 'sn-a-name')!.matchedIds).toContain(subnetNodeId('sn-a'));
    expect(matchSearch(model, 'gw-a')!.matchedIds).toContain(gatewayNodeId('gws', 'gw-a'));
  });

  it('matches the router by text only when there are subnets', () => {
    expect(matchSearch(model, 'vpc router')!.matchedIds).toContain('vpc-router');
    expect(matchSearch(buildModel(vsrxMap), 'vpc router')!.matchedIds.has('vpc-router')).toBe(false);
  });
});

describe('buildModel gateway high availability', () => {
  it('carries the member pair of an HA gateway and nothing for a plain one', () => {
    const ha = {
      activeMember: 1,
      standbyReady: true,
      members: [
        { index: 0, nodeName: 'w1', role: 'Standby', ready: true },
        { index: 1, nodeName: 'w2', role: 'Active', ready: true },
      ],
    };
    const model = buildModel(mapOf({ gateways: [gw('gw-ha', { ha }), gw('gw-plain')] }));
    expect(model.gateways.find((g) => g.name === 'gw-ha')!.ha).toEqual(ha);
    expect(model.gateways.find((g) => g.name === 'gw-plain')!.ha).toBeUndefined();
  });
});
