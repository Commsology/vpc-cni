import { buildModel, gatewayNodeId, lbNodeId, modelHasId, vmNodeId } from '../model';
import { computeTieredLayout, computeTieredPathNodeIds, problemNodeIds, TopologyViewState, VPC_ROUTER_NODE_ID } from '../layout';
import { NODE_TYPES } from '../types';
import { MapLoadBalancer, MapNetwork, MapVM, TopologyMap } from '../../api/topologyPath';

const noView: TopologyViewState = { expandedGroups: new Set(), groupPages: new Map() };
const callbacks = { onGroupPage: jest.fn() };

const net: MapNetwork = {
  key: 'cudn/lan',
  name: 'lan',
  namespace: '',
  kind: 'ClusterUserDefinedNetwork',
  topology: 'Localnet',
  management: 'managed',
  state: 'ok',
  subnetId: 'sn-1',
  cidr: '10.0.0.0/24',
  vlan: '100',
  subnetName: 'lan-subnet',
  subnetSource: 'managed',
  gatewayName: '',
};

const vm = (name: string): MapVM => ({
  namespace: 'demo',
  name,
  state: 'ok',
  running: true,
  interfaces: [{ name: 'nic0', networkKey: 'cudn/lan', ip: '10.0.0.5', mac: '02:00:00:00:00:01' }],
  out: { state: 'none', text: 'internal only' },
  in: { state: 'none', text: 'no inbound path' },
});

const lb = (over: Partial<MapLoadBalancer> = {}): MapLoadBalancer => ({
  namespace: 'demo',
  name: 'web',
  exposure: 'public',
  state: 'broken',
  address: 'lb.example',
  memberVMs: ['demo/web1', 'demo/web2'],
  ...over,
});

const mapOf = (loadBalancers: MapLoadBalancer[]): TopologyMap => ({
  networks: [net],
  vms: [vm('web1'), vm('web2')],
  gateways: [],
  loadBalancers,
  subnets: [{ id: 'sn-1', name: 'lan-subnet', cidr: '10.0.0.0/24', publicGatewayName: '', networkAclName: 'acl' }],
  internet: { floatingIps: [], pars: [] },
});

const edgesOf = (m: TopologyMap) => computeTieredLayout(buildModel(m), noView, callbacks).edges.map((e) => `${e.source}->${e.target}`);

describe('load balancers in the topology', () => {
  it('builds one model per load balancer, with health from its state', () => {
    const model = buildModel(mapOf([lb()]));
    expect(model.loadBalancers).toHaveLength(1);
    const m = model.loadBalancers[0];
    expect(m.id).toBe(lbNodeId('demo', 'web'));
    expect(m.state).toBe('attention');
    expect(m.memberVMIds).toEqual([vmNodeId('demo', 'web1'), vmNodeId('demo', 'web2')]);
    expect(model.hasExternal).toBe(true);
    expect(modelHasId(model, m.id)).toBe(true);
  });

  it('treats a map without load balancers as none', () => {
    const m = mapOf([]);
    delete m.loadBalancers;
    expect(buildModel(m).loadBalancers).toEqual([]);
  });

  it('draws a public load balancer from the internet to each member VM', () => {
    const { nodes } = computeTieredLayout(buildModel(mapOf([lb()])), noView, callbacks);
    expect(nodes.find((n) => n.id === lbNodeId('demo', 'web'))?.type).toBe(NODE_TYPES.LOAD_BALANCER);
    const edges = edgesOf(mapOf([lb()]));
    expect(edges).toContain(`internet->${lbNodeId('demo', 'web')}`);
    expect(edges).toContain(`${lbNodeId('demo', 'web')}->${vmNodeId('demo', 'web1')}`);
    expect(edges).toContain(`${lbNodeId('demo', 'web')}->${vmNodeId('demo', 'web2')}`);
  });

  it('draws a private load balancer from the VPC router', () => {
    const edges = edgesOf(mapOf([lb({ exposure: 'vpc' })]));
    expect(edges).toContain(`${VPC_ROUTER_NODE_ID}->${lbNodeId('demo', 'web')}`);
    expect(edges).not.toContain(`internet->${lbNodeId('demo', 'web')}`);
  });

  it('draws a gateway load balancer from its gateway, and a public one in a gateway from the internet', () => {
    const gw = { namespace: 'demo', name: 'gw1', state: 'ok' as const, networkKeys: ['cudn/lan'], uplinkNetworkKey: '', floatingIp: '', parCidr: '' };
    const withGateway = { ...mapOf([lb({ exposure: 'segment', gateway: 'gw1' })]), gateways: [gw] };
    const edges = edgesOf(withGateway);
    expect(edges).toContain(`${gatewayNodeId('demo', 'gw1')}->${lbNodeId('demo', 'web')}`);
    expect(edges).not.toContain(`${VPC_ROUTER_NODE_ID}->${lbNodeId('demo', 'web')}`);
    const ids = computeTieredPathNodeIds(lbNodeId('demo', 'web'), buildModel(withGateway));
    expect(ids).toEqual(expect.arrayContaining([gatewayNodeId('demo', 'gw1')]));

    const pub = { ...mapOf([lb({ exposure: 'public', gateway: 'gw1' })]), gateways: [gw] };
    expect(edgesOf(pub)).toContain(`internet->${lbNodeId('demo', 'web')}`);
  });

  it('highlights who connects and the member VMs when a load balancer is chosen', () => {
    const model = buildModel(mapOf([lb()]));
    const ids = computeTieredPathNodeIds(lbNodeId('demo', 'web'), model);
    expect(ids).toEqual(expect.arrayContaining(['internet', vmNodeId('demo', 'web1'), vmNodeId('demo', 'web2')]));
  });

  it('keeps a failing load balancer and its VMs when focusing on problems', () => {
    const ids = problemNodeIds(buildModel(mapOf([lb()])));
    expect(ids.has(lbNodeId('demo', 'web'))).toBe(true);
    expect(ids.has(vmNodeId('demo', 'web1'))).toBe(true);
    expect(problemNodeIds(buildModel(mapOf([lb({ state: 'ok' })]))).has(lbNodeId('demo', 'web'))).toBe(false);
  });
});
