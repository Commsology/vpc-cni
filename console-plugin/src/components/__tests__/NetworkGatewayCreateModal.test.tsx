import React from 'react';
import { render, screen, fireEvent, act, within } from '@testing-library/react';
import NetworkGatewayCreateModal from '../NetworkGatewayCreateModal';
import { useNetworkDefinitions } from '../../api/hooks';

jest.mock('../../api/hooks', () => ({
  useNamespaces: () => ({ namespaces: [{ name: 'default' }], loading: false, error: null }),
  useNetworkDefinitions: jest.fn(),
}));

const mockCreateGateway = jest.fn().mockResolvedValue({ data: {} });
jest.mock('../../api/client', () => ({
  __esModule: true,
  default: { createNetworkGateway: (...args: unknown[]) => mockCreateGateway(...args) },
}));

const mockUseNetworkDefinitions = useNetworkDefinitions as jest.Mock;

const defaultProps = { isOpen: true, onClose: jest.fn(), onCreated: jest.fn() };

const NETWORKS = [
  { name: 'net-l2', kind: 'ClusterUserDefinedNetwork', namespace: '', topology: 'Layer2' },
  { name: 'net-local', kind: 'ClusterUserDefinedNetwork', namespace: '', topology: 'LocalNet' },
  { name: 'net-udn', kind: 'UserDefinedNetwork', namespace: 'team-a', topology: 'Layer2' },
  { name: 'net-udn-local', kind: 'UserDefinedNetwork', namespace: 'team-a', topology: 'LocalNet' },
];

beforeEach(() => {
  mockCreateGateway.mockClear();
  mockUseNetworkDefinitions.mockReturnValue({ networks: NETWORKS, loading: false, error: null, refetch: jest.fn() });
});

const pickUplink = () =>
  fireEvent.change(screen.getByLabelText('Uplink network'), {
    target: { value: 'ClusterUserDefinedNetwork//net-local' },
  });

describe('NetworkGatewayCreateModal — network selector', () => {
  it('renders an option per CUDN/UDN with kind and topology in the label', () => {
    render(<NetworkGatewayCreateModal {...defaultProps} />);
    const sel = screen.getByLabelText('Attached network');
    expect(within(sel).getByRole('option', { name: 'net-l2 (CUDN · Layer2)' })).toBeInTheDocument();
    expect(within(sel).getByRole('option', { name: 'net-local (CUDN · LocalNet)' })).toBeInTheDocument();
    expect(within(sel).getByRole('option', { name: 'net-udn (UDN · Layer2)' })).toBeInTheDocument();
  });

  it('shows a loading placeholder and disables the select while networks load', () => {
    mockUseNetworkDefinitions.mockReturnValue({ networks: null, loading: true, error: null, refetch: jest.fn() });
    render(<NetworkGatewayCreateModal {...defaultProps} />);
    const select = screen.getByLabelText('Attached network') as HTMLSelectElement;
    expect(select).toBeDisabled();
    expect(within(select).getByText('Loading networks…')).toBeInTheDocument();
  });

  it('shows an empty-state placeholder when no networks exist', () => {
    mockUseNetworkDefinitions.mockReturnValue({ networks: [], loading: false, error: null, refetch: jest.fn() });
    render(<NetworkGatewayCreateModal {...defaultProps} />);
    expect(screen.getByText('No networks found — create a CUDN/UDN first')).toBeInTheDocument();
  });

  it('shows an error placeholder and disables the select when the list fails to load', () => {
    mockUseNetworkDefinitions.mockReturnValue({
      networks: null,
      loading: false,
      error: { message: 'boom' },
      refetch: jest.fn(),
    });
    render(<NetworkGatewayCreateModal {...defaultProps} />);
    const select = screen.getByLabelText('Attached network');
    expect(select).toBeDisabled();
    expect(within(select).getByText('Failed to load networks')).toBeInTheDocument();
  });

  it('no longer renders the free-text network name box or a separate namespace box', () => {
    render(<NetworkGatewayCreateModal {...defaultProps} />);
    expect(screen.queryByPlaceholderText('network-name')).not.toBeInTheDocument();
    expect(screen.queryByPlaceholderText('namespace (opt)')).not.toBeInTheDocument();
  });
});

