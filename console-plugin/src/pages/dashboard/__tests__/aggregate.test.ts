import { resolveNetworkHealth } from '../../../health/resolve';
import { buildDashboardModel, DashboardResource } from '../aggregate';

const r = (over: Partial<DashboardResource>): DashboardResource => ({
  id: 'x', kind: 'Network', name: 'n', area: 'Networks',
  href: '/h', health: { state: 'ready', summary: 'Ready' }, ...over,
});

describe('buildDashboardModel', () => {
  it('feed excludes healthy and na resources', () => {
    const m = buildDashboardModel([
      r({ id: 'a', health: { state: 'ready', summary: 'Ready' } }),
      r({ id: 'b', health: { state: 'na', summary: 'Unknown' } }),
    ], [{ name: 'Networks', href: '/vpc-networking/networks' }]);
    expect(m.feed).toHaveLength(0);
  });

  it('feed includes attention, warning, working, most-severe first', () => {
    const m = buildDashboardModel([
      r({ id: 'w', health: { state: 'working', summary: 'Provisioning' } }),
      r({ id: 'a', health: { state: 'attention', summary: 'Failed' } }),
      r({ id: 'g', health: { state: 'warning', summary: 'Degraded' } }),
    ], [{ name: 'Networks', href: '/vpc-networking/networks' }]);
    expect(m.feed.map((f) => f.id)).toEqual(['a', 'g', 'w']);
  });

  it('rollups count per area and include zero-total areas', () => {
    const m = buildDashboardModel([
      r({ id: 'a', area: 'Networks', health: { state: 'ready', summary: 'Ready' } }),
      r({ id: 'b', area: 'Networks', health: { state: 'attention', summary: 'Failed' } }),
    ], [
      { name: 'Networks', href: '/vpc-networking/networks' },
      { name: 'Floating IPs', href: '/vpc-networking/floating-ips' },
    ]);
    const nets = m.rollups.find((x) => x.area === 'Networks')!;
    expect(nets.total).toBe(2);
    expect(nets.counts.ready).toBe(1);
    expect(nets.counts.attention).toBe(1);
    const fips = m.rollups.find((x) => x.area === 'Floating IPs')!;
    expect(fips.total).toBe(0);
  });

  it('rollup href is the explicitly-provided area href, not derived from a resource href', () => {
    const m = buildDashboardModel([
      // Floating IP resources carry a list href, not a detail href — proves
      // the rollup href is NOT stripped from a resource href (that would
      // yield '/vpc-networking' instead of the list page).
      r({ id: 'f', area: 'Floating IPs', href: '/vpc-networking/floating-ips', health: { state: 'attention', summary: 'Failed' } }),
    ], [
      { name: 'Networks', href: '/vpc-networking/networks' },
      { name: 'Floating IPs', href: '/vpc-networking/floating-ips' },
    ]);
    const fips = m.rollups.find((x) => x.area === 'Floating IPs')!;
    expect(fips.href).toBe('/vpc-networking/floating-ips');
  });

  it('feed excludes a network this tool does not manage', () => {
    const health = resolveNetworkHealth({ topology: 'LocalNet', management: 'not-managed' });
    const m = buildDashboardModel([r({ id: 'nm', health })], [{ name: 'Networks', href: '/vpc-networking/networks' }]);
    expect(m.feed).toHaveLength(0);
  });
});
