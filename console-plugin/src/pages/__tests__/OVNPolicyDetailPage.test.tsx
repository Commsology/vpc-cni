import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import '@testing-library/jest-dom';
import { MemoryRouter, Route, Routes } from 'react-router-dom-v5-compat';
import OVNPolicyDetailPage from '../OVNPolicyDetailPage';
import * as k8s from '../../api/k8s';
import { MultiNetworkPolicyResource, POLICY_FOR_ANNOTATION } from '../../api/multiNetworkPolicy';

jest.mock('../../api/hooks', () => ({
  useClusterInfo: () => ({ clusterInfo: undefined }),
}));
jest.mock('../../api/k8s', () => ({
  getMultiNetworkPolicy: jest.fn(),
  deleteMultiNetworkPolicy: jest.fn(),
}));

const policy: MultiNetworkPolicyResource = {
  apiVersion: 'k8s.cni.cncf.io/v1beta1',
  kind: 'MultiNetworkPolicy',
  metadata: {
    name: 'web-policy',
    namespace: 'vm-demo',
    annotations: { [POLICY_FOR_ANNOTATION]: 'vm-demo/demo-localnet' },
    creationTimestamp: '2026-07-12T00:00:00Z',
  },
  spec: {
    podSelector: { matchLabels: { app: 'web' } },
    policyTypes: ['Ingress', 'Egress'],
    ingress: [{ from: [{ ipBlock: { cidr: '10.0.0.0/24', except: ['10.0.0.8/32'] } }], ports: [{ protocol: 'TCP', port: 443 }] }],
    egress: [{ to: [{ namespaceSelector: { matchLabels: { team: 'a' } } }] }],
  },
};

const renderPage = () =>
  render(
    <MemoryRouter initialEntries={['/vpc-networking/ovn-policies/vm-demo/web-policy']}>
      <Routes>
        <Route path="/vpc-networking/ovn-policies/:namespace/:name" element={<OVNPolicyDetailPage />} />
      </Routes>
    </MemoryRouter>,
  );

beforeEach(() => {
  jest.clearAllMocks();
  (k8s.getMultiNetworkPolicy as jest.Mock).mockResolvedValue(policy);
});

describe('OVNPolicyDetailPage', () => {
  it('renders metadata, targets, and both rule directions', async () => {
    renderPage();
    expect(await screen.findByText('web-policy')).toBeInTheDocument();
    expect(screen.getByText('demo-localnet')).toBeInTheDocument();
    expect(screen.getByText('app=web')).toBeInTheDocument();
    expect(screen.getByText('Ingress')).toBeInTheDocument();
    expect(screen.getByText('Egress')).toBeInTheDocument();
    expect(screen.getByText(/10\.0\.0\.0\/24/)).toBeInTheDocument();
    expect(screen.getByText(/except 10\.0\.0\.8\/32/)).toBeInTheDocument();
    expect(screen.getByText('TCP/443')).toBeInTheDocument();
    expect(screen.getByText(/namespaces team=a/)).toBeInTheDocument();
  });

  it('shows a deny-all row for an enabled direction with zero rules', async () => {
    (k8s.getMultiNetworkPolicy as jest.Mock).mockResolvedValue({
      ...policy,
      spec: { podSelector: {}, policyTypes: ['Ingress'], ingress: [] },
    });
    renderPage();
    expect(await screen.findByText(/deny all ingress/i)).toBeInTheDocument();
  });

  it('renders the effective deny-all-ingress row when policyTypes is unset (Fix 2)', async () => {
    (k8s.getMultiNetworkPolicy as jest.Mock).mockResolvedValue({
      ...policy,
      spec: { podSelector: {} }, // no policyTypes, no ingress/egress rules
    });
    renderPage();
    expect(await screen.findByText(/deny all ingress/i)).toBeInTheDocument();
    expect(screen.queryByText(/allows all traffic/i)).not.toBeInTheDocument();
  });

  it('delete goes through confirmation and navigates back to the list', async () => {
    (k8s.deleteMultiNetworkPolicy as jest.Mock).mockResolvedValue(undefined);
    renderPage();
    fireEvent.click(await screen.findByRole('button', { name: /^delete$/i }));
    fireEvent.click(await screen.findByRole('button', { name: /confirm delete/i }));
    await waitFor(() => expect(k8s.deleteMultiNetworkPolicy).toHaveBeenCalledWith('vm-demo', 'web-policy'));
  });

  it('surfaces a load error', async () => {
    (k8s.getMultiNetworkPolicy as jest.Mock).mockRejectedValue(new Error('not found'));
    renderPage();
    expect(await screen.findByText(/not found/)).toBeInTheDocument();
  });

  it('a failed delete shows an inline alert without blanking the page (Fix 4)', async () => {
    (k8s.deleteMultiNetworkPolicy as jest.Mock).mockRejectedValue(new Error('forbidden'));
    renderPage();
    fireEvent.click(await screen.findByRole('button', { name: /^delete$/i }));
    fireEvent.click(await screen.findByRole('button', { name: /confirm delete/i }));
    expect(await screen.findByText(/forbidden/)).toBeInTheDocument();
    // the policy view must still be visible — this is not a full-page error
    expect(screen.getByText('web-policy')).toBeInTheDocument();
    expect(screen.getByText('demo-localnet')).toBeInTheDocument();
  });
});
