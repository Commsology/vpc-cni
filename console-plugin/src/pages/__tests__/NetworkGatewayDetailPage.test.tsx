import React from 'react';
import { render, screen, within } from '@testing-library/react';
import '@testing-library/jest-dom';
import NetworkGatewayDetailPage from '../NetworkGatewayDetailPage';

jest.mock('react-router-dom-v5-compat', () => ({
  useParams: () => ({ name: 'edge-gw' }),
  useLocation: () => ({ search: '?namespace=team-a' }),
  useNavigate: () => jest.fn(),
  Link: ({ children, to }: any) => <a href={to}>{children}</a>,
}));
jest.mock('../../components/VPCNetworkingShell', () => ({ __esModule: true, default: ({ children }: any) => <div>{children}</div> }));
jest.mock('../../api/client', () => ({ __esModule: true, default: {}, apiClient: {} }));

let vpns: any[] | null = [];
jest.mock('../../api/hooks', () => ({
  useNetworkGateway: () => ({
    networkGateway: { name: 'edge-gw', namespace: 'team-a', phase: 'Ready', mode: 'Gateway', networks: [] },
    loading: false,
    refetch: jest.fn(),
  }),
  useSiteVPNs: () => ({ siteVPNs: vpns, loading: false, error: null, refetch: jest.fn() }),
}));

const vpn = (name: string, ns: string, gatewayRef?: string) => ({
  metadata: { name, namespace: ns },
  spec: { mode: 'route', provider: gatewayRef ? 'gateway' : 'vpc', gatewayRef, connections: [{ name: 'a' }, { name: 'b' }] },
  status: { phase: 'Ready', connections: [{ name: 'a', state: 'Up' }, { name: 'b', state: 'Down' }] },
});

describe('NetworkGatewayDetailPage Site VPNs card', () => {
  it('lists the VPNs that run on this gateway', () => {
    vpns = [vpn('to-hq', 'team-a', 'edge-gw'), vpn('other', 'team-a', 'another-gw'), vpn('ibm', 'team-a'), vpn('to-hq', 'team-b', 'edge-gw')];
    render(<NetworkGatewayDetailPage />);
    expect(screen.getByText('Site VPNs')).toBeInTheDocument();
    const link = screen.getByRole('link', { name: 'to-hq' });
    expect(link).toHaveAttribute('href', '/vpc-networking/site-vpns/to-hq?namespace=team-a');
    expect(screen.queryByText('other')).not.toBeInTheDocument();
    expect(screen.queryByText('ibm')).not.toBeInTheDocument();
    const row = screen.getByRole('row', { name: /to-hq/ });
    expect(within(row).getByText('route')).toBeInTheDocument();
    expect(within(row).getByText('Ready')).toBeInTheDocument();
    expect(within(row).getByText('1 of 2')).toBeInTheDocument();
  });

  it('hides the card when no VPN runs on this gateway', () => {
    vpns = [vpn('other', 'team-a', 'another-gw')];
    render(<NetworkGatewayDetailPage />);
    expect(screen.queryByText('Site VPNs')).not.toBeInTheDocument();
  });

  it('hides the card while the VPN list is not loaded', () => {
    vpns = null;
    render(<NetworkGatewayDetailPage />);
    expect(screen.queryByText('Site VPNs')).not.toBeInTheDocument();
  });
});
