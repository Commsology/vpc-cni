import { toNetworkGateway } from '../networkGatewayAdapter';

// The BFF returns raw VPCNetworkGateway custom resources (metadata/spec/status),
// not the flat NetworkGateway model — the adapter bridges the two. Regression
// for the gateway list rendering empty names/phases (2026-07-17).
const rawGateway = {
  apiVersion: 'vpc.rovs.ibm.com/v1alpha1',
  kind: 'VPCNetworkGateway',
  metadata: {
    name: 'e2e-t3-gw',
    namespace: 'e2e-t3',
    creationTimestamp: '2026-07-17T07:00:00Z',
  },
  spec: {
    uplink: {
      network: 'e2e-t3-localnet',
      securityGroupIDs: ['r010-sg'],
      publicAddressRange: { enabled: true, prefixLength: 32 },
    },
    networks: [{ name: 'e2e-t3-l2', kind: 'ClusterUserDefinedNetwork', address: '10.223.0.1/24' }],
    nat: { snat: [{ source: '10.223.0.0/24' }], dnat: [{ externalPort: 443, internalAddress: '10.223.0.10', internalPort: 443, protocol: 'tcp' }] },
  },
  status: {
    phase: 'Ready',
    uplinkVNIID: 'vni-1',
    uplinkIP: '10.51.51.5',
    uplinkMAC: '02:00:02:cc:12:ea',
    publicAddressRangeCIDR: '198.51.100.15/32',
    podName: 'vng-e2e-t3-gw',
    podReady: true,
  },
};

describe('toNetworkGateway', () => {
  it('flattens a raw VPCNetworkGateway CR into the console model', () => {
    const gw = toNetworkGateway(rawGateway);
    expect(gw.name).toBe('e2e-t3-gw');
    expect(gw.namespace).toBe('e2e-t3');
    expect(gw.phase).toBe('Ready');
    expect(gw.mode).toBe('Gateway'); // uplink present
    expect(gw.uplink?.network).toBe('e2e-t3-localnet');
    expect(gw.networks).toHaveLength(1);
    expect(gw.networks[0].address).toBe('10.223.0.1/24');
    expect(gw.nat?.dnat).toHaveLength(1);
    expect(gw.uplinkIP).toBe('10.51.51.5');
    expect(gw.publicAddressRangeCIDR).toBe('198.51.100.15/32');
    expect(gw.podReady).toBe(true);
    expect(gw.creationTimestamp).toBe('2026-07-17T07:00:00Z');
  });

  it('derives Router mode when there is no uplink', () => {
    const gw = toNetworkGateway({
      metadata: { name: 'r1', namespace: 'ns1' },
      spec: { networks: [{ name: 'a', kind: 'ClusterUserDefinedNetwork', address: '10.1.0.1/24' }] },
      status: {},
    });
    expect(gw.mode).toBe('Router');
    expect(gw.uplink).toBeUndefined();
  });

  it('passes through an already-flat object unchanged', () => {
    const flat = { name: 'x', namespace: 'y', phase: 'Ready', mode: 'Router', networks: [] };
    expect(toNetworkGateway(flat)).toEqual(flat);
  });

  it('carries DNS, drain, conditions and each segment server status', () => {
    const gw = toNetworkGateway({
      metadata: { name: 'g', namespace: 'n' },
      spec: { networks: [], dns: { enabled: true, domain: 'vms.internal' } },
      status: {
        drainUntil: '2026-10-19T20:00:00Z',
        conditions: [{ type: 'DNSConfigRejected', status: 'True', message: 'net2: x' }],
        networks: [{ name: 'a', address: '10.1.0.1/24', connected: true, dnsmasq: { running: true, restarts: 1, leases: 4, dns: true } }],
      },
    });
    expect(gw.dns?.enabled).toBe(true);
    expect(gw.dns?.domain).toBe('vms.internal');
    expect(gw.drainUntil).toBe('2026-10-19T20:00:00Z');
    expect(gw.conditions?.[0].type).toBe('DNSConfigRejected');
    expect(gw.networkStatuses?.[0].dnsmasq?.leases).toBe(4);
  });
});

describe('toNetworkGateway high availability', () => {
  it('carries spec.highAvailability as a flag and status.highAvailability as is', () => {
    const ha = { activeMember: 0, standbyReady: true, members: [{ index: 0, nodeName: 'w1', role: 'Active', ready: true }] };
    const gw = toNetworkGateway({
      metadata: { name: 'g', namespace: 'n' },
      spec: { highAvailability: { mode: 'ActiveStandby' } },
      status: { highAvailability: ha },
    });
    expect(gw.highAvailabilityEnabled).toBe(true);
    expect(gw.highAvailability).toEqual(ha);
  });

  it('marks a gateway without spec.highAvailability as not HA', () => {
    const gw = toNetworkGateway({ metadata: { name: 'g' }, spec: {}, status: {} });
    expect(gw.highAvailabilityEnabled).toBe(false);
    expect(gw.highAvailability).toBeUndefined();
  });
});
