import React from 'react';
import { render, screen } from '@testing-library/react';
import VNIsListPage from '../VNIsListPage';

jest.mock('react-router-dom-v5-compat', () => ({ useNavigate: () => jest.fn(), Link: ({ children }: any) => <a>{children}</a> }));
jest.mock('../../components/VPCNetworkingShell', () => ({ __esModule: true, default: ({ children }: any) => <div>{children}</div> }));
jest.mock('../../api/hooks', () => ({
  useClusterInfo: () => ({
    clusterInfo: { clusterMode: 'rovs', features: { vniManagement: false } },
    loading: false,
    isROVS: true,
  }),
  useVNIs: () => ({
    vnis: [{ id: 'vni-1', name: 'vm1-vni', subnet: { name: 'sn' }, primaryIp: { address: '10.0.0.5' }, status: 'stable' }],
    loading: false,
    error: null,
  }),
}));

describe('VNIsListPage on a ROVS cluster', () => {
  it('renders the VNI list, not a placeholder', () => {
    render(<VNIsListPage />);
    expect(screen.queryByText('Coming Soon')).not.toBeInTheDocument();
    expect(screen.getByText('vm1-vni')).toBeInTheDocument();
  });
});