describe('NetworkGatewayCreateModal — payload shape', () => {
  it('submits flat NetworkAttachment fields, not a nested networkRef', async () => {
    render(<NetworkGatewayCreateModal {...defaultProps} />);

    fireEvent.change(screen.getByPlaceholderText('my-network-gateway'), { target: { value: 'gw1' } });
    fireEvent.change(screen.getByLabelText('Attached network'), {
      target: { value: 'ClusterUserDefinedNetwork//net-l2' },
    });
    fireEvent.change(screen.getByLabelText('Network address'), { target: { value: '10.0.0.1/24' } });
    pickUplink();

    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Create' }));
    });

    expect(mockCreateGateway).toHaveBeenCalledTimes(1);
    const arg = mockCreateGateway.mock.calls[0][0];
    expect(arg.name).toBe('gw1');
    expect(arg.spec.networks).toEqual([
      { name: 'net-l2', kind: 'ClusterUserDefinedNetwork', address: '10.0.0.1/24' },
    ]);
    expect(arg.spec.networks[0]).not.toHaveProperty('networkRef');
  });
});

describe('NetworkGatewayCreateModal — DHCP gating', () => {
  const enableDhcp = () => {
    // Expand the "DHCP Configuration" section, then toggle DHCP on.
    fireEvent.click(screen.getByText('DHCP Configuration'));
  };

  it('disables the DHCP toggle when no Layer2 network is attached', () => {
    render(<NetworkGatewayCreateModal {...defaultProps} />);
    fireEvent.change(screen.getByLabelText('Attached network'), {
      target: { value: 'ClusterUserDefinedNetwork//net-local' },
    });
    enableDhcp();
    expect(screen.getByLabelText('DHCP')).toBeDisabled();
    expect(
      screen.getByText('DHCP serving applies to Layer2 networks. LocalNet networks use OVN-Kubernetes IPAM.'),
    ).toBeInTheDocument();
  });

  it('suppresses DHCP on LocalNet rows and lets Layer2 rows inherit the global toggle', async () => {
    render(<NetworkGatewayCreateModal {...defaultProps} />);

    fireEvent.change(screen.getByPlaceholderText('my-network-gateway'), { target: { value: 'gw1' } });

    // Row 0 = Layer2 network.
    fireEvent.change(screen.getAllByLabelText('Attached network')[0], {
      target: { value: 'ClusterUserDefinedNetwork//net-l2' },
    });
    fireEvent.change(screen.getAllByLabelText('Network address')[0], { target: { value: '10.0.0.1/24' } });

    // Add a second row = LocalNet network.
    fireEvent.click(screen.getByRole('button', { name: 'Add network' }));
    fireEvent.change(screen.getAllByLabelText('Attached network')[1], {
      target: { value: 'ClusterUserDefinedNetwork//net-local' },
    });
    fireEvent.change(screen.getAllByLabelText('Network address')[1], { target: { value: '10.1.0.1/24' } });

    pickUplink();

    // Enable global DHCP (now allowed — a Layer2 network is present).
    enableDhcp();
    fireEvent.click(screen.getByLabelText('DHCP'));

    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Create' }));
    });

    const spec = mockCreateGateway.mock.calls[0][0].spec;
    expect(spec.dhcp).toEqual({ enabled: true, leaseTime: '12h' });
    expect(spec.networks[0]).not.toHaveProperty('dhcp'); // Layer2 inherits global
    expect(spec.networks[1].dhcp).toEqual({ enabled: false }); // LocalNet suppressed
  });
});

