export interface TermEntry {
  label: string;
  help: string;
}

// Single source of truth for user-facing labels + tooltip copy. Edit wording here.
export const terminology: Record<string, TermEntry> = {
  attached: {
    label: 'Attached',
    help: 'Whether this VM’s interface is bound to a worker in the VPC. LocalNet networks connect via the shared VLAN, so a per-VM attach is not applicable.',
  },
  cidr: {
    label: 'IP range',
    help: 'The address block for this network, e.g. 172.16.10.0/24 (256 addresses).',
  },
  tier: {
    label: 'Complexity',
    help: 'How advanced this network configuration is — “Recommended” is the standard setup.',
  },
  floatingIp: {
    label: 'Floating IP',
    help: 'A public IP mapped to this interface for inbound/outbound internet access.',
  },
  vni: {
    label: 'Network interface',
    help: 'The VPC virtual network interface backing this network attachment.',
  },
};
