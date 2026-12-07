import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import NetworkCreationWizard from '../NetworkCreationWizard';
import { NetworkCombination } from '../../api/types';
import { apiClient } from '../../api/client';

const localNetSecondary: NetworkCombination = {
  id: 'localnet-cudn-secondary',
  topology: 'LocalNet',
  scope: 'ClusterUserDefinedNetwork',
  role: 'Secondary',
  tier: 'recommended',
  ip_mode: 'static_reserved',
  label: 'LocalNet Secondary',
  description: 'VPC-routable secondary network',
  ip_mode_description: 'Static reserved IP',
  requires_vpc: true,
};

const layer2Secondary: NetworkCombination = {
  id: 'layer2-cudn-secondary',
  topology: 'Layer2',
  scope: 'ClusterUserDefinedNetwork',
  role: 'Secondary',
  tier: 'recommended',
  ip_mode: 'dhcp',
  label: 'Layer2 Secondary',
  description: 'Cluster-internal secondary network',
  ip_mode_description: 'DHCP',
  requires_vpc: false,
};

const mockUseSubnets = jest.fn();
const mockUseClusterInfo = jest.fn();

jest.mock('../../api/hooks', () => ({
  useNetworkTypes: () => ({
    networkTypes: { topologies: ['LocalNet', 'Layer2'], scopes: [], roles: [], combinations: [localNetSecondary, layer2Secondary] },
    loading: false,
    error: null,
  }),
  useVPCs: () => ({ vpcs: [{ id: 'vpc-1', name: 'my-vpc' }], loading: false, error: null }),
  useZones: () => ({ zones: [{ name: 'us-south-1' }], loading: false, error: null }),
  useSecurityGroups: () => ({ securityGroups: [], loading: false, error: null }),
  useNetworkACLs: () => ({ networkAcls: [], loading: false, error: null }),
  useClusterInfo: () => mockUseClusterInfo(),
  usePublicGateways: () => ({ publicGateways: [], loading: false, error: null }),
  useAddressPrefixes: () => ({ addressPrefixes: [], loading: false, error: null }),
  useNetworkGateways: () => ({ networkGateways: [], loading: false, error: null }),
  useSubnets: () => mockUseSubnets(),
}));

jest.mock('../../api/client', () => ({
  apiClient: {
    createCUDN: jest.fn(),
    createUDN: jest.fn(),
    listCUDNs: jest.fn().mockResolvedValue({ data: [] }),
    listUDNs: jest.fn().mockResolvedValue({ data: [] }),
    listNamespaces: jest.fn().mockResolvedValue({ data: [{ name: 'team-a', hasPrimaryLabel: false }] }),
    createNamespace: jest.fn(),
    createAddressPrefix: jest.fn(),
    createNetworkGateway: jest.fn(),
    addNetworkToGateway: jest.fn(),
  },
}));

