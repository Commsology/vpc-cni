import React from 'react';
import { render, screen } from '@testing-library/react';
import NetworksListPage from '../NetworksListPage';

const mockUseNetworkDefinitions = jest.fn(() => ({
  networks: [] as unknown[],
  loading: false,
  error: null,
  refetch: jest.fn(),
}));

jest.mock('../../api/hooks', () => ({
  useNetworkDefinitions: () => mockUseNetworkDefinitions(),
  useNetworkTypes: () => ({ networkTypes: null, loading: false, error: null }),
  useVPCs: () => ({ vpcs: [], loading: false, error: null }),
  useZones: () => ({ zones: [], loading: false, error: null }),
  useSecurityGroups: () => ({ securityGroups: [], loading: false, error: null }),
  useNetworkACLs: () => ({ networkAcls: [], loading: false, error: null }),
  useClusterInfo: () => ({ clusterInfo: null, isROVS: false }),
  usePublicGateways: () => ({ publicGateways: [], loading: false, error: null }),
  useAddressPrefixes: () => ({ addressPrefixes: [], loading: false, error: null }),
  useNetworkGateways: () => ({ networkGateways: [], loading: false, error: null }),
  useSubnets: () => ({ subnets: [], loading: false, error: null }),
  useNamespaces: () => ({ namespaces: [{ name: 'default' }] }),
}));

jest.mock('../../api/client', () => ({
  apiClient: {
    createCUDN: jest.fn(),
    createUDN: jest.fn(),
    listCUDNs: jest.fn().mockResolvedValue({ data: [] }),
    listUDNs: jest.fn().mockResolvedValue({ data: [] }),
    listNamespaces: jest.fn().mockResolvedValue({ data: [] }),
    createNamespace: jest.fn(),
    createAddressPrefix: jest.fn(),
    createNetworkGateway: jest.fn(),
    addNetworkToGateway: jest.fn(),
  },
}));

jest.mock('react-router-dom-v5-compat', () => ({
  useNavigate: () => jest.fn(),
  useLocation: () => ({ pathname: '/vpc-networking/networks' }),
}));

describe('NetworksListPage', () => {
  afterEach(() => {
    mockUseNetworkDefinitions.mockReset();
    mockUseNetworkDefinitions.mockReturnValue({
      networks: [],
      loading: false,
      error: null,
      refetch: jest.fn(),
    });
  });

  it('renders "Networks" heading', () => {
    render(<NetworksListPage />);
    expect(screen.getByText('Networks')).toBeInTheDocument();
  });

  it('shows "Create Network" button', () => {
    render(<NetworksListPage />);
    expect(screen.getByText('Create Network')).toBeInTheDocument();
  });

  it('shows empty state when no networks exist', () => {
    render(<NetworksListPage />);
    expect(screen.getByText('No networks found')).toBeInTheDocument();
  });

  it('renders the trimmed column set with CIDR and no Tier column', () => {
    mockUseNetworkDefinitions.mockReturnValue({
      networks: [
        {
          name: 'test-localnet',
          kind: 'ClusterUserDefinedNetwork',
          topology: 'LocalNet',
          role: 'Secondary',
          tier: 'gold',
          cidr: '172.16.10.0/24',
          subnet_name: 'test-subnet',
          readiness: undefined,
        },
      ],
      loading: false,
      error: null,
      refetch: jest.fn(),
    });
    render(<NetworksListPage />);
    expect(screen.getByText('CIDR')).toBeInTheDocument();
    expect(screen.getByText('172.16.10.0/24')).toBeInTheDocument();
    expect(screen.queryByText('Tier')).toBeNull();
  });
});
