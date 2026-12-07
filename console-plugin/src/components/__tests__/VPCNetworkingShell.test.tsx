import React from 'react';
import { render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom-v5-compat';
import VPCNetworkingShell from '../VPCNetworkingShell';

jest.mock('../../api/hooks', () => ({
  useClusterInfo: () => ({ clusterInfo: undefined }),
}));

function renderAt(path: string) {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <VPCNetworkingShell>
        <div>child content</div>
      </VPCNetworkingShell>
    </MemoryRouter>,
  );
}

describe('VPCNetworkingShell', () => {
  it('renders the 8 primary tabs with Floating IPs no longer primary', () => {
    renderAt('/vpc-networking');
    ['Dashboard', 'Networks', 'Networked VMs', 'Network Gateways',
      'Security', 'Infrastructure', 'Topology', 'Observe'].forEach((label) => {
      expect(screen.getByText(label)).toBeInTheDocument();
    });
    expect(screen.queryByText('Floating IPs')).not.toBeInTheDocument();
  });

  it('does not show the removed backing resources as primary tabs', () => {
    renderAt('/vpc-networking');
    // No infrastructure sub-tab row on a non-group route.
    expect(screen.queryByText('VNIs')).not.toBeInTheDocument();
  });

  it('shows Floating IPs in the infrastructure sub-tab row', () => {
    renderAt('/vpc-networking/subnets');
    ['Subnets', 'VNIs', 'VLAN Attachments', 'PARs', 'Floating IPs'].forEach((label) => {
      expect(screen.getByText(label)).toBeInTheDocument();
    });
  });

  it('resolves the floating-ips route to the infrastructure group', () => {
    renderAt('/vpc-networking/floating-ips');
    expect(screen.getByText('Subnets')).toBeInTheDocument(); // infra sub-tab row visible
  });

  it('shows Firewall and Groups, not OVN Policies, in the security sub-tab row', () => {
    renderAt('/vpc-networking/network-acls');
    ['Firewall', 'Groups', 'Security Groups', 'Network ACLs', 'Site VPN'].forEach((label) => {
      expect(screen.getByText(label)).toBeInTheDocument();
    });
    expect(screen.queryByText('OVN Policies')).not.toBeInTheDocument();
  });

  it('resolves the ovn-policies route to the security group', () => {
    renderAt('/vpc-networking/ovn-policies');
    expect(screen.getByText('Security Groups')).toBeInTheDocument();
  });
});
