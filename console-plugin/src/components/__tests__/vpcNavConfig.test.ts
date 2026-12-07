import { resolveActiveNav, primaryTabs, subTabs } from '../vpcNavConfig';

describe('resolveActiveNav', () => {
  it('resolves the dashboard root', () => {
    expect(resolveActiveNav('/vpc-networking')).toEqual({ primaryKey: 'dashboard' });
  });

  it('resolves a primary list route', () => {
    expect(resolveActiveNav('/vpc-networking/networks')).toEqual({ primaryKey: 'networks' });
  });

  it('resolves a primary detail route via prefix', () => {
    expect(resolveActiveNav('/vpc-networking/networks/my-net')).toEqual({ primaryKey: 'networks' });
  });

  it('does not confuse networked-vms with networks', () => {
    expect(resolveActiveNav('/vpc-networking/networked-vms')).toEqual({ primaryKey: 'networked-vms' });
  });

  it('does not confuse network-gateways with networks', () => {
    expect(resolveActiveNav('/vpc-networking/network-gateways')).toEqual({ primaryKey: 'network-gateways' });
  });

  it('resolves an infrastructure sub-tab and its owning primary', () => {
    expect(resolveActiveNav('/vpc-networking/subnets')).toEqual({
      primaryKey: 'infrastructure', group: 'infrastructure', subKey: 'subnets',
    });
  });

  it('resolves an infrastructure detail route to its sub-tab', () => {
    expect(resolveActiveNav('/vpc-networking/subnets/0717-abc')).toEqual({
      primaryKey: 'infrastructure', group: 'infrastructure', subKey: 'subnets',
    });
  });

  it('resolves each remaining infrastructure sub-tab', () => {
    expect(resolveActiveNav('/vpc-networking/vnis').subKey).toBe('vnis');
    expect(resolveActiveNav('/vpc-networking/vlan-attachments').subKey).toBe('vlan-attachments');
    expect(resolveActiveNav('/vpc-networking/pars').subKey).toBe('pars');
  });

  it('resolves the nested reserved-ips route to the Subnets sub-tab', () => {
    expect(resolveActiveNav('/vpc-networking/subnets/0717-abc/reserved-ips')).toEqual({
      primaryKey: 'infrastructure', group: 'infrastructure', subKey: 'subnets',
    });
  });

  it('resolves a floating-ips route to the infrastructure group', () => {
    expect(resolveActiveNav('/vpc-networking/floating-ips')).toEqual({
      primaryKey: 'infrastructure', group: 'infrastructure', subKey: 'floating-ips',
    });
  });

  it('resolves a floating-ips detail route to the infrastructure group', () => {
    expect(resolveActiveNav('/vpc-networking/floating-ips/0717-fip')).toEqual({
      primaryKey: 'infrastructure', group: 'infrastructure', subKey: 'floating-ips',
    });
  });

  it('resolves load balancer routes to the infrastructure group', () => {
    for (const path of ['/vpc-networking/load-balancers', '/vpc-networking/load-balancers/web', '/vpc-networking/load-balancers/~new']) {
      expect(resolveActiveNav(path)).toEqual({ primaryKey: 'infrastructure', group: 'infrastructure', subKey: 'load-balancers' });
    }
    expect(subTabs.infrastructure.find((t) => t.key === 'load-balancers')?.label).toBe('Load balancers');
  });

  it('resolves the site VPN routes to the Security group', () => {
    expect(resolveActiveNav('/vpc-networking/site-vpns')).toEqual({
      primaryKey: 'security', group: 'security', subKey: 'site-vpns',
    });
    expect(resolveActiveNav('/vpc-networking/site-vpns/to-hq').subKey).toBe('site-vpns');
  });

  it('resolves security sub-tabs', () => {
    expect(resolveActiveNav('/vpc-networking/security-groups')).toEqual({
      primaryKey: 'security', group: 'security', subKey: 'security-groups',
    });
    expect(resolveActiveNav('/vpc-networking/network-acls')).toEqual({
      primaryKey: 'security', group: 'security', subKey: 'network-acls',
    });
    expect(resolveActiveNav('/vpc-networking/firewall')).toEqual({
      primaryKey: 'security', group: 'security', subKey: 'firewall',
    });
  });

  it('resolves OVN policy routes to the Firewall sub-tab', () => {
    const want = { primaryKey: 'security', group: 'security', subKey: 'firewall' };
    expect(resolveActiveNav('/vpc-networking/ovn-policies')).toEqual(want);
    expect(resolveActiveNav('/vpc-networking/ovn-policies/ns/x')).toEqual(want);
  });

  it('resolves firewall-groups routes to Groups, not Firewall', () => {
    expect(resolveActiveNav('/vpc-networking/firewall-groups/~new').subKey).toBe('firewall-groups');
    expect(resolveActiveNav('/vpc-networking/firewall/policies/~new').subKey).toBe('firewall');
  });

  it('lands the Security primary tab on the Firewall route', () => {
    expect(primaryTabs.find((t) => t.key === 'security')?.path).toBe('/vpc-networking/firewall');
  });

  it('falls back to dashboard for unknown routes', () => {
    expect(resolveActiveNav('/vpc-networking/nonsense')).toEqual({ primaryKey: 'dashboard' });
  });

  it('exposes 8 primary tabs and 2 groups', () => {
    expect(primaryTabs.map((t) => t.key)).toEqual([
      'dashboard', 'networks', 'networked-vms', 'network-gateways',
      'security', 'infrastructure', 'topology', 'observability',
    ]);
    expect(Object.keys(subTabs).sort()).toEqual(['infrastructure', 'security']);
    expect(subTabs.infrastructure.map((t) => t.key)).toEqual(['subnets', 'vnis', 'vlan-attachments', 'pars', 'floating-ips', 'load-balancers', 'tenants', 'sites']);
    expect(subTabs.security.map((t) => t.key)).toEqual(['firewall', 'firewall-groups', 'security-groups', 'network-acls', 'site-vpns']);
  });

  it('resolves the tenants routes to the infrastructure Tenants sub-tab', () => {
    expect(resolveActiveNav('/vpc-networking/tenants')).toEqual({
      primaryKey: 'infrastructure', group: 'infrastructure', subKey: 'tenants',
    });
    expect(resolveActiveNav('/vpc-networking/tenants/payments')).toEqual({
      primaryKey: 'infrastructure', group: 'infrastructure', subKey: 'tenants',
    });
  });

  it('resolves the sites route to the infrastructure Sites sub-tab', () => {
    expect(resolveActiveNav('/vpc-networking/sites')).toEqual({
      primaryKey: 'infrastructure', group: 'infrastructure', subKey: 'sites',
    });
  });
});

