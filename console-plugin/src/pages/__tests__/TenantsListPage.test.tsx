import React from 'react';
import { render, screen } from '@testing-library/react';
import TenantsListPage from '../TenantsListPage';

jest.mock('react-router-dom-v5-compat', () => ({ useNavigate: () => jest.fn(), Link: ({ children }: any) => <a>{children}</a> }));
jest.mock('../../components/VPCNetworkingShell', () => ({ __esModule: true, default: ({ children }: any) => <div>{children}</div> }));

const tenants = [
  {
    name: 'payments',
    namespaces: ['pay-dev', 'pay-prod'],
    allow: {},
    quota: { floatingIPs: 5, vms: 20 },
    used: { vms: 4, floatingIPs: 3 },
    headroom: { floatingIPs: 12, publicAddressRanges: 2 },
    conditions: [{ type: 'Ready', status: 'True' }],
    dryRun: false,
  },
  {
    name: 'search',
    namespaces: ['search'],
    allow: {},
    quota: {},
    used: { floatingIPs: 1 },
    headroom: {},
    conditions: [
      { type: 'Conflict', status: 'True', message: 'namespace "x" is already in tenant "payments"' },
      { type: 'Ready', status: 'False' },
    ],
    dryRun: false,
  },
];

let unassigned: any[] = [];
jest.mock('../../api/hooks', () => ({
  useTenants: () => ({ tenants, loading: false, error: null }),
  useUnassignedTenantResources: () => ({ items: unassigned, loading: false, error: null, refetch: jest.fn() }),
}));

describe('TenantsListPage', () => {
  beforeEach(() => {
    unassigned = [];
  });

  it('renders usage bar "FIPs 3/5"', () => {
    render(<TenantsListPage />);
    expect(screen.getByText('FIPs 3/5')).toBeInTheDocument();
    expect(screen.getByText('VMs 4/20')).toBeInTheDocument();
  });

  it('shows "no limit" when quota unset', () => {
    render(<TenantsListPage />);
    expect(screen.getByText('FIPs 1 / no limit')).toBeInTheDocument();
  });

  it('shows the Conflict message', () => {
    render(<TenantsListPage />);
    expect(screen.getByText(/already in tenant "payments"/)).toBeInTheDocument();
  });

  it('shows account headroom', () => {
    render(<TenantsListPage />);
    expect(screen.getByText(/12 floating IPs/)).toBeInTheDocument();
  });

  it('counts console-made addresses with no tenant', () => {
    unassigned = [{ kind: 'floatingIP', id: 'f1', name: 'a' }, { kind: 'publicAddressRange', id: 'p1', name: 'b' }];
    render(<TenantsListPage />);
    expect(screen.getByText(/not assigned to a tenant: 2/)).toBeInTheDocument();
  });
});
