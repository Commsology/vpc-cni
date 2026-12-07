import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import TenantDetailPage from '../TenantDetailPage';

jest.mock('react-router-dom-v5-compat', () => ({
  useNavigate: () => jest.fn(),
  useParams: () => ({ name: 'payments' }),
  Link: ({ children }: any) => <a>{children}</a>,
}));
jest.mock('../../components/VPCNetworkingShell', () => ({ __esModule: true, default: ({ children }: any) => <div>{children}</div> }));

const assignTenantResource = jest.fn().mockResolvedValue({});
const refetch = jest.fn();
let tenant: any;
jest.mock('../../api/hooks', () => ({
  useTenant: () => ({ tenant, loading: false, error: null }),
  useUnassignedTenantResources: () => ({
    items: [
      { kind: 'floatingIP', id: 'f-free', name: 'console-free', address: '1.1.1.1' },
      { kind: 'floatingIP', id: 'f-gone', name: 'old', orphaned: true, formerTenant: 'gone' },
    ],
    loading: false,
    error: null,
    refetch,
  }),
  assignTenantResource: (...args: unknown[]) => assignTenantResource(...args),
}));

beforeEach(() => {
  assignTenantResource.mockClear();
  tenant = {
    name: 'payments',
    namespaces: ['pay-dev'],
    allow: { networks: ['payments-net'], securityGroupIDs: ['r010-abc'] },
    quota: { floatingIPs: 5 },
    used: { floatingIPs: 3 },
    headroom: {},
    conditions: [{ type: 'OverQuota', status: 'True', message: 'floatingIPs 6/5' }],
    dryRun: true,
    untagged: ['FloatingIP/f9: tagged for tenant "b"'],
    wouldRefuse: ['VPCVirtualMachine/pay-dev/v1: tenant "payments" may not use security group sg-x'],
  };
});

describe('TenantDetailPage', () => {
  it('lists allow lists, conditions, dry run and untagged', () => {
    render(<TenantDetailPage />);
    expect(screen.getByText('payments-net')).toBeInTheDocument();
    expect(screen.getByText('floatingIPs 6/5')).toBeInTheDocument();
    expect(screen.getByText(/may not use security group sg-x/)).toBeInTheDocument();
    expect(screen.getByText(/tagged for tenant "b"/)).toBeInTheDocument();
  });

  it('Assign button posts kind and id', async () => {
    render(<TenantDetailPage />);
    fireEvent.click(screen.getByRole('button', { name: /Assign console-free/ }));
    await waitFor(() => expect(assignTenantResource).toHaveBeenCalledWith('payments', 'floatingIP', 'f-free'));
    await waitFor(() => expect(refetch).toHaveBeenCalled());
  });

  it('does not offer to assign an orphaned address', () => {
    render(<TenantDetailPage />);
    expect(screen.queryByRole('button', { name: /Assign old/ })).not.toBeInTheDocument();
    expect(screen.getByText(/was tenant "gone"/)).toBeInTheDocument();
  });
});