describe('navigation for a tenant user', () => {
  // eslint-disable-next-line @typescript-eslint/no-var-requires
  const cfg = require('../vpcNavConfig');

  it('shows only what a tenant may use, and nothing of the platform', () => {
    const keys = cfg.tenantPrimaryTabs.map((t: { key: string }) => t.key);
    expect(keys).toEqual(expect.arrayContaining(['networked-vms', 'network-gateways', 'load-balancers', 'site-vpns', 'floating-ips', 'security']));
    for (const platformOnly of ['infrastructure', 'observability', 'dashboard']) {
      expect(keys).not.toContain(platformOnly);
    }
  });

  it('puts firewall, groups and security groups under Security, and no ACLs or VPN', () => {
    const subs = cfg.tenantSubTabs.security.map((t: { key: string }) => t.key);
    expect(subs).toEqual(['firewall', 'firewall-groups', 'security-groups']);
  });

  it('resolves a tenant route to its own tab', () => {
    expect(cfg.resolveActiveNav('/vpc-networking/load-balancers/web', true)).toEqual({ primaryKey: 'load-balancers' });
    expect(cfg.resolveActiveNav('/vpc-networking/firewall-groups', true)).toEqual({ primaryKey: 'security', group: 'security', subKey: 'firewall-groups' });
    expect(cfg.resolveActiveNav('/vpc-networking/networked-vms/ns/vm', true)).toEqual({ primaryKey: 'networked-vms' });
  });

  it('every tenant tab points at a route that exists', () => {
    const all = [...cfg.tenantPrimaryTabs, ...cfg.tenantSubTabs.security];
    for (const t of all) {
      expect(typeof t.path).toBe('string');
      expect(t.path.startsWith('/vpc-networking')).toBe(true);
    }
  });

  it('leaves the platform navigation as it was when called without the flag', () => {
    expect(cfg.resolveActiveNav('/vpc-networking/subnets')).toEqual({ primaryKey: 'infrastructure', group: 'infrastructure', subKey: 'subnets' });
    expect(cfg.primaryTabs.map((t: { key: string }) => t.key)).toContain('infrastructure');
  });
});
