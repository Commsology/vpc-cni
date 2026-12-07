import React from 'react';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react';
import '@testing-library/jest-dom';
import { MemoryRouter } from 'react-router-dom-v5-compat';
import { useAccessReview } from '@openshift-console/dynamic-plugin-sdk';
import OVNPoliciesListPage from '../OVNPoliciesListPage';
import * as k8s from '../../api/k8s';
import { MultiNetworkPolicyResource, POLICY_FOR_ANNOTATION } from '../../api/multiNetworkPolicy';

jest.mock('../../api/hooks', () => ({
  useClusterInfo: () => ({ clusterInfo: undefined }),
}));
jest.mock('../../api/k8s', () => ({
  listMultiNetworkPolicies: jest.fn(),
  deleteMultiNetworkPolicy: jest.fn(),
  isCrdMissingError: jest.requireActual('../../api/k8s').isCrdMissingError,
  enableMultiNetworkPolicy: jest.fn(),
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
  spec: { podSelector: { matchLabels: { app: 'web' } }, policyTypes: ['Ingress'], ingress: [{}] },
};

const renderPage = () =>
  render(
    <MemoryRouter initialEntries={['/vpc-networking/ovn-policies']}>
      <OVNPoliciesListPage />
    </MemoryRouter>,
  );

beforeEach(() => jest.clearAllMocks());

describe('OVNPoliciesListPage', () => {
  it('lists policies with their target networks', async () => {
    (k8s.listMultiNetworkPolicies as jest.Mock).mockResolvedValue([policy]);
    renderPage();
    expect(await screen.findByText('web-policy')).toBeInTheDocument();
    expect(screen.getByText('demo-localnet')).toBeInTheDocument();
    expect(screen.getByText('app=web')).toBeInTheDocument();
  });

  it('shows effective ingress rule count when policyTypes is unset (Fix 2)', async () => {
    const noTypesPolicy: MultiNetworkPolicyResource = {
      ...policy,
      metadata: { ...policy.metadata, name: 'no-types-policy' },
      spec: { podSelector: {}, ingress: [{}, {}] }, // no policyTypes; two ingress rules
    };
    (k8s.listMultiNetworkPolicies as jest.Mock).mockResolvedValue([noTypesPolicy]);
    renderPage();
    expect(await screen.findByText('no-types-policy')).toBeInTheDocument();
    const row = screen.getByText('no-types-policy').closest('tr')!;
    const cells = within(row).getAllByRole('cell').map((c) => c.textContent);
    expect(cells[4]).toBe('2'); // ingress rule count
    expect(cells[5]).toBe('—'); // egress: no egress rules → not enforced
  });

  it('shows the disabled empty state with an Enable button on CRD-missing 404', async () => {
    (k8s.listMultiNetworkPolicies as jest.Mock).mockRejectedValue({ response: { status: 404 } });
    renderPage();
    expect(await screen.findByText(/disabled on this cluster/i)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /enable multi-network policy/i })).toBeInTheDocument();
  });

  it('hides the Enable button without update access on the operator config', async () => {
    (useAccessReview as jest.Mock).mockReturnValue([false, false]);
    (k8s.listMultiNetworkPolicies as jest.Mock).mockRejectedValue({ response: { status: 404 } });
    renderPage();
    expect(await screen.findByText(/disabled on this cluster/i)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /enable multi-network policy/i })).not.toBeInTheDocument();
    (useAccessReview as jest.Mock).mockReturnValue([true, false]);
  });

  it('Enable flows through the confirmation modal to enableMultiNetworkPolicy', async () => {
    (k8s.listMultiNetworkPolicies as jest.Mock).mockRejectedValue({ response: { status: 404 } });
    (k8s.enableMultiNetworkPolicy as jest.Mock).mockResolvedValue(undefined);
    renderPage();
    fireEvent.click(await screen.findByRole('button', { name: /enable multi-network policy/i }));
    fireEvent.click(await screen.findByRole('button', { name: /^enable$/i })); // modal confirm
    await waitFor(() => expect(k8s.enableMultiNetworkPolicy).toHaveBeenCalled());
  });

  it('delete flows through its confirmation modal', async () => {
    (k8s.listMultiNetworkPolicies as jest.Mock).mockResolvedValue([policy]);
    (k8s.deleteMultiNetworkPolicy as jest.Mock).mockResolvedValue(undefined);
    renderPage();
    fireEvent.click(await screen.findByRole('button', { name: /delete web-policy/i }));
    fireEvent.click(await screen.findByRole('button', { name: /^delete$/i })); // modal confirm
    await waitFor(() => expect(k8s.deleteMultiNetworkPolicy).toHaveBeenCalledWith('vm-demo', 'web-policy'));
  });

  it('surfaces non-404 errors as an alert', async () => {
    (k8s.listMultiNetworkPolicies as jest.Mock).mockRejectedValue(new Error('forbidden'));
    renderPage();
    expect(await screen.findByText(/forbidden/)).toBeInTheDocument();
  });
});
