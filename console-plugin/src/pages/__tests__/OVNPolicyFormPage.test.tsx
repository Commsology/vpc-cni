import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import '@testing-library/jest-dom';
import { MemoryRouter, Route, Routes } from 'react-router-dom-v5-compat';
import OVNPolicyFormPage from '../OVNPolicyFormPage';
import * as k8s from '../../api/k8s';
import { MultiNetworkPolicyResource, POLICY_FOR_ANNOTATION } from '../../api/multiNetworkPolicy';

jest.mock('../../api/hooks', () => ({
  useClusterInfo: () => ({ clusterInfo: undefined }),
  useNamespaces: () => ({ namespaces: [{ name: 'vm-demo' }, { name: 'default' }], loading: false, error: null }),
  useNetworkDefinitions: () => ({
    networks: [{ name: 'demo-localnet' }, { name: 'l2-web' }],
    loading: false,
    error: null,
    refetch: jest.fn(),
  }),
}));
jest.mock('../../api/k8s', () => ({
  getMultiNetworkPolicy: jest.fn(),
  createMultiNetworkPolicy: jest.fn(),
  updateMultiNetworkPolicy: jest.fn(),
}));

const renderCreate = () =>
  render(
    <MemoryRouter initialEntries={['/vpc-networking/ovn-policies/~new']}>
      <Routes>
        <Route path="/vpc-networking/ovn-policies/~new" element={<OVNPolicyFormPage />} />
      </Routes>
    </MemoryRouter>,
  );

const renderEdit = () =>
  render(
    <MemoryRouter initialEntries={['/vpc-networking/ovn-policies/vm-demo/web-policy/edit']}>
      <Routes>
        <Route path="/vpc-networking/ovn-policies/:namespace/:name/edit" element={<OVNPolicyFormPage />} />
      </Routes>
    </MemoryRouter>,
  );

beforeEach(() => jest.clearAllMocks());

describe('OVNPolicyFormPage create', () => {
  it('submits a built policy for a valid form', async () => {
    (k8s.createMultiNetworkPolicy as jest.Mock).mockResolvedValue({});
    renderCreate();
    fireEvent.change(screen.getByLabelText(/^name$/i), { target: { value: 'web-policy' } });
    fireEvent.change(screen.getByLabelText(/namespace/i), { target: { value: 'vm-demo' } });
    fireEvent.click(screen.getByLabelText('demo-localnet')); // network checkbox
    fireEvent.click(screen.getByRole('button', { name: /^create$/i }));
    await waitFor(() => expect(k8s.createMultiNetworkPolicy).toHaveBeenCalled());
    const created = (k8s.createMultiNetworkPolicy as jest.Mock).mock.calls[0][0] as MultiNetworkPolicyResource;
    expect(created.metadata.annotations![POLICY_FOR_ANNOTATION]).toBe('vm-demo/demo-localnet');
    expect(created.metadata.name).toBe('web-policy');
  });

  it('shows a validation error instead of submitting an invalid form', async () => {
    renderCreate();
    fireEvent.change(screen.getByLabelText(/^name$/i), { target: { value: 'Bad_Name' } });
    fireEvent.click(screen.getByRole('button', { name: /^create$/i }));
    expect(await screen.findByText(/DNS-1123/)).toBeInTheDocument();
    expect(k8s.createMultiNetworkPolicy).not.toHaveBeenCalled();
  });

  it('deny-all hint appears when a direction is enabled with no rules', async () => {
    renderCreate();
    fireEvent.click(screen.getByLabelText(/ingress rules/i)); // enable ingress section
    expect(await screen.findByText(/deny all ingress/i)).toBeInTheDocument();
  });

  it('gives each rule row unique field ids so a second rule does not collide with the first (Fix 5)', async () => {
    renderCreate();
    fireEvent.click(screen.getByLabelText(/ingress rules/i)); // enable ingress section
    fireEvent.click(await screen.findByRole('button', { name: /add ingress rule/i }));
    fireEvent.click(screen.getByRole('button', { name: /add ingress rule/i }));
    const ports = screen.getAllByPlaceholderText(/TCP\/443/i);
    expect(ports).toHaveLength(2);
    const ids = ports.map((el) => el.id);
    expect(new Set(ids).size).toBe(2);
    expect(ids[0]).toBe('Ingress-0-ports');
    expect(ids[1]).toBe('Ingress-1-ports');
  });

  it('surfaces server errors verbatim', async () => {
    (k8s.createMultiNetworkPolicy as jest.Mock).mockRejectedValue(new Error('admission webhook denied'));
    renderCreate();
    fireEvent.change(screen.getByLabelText(/^name$/i), { target: { value: 'web-policy' } });
    fireEvent.change(screen.getByLabelText(/namespace/i), { target: { value: 'vm-demo' } });
    fireEvent.click(screen.getByLabelText('demo-localnet'));
    fireEvent.click(screen.getByRole('button', { name: /^create$/i }));
    expect(await screen.findByText(/admission webhook denied/)).toBeInTheDocument();
  });
});