describe('NetworkCreationWizard', () => {
  const defaultProps = {
    isOpen: true,
    onClose: jest.fn(),
    onCreated: jest.fn(),
  };

  beforeEach(() => {
    mockUseSubnets.mockReset();
    mockUseClusterInfo.mockReset();
    mockUseClusterInfo.mockReturnValue({ clusterInfo: null, isROVS: false });
    mockUseSubnets.mockReturnValue({ subnets: [], loading: false, error: null });
  });

  it('renders the wizard modal when isOpen is true', () => {
    render(<NetworkCreationWizard {...defaultProps} />);
    expect(screen.getByText('Create Network')).toBeInTheDocument();
  });

  it('lets you select LocalNet on a ROVS cluster, with no "coming soon" gating', () => {
    mockUseClusterInfo.mockReturnValue({ clusterInfo: { clusterMode: 'rovs' }, isROVS: true });
    render(<NetworkCreationWizard {...defaultProps} />);
    expect(screen.queryByText('Coming soon')).not.toBeInTheDocument();
    expect(screen.queryByText(/Requires ROVS platform API/)).not.toBeInTheDocument();
    fireEvent.click(screen.getByTestId('path-localnet'));
    expect(screen.getByRole('button', { name: 'Next' })).toBeEnabled();
  });

  it('does not render when isOpen is false', () => {
    const { container } = render(
      <NetworkCreationWizard isOpen={false} onClose={jest.fn()} onCreated={jest.fn()} />
    );
    expect(container.innerHTML).toBe('');
  });

  it('validates network name with correct regex pattern', () => {
    // The regex used in the component: /^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/
    const nameRegex = /^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/;

    // Valid names
    expect(nameRegex.test('my-network')).toBe(true);
    expect(nameRegex.test('a')).toBe(true);
    expect(nameRegex.test('network123')).toBe(true);
    expect(nameRegex.test('a-b-c')).toBe(true);

    // Invalid names
    expect(nameRegex.test('')).toBe(false);
    expect(nameRegex.test('-starts-with-dash')).toBe(false);
    expect(nameRegex.test('ends-with-dash-')).toBe(false);
    expect(nameRegex.test('UPPERCASE')).toBe(false);
    expect(nameRegex.test('has spaces')).toBe(false);
    expect(nameRegex.test('has_underscore')).toBe(false);
  });

  it('warns (without blocking Next) when the create-subnet CIDR overlaps an existing subnet', async () => {
    mockUseSubnets.mockReturnValue({
      subnets: [{ id: 'subnet-1', name: 'existing-subnet', ipv4CidrBlock: '10.240.0.0/24', vpc: { id: 'vpc-1' }, zone: { id: 'us-south-1' } }],
      loading: false,
      error: null,
    });

    render(<NetworkCreationWizard {...defaultProps} />);

    // Step 1: pick the LocalNet path (requires_vpc combination)
    fireEvent.click(screen.getByTestId('path-localnet'));
    fireEvent.click(screen.getByRole('button', { name: 'Next' }));

    // Step 2: Name & Namespace
    fireEvent.change(screen.getByPlaceholderText('my-network'), { target: { value: 'my-net' } });
    fireEvent.click(await screen.findByLabelText('team-a'));
    fireEvent.click(screen.getByRole('button', { name: 'Next' }));

    // Step 3: VPC Configuration — VPC/zone/VLAN required for the button to be enabled,
    // but the overlap warning must not depend on that.
    fireEvent.change(document.getElementById('vpc-select') as Element, { target: { value: 'vpc-1' } });
    fireEvent.change(document.getElementById('zone-select') as Element, { target: { value: 'us-south-1' } });
    fireEvent.change(screen.getByPlaceholderText('10.240.0.0/24'), { target: { value: '10.240.0.128/25' } });
    fireEvent.change(screen.getByPlaceholderText(/e\.g\. \d+/), { target: { value: '150' } });

    expect(
      screen.getByText(/Overlaps subnet "existing-subnet" \(10.240.0.0\/24\)/),
    ).toBeInTheDocument();
    expect(screen.getByText(/To reuse it, choose/)).toBeInTheDocument();

    // Non-blocking: Next must still be enabled since all other Step 3 fields are valid.
    expect(screen.getByRole('button', { name: 'Next' })).not.toBeDisabled();
  });

  it('blocks the gateway step when the router address is not valid CIDR notation', async () => {
    render(<NetworkCreationWizard {...defaultProps} />);

    // Step 1: pick the Layer 2 path, which surfaces the Gateway step
    fireEvent.click(screen.getByTestId('path-layer2'));
    fireEvent.click(screen.getByRole('button', { name: 'Next' }));

    // Step 2: Name & Namespace (Layer2 Secondary CUDN doesn't require a CIDR here)
    fireEvent.change(screen.getByPlaceholderText('my-network'), { target: { value: 'my-l2-net' } });
    fireEvent.click(await screen.findByLabelText('team-a'));
    fireEvent.click(screen.getByRole('button', { name: 'Next' }));

    // Step: Gateway — choose "New Gateway", Router mode (default), fill in required fields
    fireEvent.click(screen.getByText('New Gateway'));
    fireEvent.change(screen.getByPlaceholderText('my-gateway'), { target: { value: 'my-gw' } });

    // Router address left invalid (not CIDR notation) — Next must be disabled
    fireEvent.change(screen.getByPlaceholderText('10.222.0.1/24'), { target: { value: '10.222.0.1' } });
    expect(screen.getByRole('button', { name: 'Next' })).toBeDisabled();
    expect(
      screen.getByText("Enter the router's address in CIDR notation, e.g. 10.240.64.1/24."),
    ).toBeInTheDocument();

    // Fixing the router address to valid CIDR notation unblocks Next
    fireEvent.change(screen.getByPlaceholderText('10.222.0.1/24'), { target: { value: '10.222.0.1/24' } });
    expect(screen.getByRole('button', { name: 'Next' })).not.toBeDisabled();
  });

  const toStep2 = () => {
    render(<NetworkCreationWizard {...defaultProps} />);
    fireEvent.click(screen.getByTestId('path-layer2'));
    fireEvent.click(screen.getByRole('button', { name: 'Next' }));
    fireEvent.change(screen.getByPlaceholderText('my-network'), { target: { value: 'my-l2-net' } });
  };

  it('requires at least one target namespace for a cluster network', async () => {
    toStep2();
    expect(screen.getByRole('button', { name: 'Next' })).toBeDisabled();
    expect(screen.getByText('Select at least one namespace.')).toBeInTheDocument();
    expect(screen.queryByText(/ALL namespaces/i)).not.toBeInTheDocument();

    fireEvent.click(await screen.findByLabelText('team-a'));
    expect(screen.getByRole('button', { name: 'Next' })).toBeEnabled();
  });

  const toReview = async () => {
    toStep2();
    fireEvent.click(await screen.findByLabelText('team-a'));
    fireEvent.click(screen.getByRole('button', { name: 'Next' }));
    // Gateway step: keep the default (no gateway) and move on
    fireEvent.click(screen.getByRole('button', { name: 'Next' }));
  };

  it('review step lists the selected namespaces', async () => {
    await toReview();
    expect(screen.getByText('team-a')).toBeInTheDocument();
    expect(screen.queryByText('All namespaces')).not.toBeInTheDocument();
  });

  it('request always carries target_namespaces for a cluster network', async () => {
    (apiClient.createCUDN as jest.Mock).mockResolvedValue({ data: {} });
    await toReview();
    fireEvent.click(screen.getByRole('button', { name: /^Create/ }));
    await waitFor(() => expect(apiClient.createCUDN).toHaveBeenCalled());
    expect((apiClient.createCUDN as jest.Mock).mock.calls[0][0]).toEqual(
      expect.objectContaining({ target_namespaces: ['team-a'] }),
    );
  });
});
