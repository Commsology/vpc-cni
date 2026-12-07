import type { TopologyMap, VMPath } from '../../src/api/topologyPath';

export const mockTopologyMap: TopologyMap = {
  networks: [
    {
      key: 'cudn/prod-localnet',
      name: 'prod-localnet',
      namespace: '',
      kind: 'ClusterUserDefinedNetwork',
      topology: 'Localnet',
      management: 'managed',
      state: 'ok',
      subnetId: 'subnet-001',
      cidr: '10.240.0.0/24',
    },
  ],
  vms: [
    {
      namespace: 'demo',
      name: 'vm-web-01',
      state: 'ok',
      running: true,
      interfaces: [{ name: 'net0', networkKey: 'cudn/prod-localnet', ip: '10.240.0.10', mac: '02:00:00:00:00:01' }],
    },
  ],
  gateways: [],
  subnets: [
    { id: 'subnet-001', name: 'prod-subnet-1', cidr: '10.240.0.0/24', publicGatewayName: 'prod-pgw', networkAclName: 'prod-acl' },
  ],
  internet: { floatingIps: [], pars: [] },
};

export const mockVMPath: VMPath = {
  namespace: 'demo',
  name: 'vm-web-01',
  state: 'ok',
  summary: 'net0: reaches the internet through public gateway prod-pgw; no inbound path.',
  interfaces: [
    {
      interface: 'net0',
      networkKey: 'cudn/prod-localnet',
      networkName: 'prod-localnet',
      networkKind: 'ClusterUserDefinedNetwork',
      management: 'managed',
      outbound: [
        { kind: 'vm', name: 'vm-web-01', state: 'ok', reason: 'running with 10.240.0.10', link: '' },
        { kind: 'exit', name: 'prod-pgw', state: 'ok', reason: 'out through public gateway prod-pgw', link: '' },
      ],
      inbound: [{ kind: 'internet', name: 'Internet', state: 'none', reason: 'no inbound path', link: '' }],
      inboundEntries: [],
      state: 'ok',
    },
  ],
};
