import React from 'react';
import { render, screen, fireEvent, waitFor, within, act } from '@testing-library/react';
import SiteVPNDetailPage from '../SiteVPNDetailPage';

jest.mock('react-router-dom-v5-compat', () => ({
  useNavigate: () => jest.fn(),
  useParams: () => ({ name: 'to-hq' }),
  useLocation: () => ({ search: '?namespace=team-a' }),
  Link: ({ children, to }: any) => <a href={to}>{children}</a>,
}));
jest.mock('../../components/VPCNetworkingShell', () => ({ __esModule: true, default: ({ children }: any) => <div>{children}</div> }));

const setEnabled = jest.fn().mockResolvedValue({ data: {} });
jest.mock('../../api/client', () => ({
  apiClient: { setSiteVPNConnectionEnabled: (...a: any[]) => setEnabled(...a) },
}));

const refetch = jest.fn();
let vpn: any;
let loading = false;
jest.mock('../../api/hooks', () => ({
  useSiteVPN: () => ({ siteVPN: vpn, loading, error: null, refetch }),
}));

const baseVPN = () => ({
  metadata: { name: 'to-hq', namespace: 'team-a' },
  spec: {
    mode: 'route',
    connections: [
      { name: 'hq', peerAddress: '203.0.113.10', enabled: true, peerNetworks: ['192.168.0.0/24'], pskRef: { name: 'psk-hq', key: 'key' } },
      { name: 'branch', peerAddress: '203.0.113.20', enabled: false, peerNetworks: ['192.168.5.0/24'], pskRef: { name: 'psk-b', key: 'key' } },
    ],
  },
  status: {
    phase: 'Ready',
    zone: 'eu-de-1',
    publicIPs: ['169.1.2.3'],
    connections: [
      { name: 'hq', state: 'Up', since: '2026-10-21T10:00:00Z' },
      { name: 'branch', state: 'Disabled' },
    ],
  },
});

