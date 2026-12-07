import React from 'react';
import { render, screen } from '@testing-library/react';
import SitesPage from '../SitesPage';

jest.mock('../../components/VPCNetworkingShell', () => ({ __esModule: true, default: ({ children }: any) => <div>{children}</div> }));

const dr = {
  metadata: { name: 'dr' },
  spec: { name: 'dr', state: 'Standby', epoch: 3, standbyMode: 'Warm' },
  status: {
    phase: 'Blocked',
    state: 'Standby',
    epoch: 3,
    networksReady: false,
    link: { healthy: true, deniedOwn: ['10.254.10.0/24'] },
    readiness: ['gateway app/gw1 is not ready: Waiting for the gateway router pod to become ready'],
    warnings: ['Zonal DR: both sites are in eu-de; a region loss takes out both sites'],
    gateways: [{ namespace: 'app', name: 'gw1', ready: false, held: 'Warm' }],
    lastActivation: { epoch: 2, time: '2026-10-27T08:00:00Z', seconds: 154 },
  },
};

let listed: any[] | null = [dr];
jest.mock('../../api/hooks', () => ({
  useSites: () => ({ sites: listed, loading: false, error: null, refetch: jest.fn() }),
}));
jest.mock('../../api/client', () => ({ apiClient: { activateSite: jest.fn(), deactivateSite: jest.fn() } }));

describe('SitesPage', () => {
  beforeEach(() => {
    listed = [dr];
  });

  it('shows the state, epoch, readiness, warnings and gateways of each site', () => {
    render(<SitesPage />);
    expect(screen.getByText('dr')).toBeInTheDocument();
    expect(screen.getAllByText('Standby').length).toBeGreaterThan(0);
    expect(screen.getByText('gateway app/gw1 is not ready: Waiting for the gateway router pod to become ready')).toBeInTheDocument();
    expect(screen.getByText('Zonal DR: both sites are in eu-de; a region loss takes out both sites')).toBeInTheDocument();
    expect(screen.getByText('app/gw1')).toBeInTheDocument();
    expect(screen.getByText('154 s')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Activate this site' })).toBeInTheDocument();
  });

  it('offers to stand down an Active site', () => {
    listed = [{ ...dr, spec: { ...dr.spec, state: 'Active' } }];
    render(<SitesPage />);
    expect(screen.getByRole('button', { name: 'Make this site Standby' })).toBeInTheDocument();
  });

  it('lists the public DNS names and whether each points here', () => {
    listed = [
      {
        ...dr,
        status: {
          ...dr.status,
          publicAddresses: [
            { name: 'app.example.com', type: 'A', address: '150.240.1.7', applied: true },
            { name: 'api.example.com', type: 'CNAME', address: 'lb.example.net', applied: false },
          ],
        },
      },
    ];
    render(<SitesPage />);
    expect(screen.getByText('Public names')).toBeInTheDocument();
    expect(screen.getByText('app.example.com')).toBeInTheDocument();
    expect(screen.getByText('lb.example.net')).toBeInTheDocument();
    expect(screen.getByText('Points here')).toBeInTheDocument();
    expect(screen.getByText('Not yet')).toBeInTheDocument();
  });

  it('says the cluster runs as a single site when there is no VPCSite', () => {
    listed = [];
    render(<SitesPage />);
    expect(screen.getByText('No VPCSite on this cluster. This cluster runs as a single site.')).toBeInTheDocument();
  });
});
