import { resolveVMNetworkAttachment, topologyForVMNetwork } from '../resolve';
import {
  resolveStatusHealth,
  resolveNetworkHealth,
  resolveGatewayHealth,
  resolveVMHealth,
} from '../resolve';
import { terminology } from '../terminology';

describe('resolveVMNetworkAttachment', () => {
  it('is N/A with a reason for LocalNet (no per-VM attach)', () => {
    const h = resolveVMNetworkAttachment({ attached: undefined }, 'LocalNet');
    expect(h.state).toBe('na');
    expect(h.reason).toMatch(/shared VLAN/i);
  });

  it('is N/A for Layer2 too', () => {
    expect(resolveVMNetworkAttachment({}, 'Layer2').state).toBe('na');
  });

  it('is ready when attached is true', () => {
    const h = resolveVMNetworkAttachment({ attached: true }, 'Overlay');
    expect(h.state).toBe('ready');
    expect(h.summary).toBe('Attached');
  });

  it('is working (attaching) when a non-LocalNet interface is not yet attached', () => {
    // The operator omits `attached` entirely when false, so real data arrives
    // as `undefined`, not `false` — this case documents that `false` is
    // handled identically to `undefined` (see the LocalNet case above).
    const h = resolveVMNetworkAttachment({ attached: false }, 'Overlay');
    expect(h.state).toBe('working');
    expect(h.reason).toBeTruthy();
  });
});

describe('topologyForVMNetwork', () => {
  it('resolves a custom-named row via cudnRef to the CUDN topology', () => {
    const topologyByCudn = new Map([['localnet-1', 'LocalNet']]);
    const specNetworks = [{ name: 'net0', cudnRef: 'localnet-1' }];
    expect(topologyForVMNetwork('net0', specNetworks, topologyByCudn)).toBe('LocalNet');
  });

  it('falls back to the row name when it equals the CUDN name', () => {
    const topologyByCudn = new Map([['localnet-1', 'LocalNet']]);
    const specNetworks = [{ name: 'localnet-1', cudnRef: 'localnet-1' }];
    expect(topologyForVMNetwork('localnet-1', specNetworks, topologyByCudn)).toBe('LocalNet');
  });

  it('returns an empty string for an unknown row', () => {
    const topologyByCudn = new Map([['localnet-1', 'LocalNet']]);
    expect(topologyForVMNetwork('unknown', [], topologyByCudn)).toBe('');
  });
});

describe('resolveStatusHealth', () => {
  it('maps healthy strings to ready', () => {
    for (const s of ['available', 'Active', 'running', 'ready', 'synced', 'connected']) {
      expect(resolveStatusHealth(s).state).toBe('ready');
    }
  });
  it('maps in-progress and transient strings to working', () => {
    for (const s of ['pending', 'provisioning', 'updating', 'syncing', 'deleting', 'terminating']) {
      expect(resolveStatusHealth(s).state).toBe('working');
    }
  });
  it('maps stable/attached/associated to ready', () => {
    expect(resolveStatusHealth('stable').state).toBe('ready');
    expect(resolveStatusHealth('attached').state).toBe('ready');
    expect(resolveStatusHealth('associated').state).toBe('ready');
  });
  it('maps associating/disassociating to working', () => {
    expect(resolveStatusHealth('associating').state).toBe('working');
    expect(resolveStatusHealth('disassociating').state).toBe('working');
  });
  it('maps failure strings to attention with a reason', () => {
    const h = resolveStatusHealth('failed');
    expect(h.state).toBe('attention');
    expect(h.reason).toBeTruthy();
  });
  it('falls back to a neutral na badge showing the humanized status', () => {
    expect(resolveStatusHealth('suspended')).toEqual({ state: 'na', summary: 'Suspended' });
    expect(resolveStatusHealth('')).toEqual({ state: 'na', summary: 'Unknown' });
    expect(resolveStatusHealth(undefined)).toEqual({ state: 'na', summary: 'Unknown' });
  });
});