describe('SiteVPNDetailPage', () => {
  beforeEach(() => {
    vpn = baseVPN();
    loading = false;
    setEnabled.mockClear();
    refetch.mockClear();
  });

  it('renders a connection table with the state of each connection', () => {
    render(<SiteVPNDetailPage />);
    const hq = screen.getByRole('row', { name: /hq/ });
    expect(within(hq).getByText('Up')).toBeInTheDocument();
    expect(within(hq).getByText('203.0.113.10')).toBeInTheDocument();
    const branch = screen.getByRole('row', { name: /branch/ });
    expect(within(branch).getByText('Disabled')).toBeInTheDocument();
  });

  it('shows the public IPs to give the peer', () => {
    render(<SiteVPNDetailPage />);
    expect(screen.getByText('169.1.2.3')).toBeInTheDocument();
  });

  it('shows the message of a Failed phase', () => {
    vpn.status.phase = 'Failed';
    vpn.status.message = 'zone eu-de-1 already holds the route-mode VPN gateway "rovs-x"';
    render(<SiteVPNDetailPage />);
    expect(screen.getByText(/already holds the route-mode VPN gateway/)).toBeInTheDocument();
  });

  it('asks to confirm before it disables a connection, then calls the API', async () => {
    render(<SiteVPNDetailPage />);
    fireEvent.click(within(screen.getByRole('row', { name: /hq/ })).getByRole('button', { name: 'Disable' }));
    expect(screen.getByText(/Disable connection "hq"\?/)).toBeInTheDocument();
    expect(setEnabled).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole('button', { name: 'Disable connection' }));

    await waitFor(() => expect(setEnabled).toHaveBeenCalledWith('team-a', 'to-hq', 'hq', false));
    await waitFor(() => expect(refetch).toHaveBeenCalled());
  });

  it('enables a disabled connection', async () => {
    render(<SiteVPNDetailPage />);
    fireEvent.click(within(screen.getByRole('row', { name: /branch/ })).getByRole('button', { name: 'Enable' }));
    fireEvent.click(screen.getByRole('button', { name: 'Enable connection' }));
    await waitFor(() => expect(setEnabled).toHaveBeenCalledWith('team-a', 'to-hq', 'branch', true));
  });

  it('names the Secret but never renders a key value', () => {
    vpn.spec.connections[0].psk = 'leaked-value';
    render(<SiteVPNDetailPage />);
    expect(screen.queryByText(/leaked-value/)).not.toBeInTheDocument();
    expect(screen.getByText('psk-hq')).toBeInTheDocument();
  });

  it('reads the VPN again after the operator has had time to act', async () => {
    jest.useFakeTimers();
    try {
      render(<SiteVPNDetailPage />);
      fireEvent.click(within(screen.getByRole('row', { name: /hq/ })).getByRole('button', { name: 'Disable' }));
      fireEvent.click(screen.getByRole('button', { name: 'Disable connection' }));
      await waitFor(() => expect(refetch).toHaveBeenCalledTimes(1));
      act(() => {
        jest.advanceTimersByTime(5000);
      });
      expect(refetch).toHaveBeenCalledTimes(2);
    } finally {
      jest.useRealTimers();
    }
  });

  it('keeps the page on screen while it reads the VPN again', () => {
    loading = true;
    render(<SiteVPNDetailPage />);
    expect(screen.getByRole('row', { name: /hq/ })).toBeInTheDocument();
  });

  it('cannot be closed while the change is running, so a failure is not lost', async () => {
    let fail: (v: any) => void = () => {};
    setEnabled.mockReturnValueOnce(new Promise((resolve) => (fail = resolve)));
    render(<SiteVPNDetailPage />);
    fireEvent.click(within(screen.getByRole('row', { name: /hq/ })).getByRole('button', { name: 'Disable' }));
    fireEvent.click(screen.getByRole('button', { name: 'Disable connection' }));
    fireEvent.click(screen.getByRole('button', { name: 'Close' }));
    expect(screen.getByText(/Disable connection "hq"\?/)).toBeInTheDocument();

    await act(async () => {
      fail({ error: { message: 'forbidden' } });
    });

    expect(await screen.findByText('The change failed', {}, { timeout: 5000 })).toBeInTheDocument();
    expect(screen.getByText('forbidden')).toBeInTheDocument();
  });

  it('keeps the dialog open and shows the reason when the change fails', async () => {
    setEnabled.mockResolvedValueOnce({ error: { message: 'conflict' } });
    render(<SiteVPNDetailPage />);
    fireEvent.click(within(screen.getByRole('row', { name: /hq/ })).getByRole('button', { name: 'Disable' }));
    fireEvent.click(screen.getByRole('button', { name: 'Disable connection' }));
    expect(await screen.findByText('conflict', {}, { timeout: 5000 })).toBeInTheDocument();
    expect(refetch).not.toHaveBeenCalled();
  });

  it('links back to the list and shows the namespace', () => {
    render(<SiteVPNDetailPage />);
    expect(screen.getByRole('link', { name: 'Site VPNs' })).toHaveAttribute('href', '/vpc-networking/site-vpns');
    expect(screen.getByText('team-a')).toBeInTheDocument();
  });

  it.each([
    ['Degraded', '1 of 2 enabled connections are up'],
    ['Provisioning', 'VPN gateway gw-1 is pending'],
  ])('shows the message of a %s phase', (phase, message) => {
    vpn.status.phase = phase;
    vpn.status.message = message;
    render(<SiteVPNDetailPage />);
    expect(screen.getByText(message)).toBeInTheDocument();
  });

  it('names the connection for each switch and the action column for screen readers', () => {
    render(<SiteVPNDetailPage />);
    const hq = within(screen.getByRole('row', { name: /hq/ })).getByRole('button', { name: 'Disable' });
    expect(hq).toHaveAccessibleDescription('hq');
    expect(screen.getByRole('columnheader', { name: 'Actions' })).toBeInTheDocument();
  });

  describe('provider gateway', () => {
    beforeEach(() => {
      vpn.spec.provider = 'gateway';
      vpn.spec.gatewayRef = 'edge-gw';
      vpn.spec.connections[0].certRef = 'hq-cert';
      vpn.spec.connections[0].peerID = 'CN=hq.example.com';
      vpn.spec.connections[0].translate = [{ local: '10.0.0.0/24', mapped: '172.16.0.0/24' }];
      vpn.status.gateway = 'edge-gw';
      vpn.status.activeMember = 1;
      vpn.status.connections[0].lastError = 'no matching peer config found';
      vpn.status.conditions = [];
    });

    it('shows the provider, a link to the gateway and the active member', () => {
      render(<SiteVPNDetailPage />);
      expect(screen.getByText('Provider')).toBeInTheDocument();
      expect(screen.getByRole('link', { name: 'edge-gw' })).toHaveAttribute(
        'href',
        '/vpc-networking/network-gateways/edge-gw?namespace=team-a',
      );
      expect(screen.getByText('Active member')).toBeInTheDocument();
      expect(screen.getByText('1')).toBeInTheDocument();
    });

    it('shows the login, the translation and the last error of a connection', () => {
      render(<SiteVPNDetailPage />);
      const hq = screen.getByRole('row', { name: /hq/ });
      expect(within(hq).getByText('Certificate (CN=hq.example.com)')).toBeInTheDocument();
      expect(within(hq).getByText('10.0.0.0/24 → 172.16.0.0/24')).toBeInTheDocument();
      expect(within(hq).getByText('no matching peer config found')).toBeInTheDocument();
      const branch = screen.getByRole('row', { name: /branch/ });
      expect(within(branch).getByText('Pre-shared key')).toBeInTheDocument();
    });

    it.each(['KernelModulesMissing', 'PeerPortsClosed', 'NoVPCRoute'])('shows %s as a warning with its message', (type) => {
      vpn.status.conditions = [{ type, status: 'True', message: `message for ${type}` }];
      render(<SiteVPNDetailPage />);
      expect(screen.getByText(`message for ${type}`)).toBeInTheDocument();
      expect(document.querySelector('.pf-m-warning')).not.toBeNull();
    });

    it('does not warn when the condition is False', () => {
      vpn.status.conditions = [{ type: 'PeerPortsClosed', status: 'False', message: 'all open' }];
      render(<SiteVPNDetailPage />);
      expect(screen.queryByText('all open')).not.toBeInTheDocument();
    });

    it('shows a condition with status Unknown as an info alert', () => {
      vpn.status.conditions = [{ type: 'PeerPortsClosed', status: 'Unknown', message: 'cannot check the uplink' }];
      render(<SiteVPNDetailPage />);
      expect(screen.getByText('cannot check the uplink')).toBeInTheDocument();
      expect(document.querySelector('.pf-m-info')).not.toBeNull();
      expect(document.querySelector('.pf-m-warning')).toBeNull();
    });
  });

  it('keeps the vpc layout for a VPN without a provider', () => {
    render(<SiteVPNDetailPage />);
    expect(screen.queryByText('Active member')).not.toBeInTheDocument();
    expect(screen.getByText('Zone')).toBeInTheDocument();
  });
});