describe('NetworkGatewayCreateModal — uplink selector', () => {
  it('offers only LocalNet networks as uplink options (not Layer2)', () => {
    render(<NetworkGatewayCreateModal {...defaultProps} />);
    const uplink = screen.getByLabelText('Uplink network');
    // Free-text uplink input is gone.
    expect(screen.queryByPlaceholderText('uplink-network-name')).not.toBeInTheDocument();
    // LocalNet networks are offered.
    expect(within(uplink).getByRole('option', { name: 'net-local (CUDN · LocalNet)' })).toBeInTheDocument();
    expect(within(uplink).getByRole('option', { name: 'net-udn-local (UDN · LocalNet)' })).toBeInTheDocument();
    // Layer2 networks are NOT offered as uplink.
    expect(within(uplink).queryByRole('option', { name: 'net-l2 (CUDN · Layer2)' })).not.toBeInTheDocument();
    expect(within(uplink).queryByRole('option', { name: 'net-udn (UDN · Layer2)' })).not.toBeInTheDocument();
  });

  it('submits a flat uplink.network (CUDN, no namespace), not a nested networkRef', async () => {
    render(<NetworkGatewayCreateModal {...defaultProps} />);
    fireEvent.change(screen.getByPlaceholderText('my-network-gateway'), { target: { value: 'gw1' } });
    fireEvent.change(screen.getByLabelText('Uplink network'), {
      target: { value: 'ClusterUserDefinedNetwork//net-local' },
    });
    fireEvent.change(screen.getByLabelText('Attached network'), {
      target: { value: 'ClusterUserDefinedNetwork//net-l2' },
    });
    fireEvent.change(screen.getByLabelText('Network address'), { target: { value: '10.0.0.1/24' } });

    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Create' }));
    });

    const spec = mockCreateGateway.mock.calls[0][0].spec;
    expect(spec.uplink.network).toBe('net-local');
    expect(spec.uplink).not.toHaveProperty('networkRef');
    expect(spec.uplink).not.toHaveProperty('namespace'); // CUDN is cluster-scoped
  });

  it('carries the namespace for a namespaced (UDN) uplink', async () => {
    render(<NetworkGatewayCreateModal {...defaultProps} />);
    fireEvent.change(screen.getByPlaceholderText('my-network-gateway'), { target: { value: 'gw1' } });
    fireEvent.change(screen.getByLabelText('Uplink network'), {
      target: { value: 'UserDefinedNetwork/team-a/net-udn-local' },
    });
    fireEvent.change(screen.getByLabelText('Attached network'), {
      target: { value: 'ClusterUserDefinedNetwork//net-l2' },
    });
    fireEvent.change(screen.getByLabelText('Network address'), { target: { value: '10.0.0.1/24' } });

    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Create' }));
    });

    const spec = mockCreateGateway.mock.calls[0][0].spec;
    expect(spec.uplink.network).toBe('net-udn-local');
    expect(spec.uplink.namespace).toBe('team-a');
  });
});

describe('NetworkGatewayCreateModal — stale selection guard', () => {
  it('clears an attached-network row when its network disappears on a later poll', () => {
    const { rerender } = render(<NetworkGatewayCreateModal {...defaultProps} />);
    const select = () => screen.getByLabelText('Attached network') as HTMLSelectElement;

    fireEvent.change(select(), { target: { value: 'ClusterUserDefinedNetwork//net-l2' } });
    expect(select().value).toBe('ClusterUserDefinedNetwork//net-l2');

    // Next poll returns the list without net-l2 (it was deleted).
    mockUseNetworkDefinitions.mockReturnValue({
      networks: NETWORKS.filter((n) => n.name !== 'net-l2'),
      loading: false,
      error: null,
      refetch: jest.fn(),
    });
    rerender(<NetworkGatewayCreateModal {...defaultProps} />);

    // The row's selection reset to the placeholder (stale network dropped).
    expect(select().value).toBe('');
  });
});

describe('NetworkGatewayCreateModal — uplink is required for a Full Gateway', () => {
  it('disables Create and says so until an uplink is chosen', () => {
    render(<NetworkGatewayCreateModal {...defaultProps} />);

    fireEvent.change(screen.getByPlaceholderText('my-network-gateway'), { target: { value: 'my-gw' } });
    fireEvent.change(screen.getByLabelText('Attached network'), {
      target: { value: 'ClusterUserDefinedNetwork//net-l2' },
    });
    fireEvent.change(screen.getByLabelText('Network address'), { target: { value: '10.240.64.1/24' } });

    expect(screen.getByText(/Full Gateway needs an uplink network to route through/)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Create' })).toBeDisabled();

    pickUplink();

    expect(screen.queryByText(/Full Gateway needs an uplink network to route through/)).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Create' })).not.toBeDisabled();
  });
});

describe('NetworkGatewayCreateModal — uplink pre-fill', () => {
  const oneLocalNet = () => ({
    networks: [{ name: 'localnet-a', kind: 'ClusterUserDefinedNetwork', namespace: '', topology: 'LocalNet' }],
    loading: false,
    error: null,
    refetch: jest.fn(),
  });

  it('pre-fills the uplink once when exactly one LocalNet exists, and does not re-fill it after the user clears it on a later poll', () => {
    mockUseNetworkDefinitions.mockReturnValue(oneLocalNet());
    const { rerender } = render(<NetworkGatewayCreateModal {...defaultProps} />);

    const uplink = screen.getByLabelText('Uplink network') as HTMLSelectElement;
    expect(uplink.value).toBe('ClusterUserDefinedNetwork//localnet-a');

    // The user deliberately clears the uplink.
    fireEvent.change(uplink, { target: { value: '' } });
    expect(uplink.value).toBe('');

    // A poll tick: the hook returns a new array with the same contents.
    mockUseNetworkDefinitions.mockReturnValue(oneLocalNet());
    rerender(<NetworkGatewayCreateModal {...defaultProps} />);

    // The poll must not fight the user.
    expect(uplink.value).toBe('');
  });
});
