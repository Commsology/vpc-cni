import React from 'react';
import { render, screen, fireEvent } from '@testing-library/react';
import SiteVPNListPage from '../SiteVPNListPage';

const navigate = jest.fn();
jest.mock('react-router-dom-v5-compat', () => ({ useNavigate: () => navigate, Link: ({ children, to }: any) => <a href={to}>{children}</a> }));
jest.mock('../../components/VPCNetworkingShell', () => ({ __esModule: true, default: ({ children }: any) => <div>{children}</div> }));

const vpns = [
  {
    metadata: { name: 'to-hq', namespace: 'team-a' },
    spec: { mode: 'route', connections: [{ name: 'hq' }] },
    status: { phase: 'Ready', zone: 'eu-de-1', publicIPs: ['169.1.2.3', '169.1.2.4'] },
  },
  {
    metadata: { name: 'via-gw', namespace: 'team-a' },
    spec: { mode: 'route', provider: 'gateway', gatewayRef: 'edge-gw', connections: [{ name: 'c1' }] },
    status: { phase: 'Ready', gateway: 'edge-gw' },
  },
  {
    metadata: { name: 'to-branch', namespace: 'team-a' },
    spec: { mode: 'policy', connections: [{ name: 'b1' }, { name: 'b2' }] },
    status: { phase: 'Degraded', zone: 'eu-de-2' },
  },
];

let listed: any[] | null = vpns;
let listError: any = null;
jest.mock('../../api/hooks', () => ({
  useSiteVPNs: () => ({ siteVPNs: listed, loading: false, error: listError, refetch: jest.fn() }),
}));

describe('SiteVPNListPage', () => {
  beforeEach(() => {
    listed = vpns;
    listError = null;
    navigate.mockClear();
  });

  it('renders name, mode, zone and phase of each VPN', () => {
    render(<SiteVPNListPage />);
    expect(screen.getByText('to-hq')).toBeInTheDocument();
    expect(screen.getAllByText('route').length).toBe(2);
    expect(screen.getByText('policy')).toBeInTheDocument();
    expect(screen.getByText('eu-de-1')).toBeInTheDocument();
    expect(screen.getAllByText('Ready').length).toBe(2);
    expect(screen.getByText('Degraded')).toBeInTheDocument();
  });

  it('shows the provider, and links a gateway VPN to its gateway instead of a zone', () => {
    render(<SiteVPNListPage />);
    expect(screen.getByRole('columnheader', { name: 'Provider' })).toBeInTheDocument();
    expect(screen.getAllByText('IBM VPN').length).toBe(2);
    expect(screen.getByText('Gateway')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'edge-gw' })).toHaveAttribute(
      'href',
      '/vpc-networking/network-gateways/edge-gw?namespace=team-a',
    );
  });

  it('renders the public IPs of the VPN gateway', () => {
    render(<SiteVPNListPage />);
    expect(screen.getByText('169.1.2.3, 169.1.2.4')).toBeInTheDocument();
  });

  it('opens the detail page of a VPN with its namespace', () => {
    render(<SiteVPNListPage />);
    fireEvent.click(screen.getByText('to-hq'));
    expect(navigate).toHaveBeenCalledWith('/vpc-networking/site-vpns/to-hq?namespace=team-a');
  });

  it('says there are none only when the list loaded and is empty', () => {
    listed = [];
    render(<SiteVPNListPage />);
    expect(screen.getByText('No site VPNs found')).toBeInTheDocument();
  });

  it('shows a failed load as an error and not as an empty list', () => {
    listed = null;
    listError = { message: 'forbidden' };
    render(<SiteVPNListPage />);
    expect(screen.getByText(/forbidden/)).toBeInTheDocument();
    expect(screen.queryByText('No site VPNs found')).not.toBeInTheDocument();
  });
});