describe('resolveNetworkHealth', () => {
  it('labels a network this tool does not manage as na, never flagged', () => {
    expect(
      resolveNetworkHealth({ topology: 'LocalNet', management: 'not-managed', readiness: undefined }),
    ).toEqual({
      state: 'na',
      summary: 'Not managed',
      reason: "This tool did not set up this network's VPC side.",
    });
  });

  it('still flags a managed LocalNet in error as attention', () => {
    const h = resolveNetworkHealth({
      topology: 'LocalNet',
      management: 'managed',
      readiness: { state: 'error', components: [{ ready: false, message: 'boom' }] },
    });
    expect(h.state).toBe('attention');
    expect(h.reason).toBe('boom');
  });

  it('is ready for Layer2 (no readiness to check)', () => {
    expect(resolveNetworkHealth({ topology: 'Layer2' }).state).toBe('ready');
  });
  it('maps LocalNet readiness state', () => {
    expect(resolveNetworkHealth({ topology: 'LocalNet', readiness: { state: 'ready', ready: true, components: [] } }).state).toBe('ready');
    expect(resolveNetworkHealth({ topology: 'LocalNet', readiness: { state: 'provisioning', ready: false, components: [] } }).state).toBe('working');
  });
  it('surfaces the failing component message on error', () => {
    const h = resolveNetworkHealth({ topology: 'LocalNet', readiness: { state: 'error', ready: false, components: [{ ready: false, message: 'CIDR conflict', type: 'subnet' }] } });
    expect(h.state).toBe('attention');
    expect(h.reason).toBe('CIDR conflict');
  });
});

describe('resolveGatewayHealth', () => {
  it('uses phase, but flags a not-ready pod as working', () => {
    expect(resolveGatewayHealth({ phase: 'Ready', podReady: true }).state).toBe('ready');
    expect(resolveGatewayHealth({ phase: 'Ready', podReady: false }).state).toBe('working');
    expect(resolveGatewayHealth({ phase: 'Failed', podReady: false }).state).toBe('attention');
  });
});

describe('resolveGatewayHealth — DHCP and DNS', () => {
  const up = { phase: 'Ready', podReady: true };
  const seg = (name: string, running: boolean) => ({ name, address: '10.1.0.1/24', connected: true, dnsmasq: { running } });

  it('is ready while every segment server runs', () => {
    expect(resolveGatewayHealth({ ...up, networkStatuses: [seg('a', true)] }).state).toBe('ready');
  });

  it('needs attention when a segment server is down, naming the segment', () => {
    const h = resolveGatewayHealth({ ...up, networkStatuses: [seg('a', true), seg('b', false)] });
    expect(h.state).toBe('attention');
    expect(h.summary).toMatch(/down/i);
    expect(h.reason).toContain('b');
    expect(h.reason).not.toContain('a,');
  });

  it('ignores segments the router could not report on', () => {
    const noReport = { name: 'a', address: '10.1.0.1/24', connected: true };
    expect(resolveGatewayHealth({ ...up, networkStatuses: [noReport] }).state).toBe('ready');
  });

  it('needs attention when a config was rejected, with the router message', () => {
    const h = resolveGatewayHealth({
      ...up,
      conditions: [{ type: 'DNSConfigRejected', status: 'True', message: 'net2: line not allowed' }],
    });
    expect(h.state).toBe('attention');
    expect(h.summary).toMatch(/rejected/i);
    expect(h.reason).toContain('line not allowed');
  });

  it('needs attention when a VM binding was refused', () => {
    const h = resolveGatewayHealth({
      ...up,
      conditions: [{ type: 'BindingRejected', status: 'True', message: 'VM vm-x: address is the router address' }],
    });
    expect(h.state).toBe('attention');
    expect(h.reason).toContain('vm-x');
  });

  it('ignores a rejection condition that is not True', () => {
    expect(
      resolveGatewayHealth({ ...up, conditions: [{ type: 'DNSConfigRejected', status: 'False' }] }).state,
    ).toBe('ready');
  });

  it('keeps a not-ready pod as working even when a server is reported down', () => {
    const h = resolveGatewayHealth({ phase: 'Ready', podReady: false, networkStatuses: [seg('a', false)] });
    expect(h.state).toBe('working');
  });
});

describe('resolveVMHealth', () => {
  it('maps phase, with the Ready-condition message as the failure reason', () => {
    expect(resolveVMHealth({ status: { phase: 'Ready' } }).state).toBe('ready');
    expect(resolveVMHealth({ status: { phase: 'Provisioning' } }).state).toBe('working');
    const h = resolveVMHealth({ status: { phase: 'Failed', conditions: [{ type: 'Ready', message: 'NAD missing' }] } });
    expect(h.state).toBe('attention');
    expect(h.reason).toBe('NAD missing');
  });
});

describe('terminology', () => {
  it('has user-facing copy for the terms surfaced this session', () => {
    for (const key of ['attached', 'cidr', 'tier', 'floatingIp', 'vni']) {
      expect(terminology[key].label).toBeTruthy();
      expect(terminology[key].help.length).toBeGreaterThan(10);
    }
  });
});
