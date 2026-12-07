import React from 'react';
import { render, screen, waitFor } from '@testing-library/react';
import NetworkedVMCreatePage from '../NetworkedVMCreatePage';
import * as scope from '../../tenant/scope';

jest.mock('react-router-dom-v5-compat', () => ({
  useNavigate: () => jest.fn(),
  useLocation: () => ({ pathname: '/vpc-networking/networked-vms' }),
}));
jest.mock('../../api/hooks', () => ({
  useNetworkDefinitions: () => ({
    networks: [{ name: 'platform-net', kind: 'ClusterUserDefinedNetwork', namespace: '' }],
    loading: false,
  }),
  useNamespaces: () => ({ namespaces: [{ name: 'blue-a' }] }),
  useClusterInfo: () => ({ clusterInfo: null }),
}));
jest.mock('../../api/k8s', () => ({
  listDataSources: jest.fn().mockResolvedValue([{ metadata: { name: 'fedora' } }]),
  listStorageClasses: jest.fn().mockResolvedValue([]),
  nadExists: jest.fn().mockResolvedValue(true),
}));
jest.mock('../../api/client', () => ({ __esModule: true, default: { createVPCVM: jest.fn() } }));
jest.mock('../../tenant/scope', () => ({ ...jest.requireActual('../../tenant/scope'), useTenantScope: jest.fn() }));

const base = {
  loading: false, tenants: [], selected: 'all', inScope: () => true, canWrite: () => true, canWriteAnywhere: true,
  quotaFor: () => ({ limit: undefined, used: 0, left: undefined }),
};

describe('NetworkedVMCreatePage network choices', () => {
  it('offers a tenant user only the networks the tenant may use', async () => {
    (scope.useTenantScope as jest.Mock).mockReturnValue({
      ...base, isTenantUser: true,
      visible: [{ name: 'blue', role: 'admin', namespaces: ['blue-a'], allow: { networks: ['net-1'], sharedNetworks: ['common'] }, quota: {}, used: {} }],
    });
    render(<NetworkedVMCreatePage />);
    await waitFor(() => expect(screen.getByRole('option', { name: 'net-1' })).toBeInTheDocument());
    expect(screen.getByRole('option', { name: 'common' })).toBeInTheDocument();
    expect(screen.queryByRole('option', { name: 'platform-net' })).not.toBeInTheDocument();
  });

  it('leaves a platform admin with every network', async () => {
    (scope.useTenantScope as jest.Mock).mockReturnValue({ ...base, isTenantUser: false, visible: [] });
    render(<NetworkedVMCreatePage />);
    await waitFor(() => expect(screen.getByRole('option', { name: 'platform-net' })).toBeInTheDocument());
  });
});