describe('OVNPolicyFormPage edit', () => {
  const existing: MultiNetworkPolicyResource = {
    apiVersion: 'k8s.cni.cncf.io/v1beta1',
    kind: 'MultiNetworkPolicy',
    metadata: {
      name: 'web-policy',
      namespace: 'vm-demo',
      resourceVersion: '42',
      annotations: { [POLICY_FOR_ANNOTATION]: 'vm-demo/demo-localnet', keep: 'me' },
    },
    spec: { podSelector: {}, policyTypes: ['Ingress'], ingress: [] },
  };

  it('uses plain language for multi-value field labels (no "CSV" jargon)', async () => {
    (k8s.getMultiNetworkPolicy as jest.Mock).mockResolvedValue(existing);
    renderEdit();
    expect(
      await screen.findByText(/pod selector \(comma-separated key=value labels; empty = all pods on the networks\)/i),
    ).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /add ingress rule/i }));
    fireEvent.change(screen.getByLabelText(/from peer/i), { target: { value: 'ipBlock' } });
    expect(screen.getByText(/exclude cidrs \(optional, comma-separated\)/i)).toBeInTheDocument();
    expect(screen.getByText(/ports \(comma-separated protocol\/port; empty = all ports\)/i)).toBeInTheDocument();
    expect(screen.queryByText(/CSV/)).not.toBeInTheDocument();
  });

  it('renders the immutable name and namespace as read-only inputs, not disabled controls', async () => {
    (k8s.getMultiNetworkPolicy as jest.Mock).mockResolvedValue(existing);
    renderEdit();
    const name = (await screen.findByLabelText('Name')) as HTMLInputElement;
    // Disabled PatternFly inputs keep a light-gray background on the dark
    // console theme; readOnlyVariant renders theme-correct styling.
    expect(name).toHaveAttribute('readonly');
    expect(name).not.toBeDisabled();
    const namespace = screen.getByLabelText('Namespace') as HTMLInputElement;
    expect(namespace.tagName).toBe('INPUT');
    expect(namespace).toHaveAttribute('readonly');
    expect(namespace).toHaveValue('vm-demo');
  });

  it('prefills from the existing policy and updates preserving resourceVersion + foreign annotations', async () => {
    (k8s.getMultiNetworkPolicy as jest.Mock).mockResolvedValue(existing);
    (k8s.updateMultiNetworkPolicy as jest.Mock).mockResolvedValue({});
    renderEdit();
    expect(await screen.findByDisplayValue('web-policy')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /^save$/i }));
    await waitFor(() => expect(k8s.updateMultiNetworkPolicy).toHaveBeenCalled());
    const updated = (k8s.updateMultiNetworkPolicy as jest.Mock).mock.calls[0][0] as MultiNetworkPolicyResource;
    expect(updated.metadata.resourceVersion).toBe('42');
    expect(updated.metadata.annotations!.keep).toBe('me');
    expect(updated.metadata.annotations![POLICY_FOR_ANNOTATION]).toBe('vm-demo/demo-localnet');
  });

  it('warns when editing a policy the guided form cannot fully represent (Fix 3)', async () => {
    const lossy: MultiNetworkPolicyResource = {
      ...existing,
      spec: {
        podSelector: {},
        policyTypes: ['Ingress'],
        ingress: [{ from: [{ ipBlock: { cidr: '10.0.0.0/24' } }, { ipBlock: { cidr: '10.0.1.0/24' } }] }],
      },
    };
    (k8s.getMultiNetworkPolicy as jest.Mock).mockResolvedValue(lossy);
    renderEdit();
    expect(await screen.findByText(/features the guided form cannot edit/i)).toBeInTheDocument();
    expect(screen.getByText(/more than one peer/i)).toBeInTheDocument();
    expect(screen.getByText(/saving will rewrite the policy without them/i)).toBeInTheDocument();
  });

  it('does not warn when editing a form-authored policy', async () => {
    (k8s.getMultiNetworkPolicy as jest.Mock).mockResolvedValue(existing);
    renderEdit();
    await screen.findByDisplayValue('web-policy');
    expect(screen.queryByText(/features the guided form cannot edit/i)).not.toBeInTheDocument();
  });

  it('preserves cross-namespace policy-for entries when editing', async () => {
    const withForeign: MultiNetworkPolicyResource = {
      apiVersion: 'k8s.cni.cncf.io/v1beta1',
      kind: 'MultiNetworkPolicy',
      metadata: {
        name: 'web-policy',
        namespace: 'vm-demo',
        resourceVersion: '42',
        annotations: { [POLICY_FOR_ANNOTATION]: 'vm-demo/demo-localnet,other-ns/foreign-net' },
      },
      spec: { podSelector: {}, policyTypes: ['Ingress'], ingress: [] },
    };
    (k8s.getMultiNetworkPolicy as jest.Mock).mockResolvedValue(withForeign);
    (k8s.updateMultiNetworkPolicy as jest.Mock).mockResolvedValue({});
    renderEdit();
    expect(await screen.findByDisplayValue('web-policy')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /^save$/i }));
    await waitFor(() => expect(k8s.updateMultiNetworkPolicy).toHaveBeenCalled());
    const updated = (k8s.updateMultiNetworkPolicy as jest.Mock).mock.calls[0][0] as MultiNetworkPolicyResource;
    expect(updated.metadata.annotations![POLICY_FOR_ANNOTATION]).toBe('vm-demo/demo-localnet,other-ns/foreign-net');
  });
});
