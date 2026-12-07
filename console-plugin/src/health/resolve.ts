import { NetworkManagement } from '../api/types';
import { HealthStatus } from './types';

// resolveVMNetworkAttachment returns the health of a VM's per-network attachment
// for the Networked VM detail "Networks" table. LocalNet/Layer2 networks reach
// the network via the shared VLAN (no per-VM VPC attach), so attachment is N/A.
export function resolveVMNetworkAttachment(
  net: { attached?: boolean },
  topology: string,
): HealthStatus {
  if (topology === 'LocalNet' || topology === 'Layer2') {
    return {
      state: 'na',
      summary: 'Not applicable',
      reason: 'This network connects via the shared VLAN, not a per-VM attach.',
    };
  }
  if (net.attached === true) {
    return { state: 'ready', summary: 'Attached' };
  }
  return {
    state: 'working',
    summary: 'Attaching…',
    reason: 'The VM interface is still being bound in the VPC.',
  };
}

// topologyForVMNetwork resolves the topology of a VM status-network row. The row
// carries the user-chosen logical name (e.g. "net0"); map it to its CUDN via
// spec.networks[].cudnRef, then look up that CUDN's topology. Falls back to the
// row name (covers the case where the logical name equals the CUDN name).
export function topologyForVMNetwork(
  rowName: string,
  specNetworks: Array<{ name?: string; cudnRef?: string }> | undefined,
  topologyByCudn: Map<string, string>,
): string {
  const cudnRef = (specNetworks || []).find((n) => n.name === rowName)?.cudnRef;
  return topologyByCudn.get(cudnRef ?? rowName) ?? '';
}

const READY_STATUSES = new Set(['available', 'active', 'running', 'ready', 'synced', 'connected', 'bound', 'stable', 'attached', 'associated']);
const WORKING_STATUSES = new Set(['pending', 'provisioning', 'updating', 'syncing', 'creating', 'deleting', 'terminating', 'associating', 'disassociating']);
const ATTENTION_STATUSES = new Set(['failed', 'error', 'disconnected', 'degraded']);

function humanize(status: string): string {
  return status ? status.charAt(0).toUpperCase() + status.slice(1) : 'Unknown';
}

// resolveStatusHealth maps a simple status string (as used by the backing
// resources and raw phase fields) to a HealthStatus. Unknown/neutral states
// (e.g. "suspended") render as a grey badge showing the status word.
export function resolveStatusHealth(status?: string): HealthStatus {
  const s = (status || '').toLowerCase().trim();
  const summary = humanize(s);
  if (READY_STATUSES.has(s)) return { state: 'ready', summary };
  if (WORKING_STATUSES.has(s)) return { state: 'working', summary };
  if (ATTENTION_STATUSES.has(s)) {
    return { state: 'attention', summary, reason: 'This resource reported a problem.' };
  }
  return { state: 'na', summary: s ? summary : 'Unknown' };
}

// resolveNetworkHealth maps a network (CUDN/UDN) to health. A network this tool
// does not manage is 'na' and never flagged. Layer2 has no VPC
// backing to verify → always ready. LocalNet uses the readiness state, and on
// error surfaces the failing component's message.
export function resolveNetworkHealth(network: {
  topology?: string;
  management?: NetworkManagement;
  readiness?: {
    ready?: boolean;
    state?: string;
    components?: Array<{ ready?: boolean; message?: string; type?: string }>;
  };
}): HealthStatus {
  if (network.management === 'not-managed') {
    return {
      state: 'na',
      summary: 'Not managed',
      reason: "This tool did not set up this network's VPC side.",
    };
  }
  if (network.topology === 'Layer2' || !network.readiness) {
    return { state: 'ready', summary: 'Ready' };
  }
  const state = network.readiness.state ?? (network.readiness.ready ? 'ready' : 'provisioning');
  if (state === 'ready') return { state: 'ready', summary: 'Ready' };
  if (state === 'error') {
    const failed = (network.readiness.components || []).find((c) => !c.ready && c.message);
    return {
      state: 'attention',
      summary: 'Needs attention',
      reason: failed?.message || 'A network component failed.',
      nextAction: 'Review the component details on the network page.',
    };
  }
  return { state: 'working', summary: 'Provisioning' };
}

// resolveGatewayHealth maps a gateway's phase, flagging a healthy phase with a
// not-ready pod as still "working". A ready gateway needs attention when a
// segment's DHCP/DNS server is down, or when the router refused a DNS/DHCP
// config or an operator-built VM binding: the gateway keeps running on its
// previous settings, so these would otherwise go unseen.
export function resolveGatewayHealth(gw: {
  phase?: string;
  podReady?: boolean;
  networkStatuses?: Array<{ name: string; dnsmasq?: { running: boolean } }>;
  conditions?: Array<{ type: string; status: string; message?: string }>;
}): HealthStatus {
  const base = resolveStatusHealth(gw.phase);
  if (base.state === 'ready' && gw.podReady === false) {
    return { state: 'working', summary: 'Starting…', reason: 'The gateway pod is not ready yet.' };
  }
  if (base.state !== 'ready') {
    return base;
  }

  const down = (gw.networkStatuses || []).filter((n) => n.dnsmasq && n.dnsmasq.running === false).map((n) => n.name);
  if (down.length > 0) {
    return {
      state: 'attention',
      summary: 'DHCP/DNS down',
      reason: `The DHCP or DNS server is not running on: ${down.join(', ')}.`,
      nextAction: 'The router restarts it by itself. If it stays down, check the router pod log.',
    };
  }
  const cond = (type: string) => (gw.conditions || []).find((c) => c.type === type && c.status === 'True');
  const rejected = cond('DNSConfigRejected');
  if (rejected) {
    return {
      state: 'attention',
      summary: 'Config rejected',
      reason: rejected.message || 'The router refused the DHCP or DNS settings.',
      nextAction: 'Fix the DHCP or DNS settings. The gateway keeps running on its previous settings.',
    };
  }
  const binding = cond('BindingRejected');
  if (binding) {
    return {
      state: 'attention',
      summary: 'VM binding refused',
      reason: binding.message || 'A VM address could not be bound.',
      nextAction: 'Check the VM named here; the other VMs are not affected.',
    };
  }
  return base;
}

// resolveVMHealth maps a VPCVirtualMachine's phase, using the Ready condition
// message as the reason when it failed.
export function resolveVMHealth(vm: {
  status?: { phase?: string; conditions?: Array<{ type?: string; message?: string }> };
}): HealthStatus {
  const phase = vm.status?.phase;
  if (phase === 'Failed') {
    const msg = (vm.status?.conditions || []).find((c) => c.type === 'Ready')?.message;
    return {
      state: 'attention',
      summary: 'Failed',
      reason: msg || 'The VM failed to provision.',
      nextAction: 'Check the network and namespace, then Recreate.',
    };
  }
  return resolveStatusHealth(phase);
}
