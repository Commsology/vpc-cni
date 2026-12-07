import React from 'react';
import { render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom-v5-compat';
import NetworkedVMsListPage from '../NetworkedVMsListPage';
import NetworkGatewaysListPage from '../NetworkGatewaysListPage';
import LoadBalancersListPage from '../LoadBalancersListPage';
import SiteVPNListPage from '../SiteVPNListPage';
import * as scope from '../../tenant/scope';

const vm = (ns: string, name: string) => ({ metadata: { namespace: ns, name }, status: {} });
const gw = (ns: string, name: string) => ({ name, namespace: ns, phase: 'Ready' });
const lb = (ns: string, name: string) => ({ metadata: { namespace: ns, name }, spec: { exposure: 'vpc', placement: {}, listeners: [], pools: [] }, status: {} });
const vpn = (ns: string, name: string) => ({ metadata: { namespace: ns, name }, spec: { connections: [] }, status: {} });

jest.mock('../../api/hooks', () => ({
  useClusterInfo: () => ({ clusterInfo: undefined }),
  useVPCVMs: () => ({ vpcVMs: [vm('blue-a', 'blue-vm'), vm('red-a', 'red-vm')], loading: false, error: null }),
  useNetworkGateways: () => ({ networkGateways: [gw('blue-a', 'blue-gw'), gw('red-a', 'red-gw')], loading: false, error: null, refetch: jest.fn() }),
  useLoadBalancers: () => ({ loadBalancers: [lb('blue-a', 'blue-lb'), lb('red-a', 'red-lb')], loading: false, error: null }),
  useNamespaces: () => ({ namespaces: [] }),
  useNetworkDefinitions: () => ({ networks: [], loading: false, error: null }),
  useSiteVPNs: () => ({ siteVPNs: [vpn('blue-a', 'blue-vpn'), vpn('red-a', 'red-vpn')], loading: false, error: null }),
}));
jest.mock('../../tenant/scope', () => ({
  ...jest.requireActual('../../tenant/scope'),
  useTenantScope: jest.fn(),
}));

function setScope(over: Partial<scope.TenantScope> = {}) {
  (scope.useTenantScope as jest.Mock).mockReturnValue({
    loading: false, isTenantUser: true, tenants: [], visible: [], selected: 'all',
    inScope: (ns: string) => ns === 'blue-a',
    canWrite: (ns: string) => ns === 'blue-a',
    canWriteAnywhere: true,
    quotaFor: () => ({ limit: undefined, used: 0, left: undefined }),
    ...over,
  });
}

const renderPage = (C: React.FC) => render(<MemoryRouter><C /></MemoryRouter>);

describe.each([
  ['Networked VMs', NetworkedVMsListPage, 'blue-vm', 'red-vm', /Create Networked VM/],
  ['Network Gateways', NetworkGatewaysListPage, 'blue-gw', 'red-gw', /Create Network Gateway/],
  ['Load balancers', LoadBalancersListPage, 'blue-lb', 'red-lb', /Create load balancer/],
])('%s list for a tenant user', (_name, Page, mine, other, createLabel) => {
  it('shows only what is in scope', () => {
    setScope();
    renderPage(Page as React.FC);
    expect(screen.getByText(mine as string)).toBeInTheDocument();
    expect(screen.queryByText(other as string)).not.toBeInTheDocument();
  });

  it('hides the create button from a viewer', () => {
    setScope({ canWriteAnywhere: false });
    renderPage(Page as React.FC);
    expect(screen.queryByRole('button', { name: createLabel as RegExp })).not.toBeInTheDocument();
  });

  it('keeps the create button for an admin', () => {
    setScope();
    renderPage(Page as React.FC);
    expect(screen.getByRole('button', { name: createLabel as RegExp })).toBeEnabled();
  });
});

describe('quota on the create buttons', () => {
  it('disables Create Networked VM, and says why, when no VM quota is left', () => {
    setScope({ quotaFor: (k) => (k === 'vms' ? { limit: 2, used: 2, left: 0 } : { limit: undefined, used: 0, left: undefined }) });
    renderPage(NetworkedVMsListPage);
    expect(screen.getByRole('button', { name: /Create Networked VM/ })).toBeDisabled();
    expect(screen.getByText(/no VM quota left \(2 of 2 used\)/i)).toBeInTheDocument();
  });

  it('shows what is left when there is some', () => {
    setScope({ quotaFor: (k) => (k === 'vms' ? { limit: 5, used: 2, left: 3 } : { limit: undefined, used: 0, left: undefined }) });
    renderPage(NetworkedVMsListPage);
    expect(screen.getByText(/VM quota: 2 of 5 used, 3 left/i)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /Create Networked VM/ })).toBeEnabled();
  });

  it('disables Create load balancer at a zero quota', () => {
    setScope({ quotaFor: (k) => (k === 'loadBalancers' ? { limit: 0, used: 0, left: 0 } : { limit: undefined, used: 0, left: undefined }) });
    renderPage(LoadBalancersListPage);
    expect(screen.getByRole('button', { name: /Create load balancer/ })).toBeDisabled();
  });
});

describe('Site VPNs for a tenant user', () => {
  it('shows only what is in scope', () => {
    setScope();
    renderPage(SiteVPNListPage);
    expect(screen.getByText('blue-vpn')).toBeInTheDocument();
    expect(screen.queryByText('red-vpn')).not.toBeInTheDocument();
  });
});

describe('the lists for a platform admin', () => {
  it('are not narrowed', () => {
    setScope({ isTenantUser: false, inScope: () => true, canWrite: () => true });
    renderPage(NetworkedVMsListPage);
    expect(screen.getByText('blue-vm')).toBeInTheDocument();
    expect(screen.getByText('red-vm')).toBeInTheDocument();
  });
});
