import React from 'react';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router-dom-v5-compat';
import VPCNetworkingShell from '../VPCNetworkingShell';
import * as scope from '../../tenant/scope';
import { Tenant } from '../../api/types';

jest.mock('../../api/hooks', () => ({
  useClusterInfo: () => ({ clusterInfo: undefined }),
}));
jest.mock('../../tenant/scope', () => ({
  ...jest.requireActual('../../tenant/scope'),
  useTenantScope: jest.fn(),
  setSelectedTenant: jest.fn(),
}));

const t = (name: string, role: 'admin' | 'viewer'): Tenant => ({
  name, role, namespaces: [`${name}-a`], allow: {}, quota: {}, used: {}, headroom: {}, conditions: [], dryRun: false,
});

function setScope(partial: Partial<scope.TenantScope>) {
  (scope.useTenantScope as jest.Mock).mockReturnValue({
    loading: false, isTenantUser: false, tenants: [], visible: [], selected: 'all',
    inScope: () => true, canWrite: () => true, canWriteAnywhere: true,
    quotaFor: () => ({ limit: undefined, used: 0, left: undefined }), ...partial,
  });
}

function renderAt(path: string) {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <VPCNetworkingShell><div>child content</div></VPCNetworkingShell>
    </MemoryRouter>,
  );
}

describe('VPCNetworkingShell for a tenant user', () => {
  it('shows the tenant tabs and none of the platform ones', () => {
    setScope({ isTenantUser: true, tenants: [t('blue', 'admin')], visible: [t('blue', 'admin')] });
    renderAt('/vpc-networking/networked-vms');
    ['Networked VMs', 'Network Gateways', 'Load Balancers', 'Site VPNs', 'Floating IPs', 'Security'].forEach((l) =>
      expect(screen.getByText(l)).toBeInTheDocument());
    ['Dashboard', 'Infrastructure', 'Observe', 'Topology'].forEach((l) => expect(screen.queryByText(l)).not.toBeInTheDocument());
  });

  it('shows the Security sub-tabs without ACLs and VPN', () => {
    setScope({ isTenantUser: true, tenants: [t('blue', 'admin')], visible: [t('blue', 'admin')] });
    renderAt('/vpc-networking/firewall');
    ['Firewall', 'Groups', 'Security Groups'].forEach((l) => expect(screen.getByText(l)).toBeInTheDocument());
    expect(screen.queryByText('Network ACLs')).not.toBeInTheDocument();
  });

  it('shows a switcher only when the user belongs to more than one tenant', () => {
    setScope({ isTenantUser: true, tenants: [t('blue', 'admin')], visible: [t('blue', 'admin')] });
    const { unmount } = renderAt('/vpc-networking/networked-vms');
    expect(screen.queryByLabelText('Tenant')).not.toBeInTheDocument();
    expect(screen.getByText(/Tenant: blue/)).toBeInTheDocument();
    unmount();
    setScope({ isTenantUser: true, tenants: [t('blue', 'admin'), t('green', 'viewer')], visible: [t('blue', 'admin'), t('green', 'viewer')] });
    renderAt('/vpc-networking/networked-vms');
    expect(screen.getByLabelText('Tenant')).toBeInTheDocument();
  });

  it('lets the user choose a tenant', async () => {
    const spy = scope.setSelectedTenant as jest.Mock;
    setScope({ isTenantUser: true, tenants: [t('blue', 'admin'), t('green', 'viewer')], visible: [t('blue', 'admin'), t('green', 'viewer')] });
    renderAt('/vpc-networking/networked-vms');
    await userEvent.selectOptions(screen.getByLabelText('Tenant'), 'green');
    expect(spy).toHaveBeenCalledWith('green');
  });
});

describe('VPCNetworkingShell for a platform admin', () => {
  it('keeps the platform tabs and offers All tenants when tenants exist', () => {
    setScope({ isTenantUser: false, tenants: [t('blue', 'admin'), t('green', 'admin')], visible: [] });
    renderAt('/vpc-networking');
    expect(screen.getByText('Infrastructure')).toBeInTheDocument();
    expect(screen.getByLabelText('Tenant')).toBeInTheDocument();
    expect(screen.getByRole('option', { name: 'All tenants' })).toBeInTheDocument();
  });

  it('shows no switcher on a cluster with no tenants', () => {
    setScope({ isTenantUser: false, tenants: [] });
    renderAt('/vpc-networking');
    expect(screen.queryByLabelText('Tenant')).not.toBeInTheDocument();
  });
});
