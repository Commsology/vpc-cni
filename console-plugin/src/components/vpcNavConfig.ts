export interface NavTab {
  key: string;
  label: string;
  path: string;
}

export interface ActiveNav {
  primaryKey: string;
  group?: string;
  subKey?: string;
}

// Primary tab bar, left to right. `security` and `infrastructure` are group
// tabs — clicking them lands on their first sub-tab's route.
export const primaryTabs: NavTab[] = [
  { key: 'dashboard', label: 'Dashboard', path: '/vpc-networking' },
  { key: 'networks', label: 'Networks', path: '/vpc-networking/networks' },
  { key: 'networked-vms', label: 'Networked VMs', path: '/vpc-networking/networked-vms' },
  { key: 'network-gateways', label: 'Network Gateways', path: '/vpc-networking/network-gateways' },
  { key: 'security', label: 'Security', path: '/vpc-networking/firewall' },
  { key: 'infrastructure', label: 'Infrastructure', path: '/vpc-networking/subnets' },
  { key: 'topology', label: 'Topology', path: '/vpc-networking/topology' },
  { key: 'observability', label: 'Observe', path: '/vpc-networking/observability' },
];

// Second-row sub-tabs, keyed by owning primary tab key.
export const subTabs: Record<string, NavTab[]> = {
  security: [
    { key: 'firewall', label: 'Firewall', path: '/vpc-networking/firewall' },
    { key: 'firewall-groups', label: 'Groups', path: '/vpc-networking/firewall-groups' },
    { key: 'security-groups', label: 'Security Groups', path: '/vpc-networking/security-groups' },
    { key: 'network-acls', label: 'Network ACLs', path: '/vpc-networking/network-acls' },
    { key: 'site-vpns', label: 'Site VPN', path: '/vpc-networking/site-vpns' },
  ],
  infrastructure: [
    { key: 'subnets', label: 'Subnets', path: '/vpc-networking/subnets' },
    { key: 'vnis', label: 'VNIs', path: '/vpc-networking/vnis' },
    { key: 'vlan-attachments', label: 'VLAN Attachments', path: '/vpc-networking/vlan-attachments' },
    { key: 'pars', label: 'PARs', path: '/vpc-networking/pars' },
    { key: 'floating-ips', label: 'Floating IPs', path: '/vpc-networking/floating-ips' },
    { key: 'load-balancers', label: 'Load balancers', path: '/vpc-networking/load-balancers' },
    { key: 'tenants', label: 'Tenants', path: '/vpc-networking/tenants' },
    { key: 'sites', label: 'Sites', path: '/vpc-networking/sites' },
  ],
};

// A tenant user sees only what a tenant may use (spec section 8). Infrastructure,
// Sites, Tenants and Observe are the platform's. Tabs for pages whose routes are
// still closed to tenant users (Dashboard, Networks, Topology) are left out until
// those routes open, so a tenant never lands on a page that refuses them.
export const tenantPrimaryTabs: NavTab[] = [
  { key: 'networked-vms', label: 'Networked VMs', path: '/vpc-networking/networked-vms' },
  { key: 'network-gateways', label: 'Network Gateways', path: '/vpc-networking/network-gateways' },
  { key: 'load-balancers', label: 'Load Balancers', path: '/vpc-networking/load-balancers' },
  { key: 'site-vpns', label: 'Site VPNs', path: '/vpc-networking/site-vpns' },
  { key: 'floating-ips', label: 'Floating IPs', path: '/vpc-networking/floating-ips' },
  { key: 'security', label: 'Security', path: '/vpc-networking/firewall' },
];

export const tenantSubTabs: Record<string, NavTab[]> = {
  security: [
    { key: 'firewall', label: 'Firewall', path: '/vpc-networking/firewall' },
    { key: 'firewall-groups', label: 'Groups', path: '/vpc-networking/firewall-groups' },
    { key: 'security-groups', label: 'Security Groups', path: '/vpc-networking/security-groups' },
  ],
};

// Routes that no longer have a tab of their own but still belong to one.
// OVN Policies left the tab bar; its pages now sit under Firewall.
const pathAliases: { path: string; group: string; subKey: string }[] = [
  { path: '/vpc-networking/ovn-policies', group: 'security', subKey: 'firewall' },
];

// matches is true when pathname equals the tab path or is a child of it.
// Requiring a trailing slash for children stops `/networks` matching
// `/network-gateways` or `/networked-vms`.
function matches(pathname: string, path: string): boolean {
  return pathname === path || pathname.startsWith(path + '/');
}

// resolveActiveNav maps a pathname to the active primary tab and, when the
// route belongs to a group, the active sub-tab. Longest path wins so detail
// routes (e.g. /subnets/:id) resolve to their list tab.
export function resolveActiveNav(pathname: string, tenantUser = false): ActiveNav {
  const subs = tenantUser ? tenantSubTabs : subTabs;
  const tabs = tenantUser ? tenantPrimaryTabs : primaryTabs;
  const alias = pathAliases.find((a) => matches(pathname, a.path));
  if (alias) {
    return { primaryKey: alias.group, group: alias.group, subKey: alias.subKey };
  }
  for (const group of Object.keys(subs)) {
    const sub = [...subs[group]]
      .sort((a, b) => b.path.length - a.path.length)
      .find((t) => matches(pathname, t.path));
    if (sub) {
      return { primaryKey: group, group, subKey: sub.key };
    }
  }
  const primary = [...tabs]
    .filter((t) => t.key !== 'security' && t.key !== 'infrastructure')
    .sort((a, b) => b.path.length - a.path.length)
    .find((t) => matches(pathname, t.path));
  return { primaryKey: primary?.key ?? (tenantUser ? tabs[0].key : 'dashboard') };
}
