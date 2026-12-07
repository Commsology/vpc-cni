import { NetworkGateway } from './types';

/* eslint-disable @typescript-eslint/no-explicit-any */

// The BFF's network-gateway endpoints return raw VPCNetworkGateway custom
// resources (metadata/spec/status), while the console pages consume the flat
// NetworkGateway model. This adapter bridges the two and derives `mode` from
// uplink presence. Objects that already look flat pass through untouched.
export function toNetworkGateway(raw: any): NetworkGateway {
  if (!raw || typeof raw !== 'object') {
    return raw as NetworkGateway;
  }
  if (!raw.metadata && typeof raw.name === 'string') {
    return raw as NetworkGateway; // already the flat model
  }
  const meta = raw.metadata ?? {};
  const spec = raw.spec ?? {};
  const status = raw.status ?? {};
  return {
    name: meta.name ?? '',
    namespace: meta.namespace ?? '',
    phase: status.phase ?? '',
    mode: spec.uplink ? 'Gateway' : 'Router',

    uplink: spec.uplink,
    networks: spec.networks ?? [],
    dhcp: spec.dhcp,
    dns: spec.dns,
    firewall: spec.firewall,
    nat: spec.nat,
    metrics: spec.metrics,

    uplinkVNIID: status.uplinkVNIID,
    uplinkMAC: status.uplinkMAC,
    uplinkIP: status.uplinkIP,
    floatingIPID: status.floatingIPID,
    floatingIP: status.floatingIP,
    vpcRouteIDs: status.vpcRouteIDs,
    publicAddressRangeID: status.publicAddressRangeID,
    publicAddressRangeCIDR: status.publicAddressRangeCIDR,
    podName: status.podName,
    podIP: status.podIP,
    podReady: status.podReady,
    networkStatuses: status.networks,
    drainUntil: status.drainUntil,
    conditions: status.conditions,
    highAvailabilityEnabled: !!spec.highAvailability,
    highAvailability: status.highAvailability,

    creationTimestamp: meta.creationTimestamp,
  };
}
