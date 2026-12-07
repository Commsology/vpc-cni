import React from 'react';
import { render, screen, fireEvent, act, waitFor } from '@testing-library/react';
import '@testing-library/jest-dom';
import FirewallPolicyFormPage from '../FirewallPolicyFormPage';
import * as k8s from '../../api/k8s';

const navigate = jest.fn();
let params: Record<string, string> = {};
jest.mock('react-router-dom-v5-compat', () => ({
  useNavigate: () => navigate,
  useParams: () => params,
}));
jest.mock('../../components/VPCNetworkingShell', () => ({ __esModule: true, default: ({ children }: any) => <div>{children}</div> }));
jest.mock('../../api/hooks', () => ({
  useWorkloadGroups: () => ({
    groups: [{ metadata: { name: 'web' } }, { metadata: { name: 'db' } }],
    loading: false,
    error: null,
    refetch: jest.fn(),
  }),
}));
jest.mock('../../api/k8s', () => ({
  getFirewallPolicy: jest.fn(),
  createFirewallPolicy: jest.fn(),
  updateFirewallPolicy: jest.fn(),
}));
const previewFirewallPolicy = jest.fn();
jest.mock('../../api/client', () => ({
  __esModule: true,
  default: { previewFirewallPolicy: (...a: unknown[]) => previewFirewallPolicy(...a) },
}));

const okPreview = {
  data: {
    rules: [
      {
        rule: 'allow-web',
        layers: [{ layer: 'OVN', network: 'vlan250', why: 'Group web is expanded to 2 addresses' }],
        waiting: ['vm-demo/new-vm'],
      },
    ],
    objects: { added: 2, changed: 1, removed: 0 },
  },
};

const flush = async () => {
  await act(async () => {
    jest.advanceTimersByTime(500);
  });
};

beforeEach(() => {
  jest.useFakeTimers();
  jest.clearAllMocks();
  params = {};
  previewFirewallPolicy.mockResolvedValue(okPreview);
  (k8s.createFirewallPolicy as jest.Mock).mockResolvedValue({});
  (k8s.updateFirewallPolicy as jest.Mock).mockResolvedValue({});
});
afterEach(() => jest.useRealTimers());

const fillBasics = () => {
  fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'web-policy' } });
  fireEvent.click(screen.getByLabelText('Applies to web'));
};

const addRule = (name = 'allow-web') => {
  fireEvent.click(screen.getByRole('button', { name: /add rule/i }));
  fireEvent.change(screen.getByLabelText('Rule 1 name'), { target: { value: name } });
};

describe('FirewallPolicyFormPage', () => {
  it('says that Reject, FQDN and L7 rules are not offered', () => {
    render(<FirewallPolicyFormPage />);
    expect(screen.getByText(/reject, fqdn and layer 7 rules are not offered/i)).toBeInTheDocument();
  });

  it('calls the preview 500 ms after the last change, and shows it', async () => {
    render(<FirewallPolicyFormPage />);
    fillBasics();
    addRule();
    act(() => {
      jest.advanceTimersByTime(499);
    });
    expect(previewFirewallPolicy).not.toHaveBeenCalled();
    fireEvent.change(screen.getByLabelText('Rule 1 name'), { target: { value: 'allow-web2' } });
    act(() => {
      jest.advanceTimersByTime(499);
    });
    expect(previewFirewallPolicy).not.toHaveBeenCalled();
    await flush();
    expect(previewFirewallPolicy).toHaveBeenCalledTimes(1);
    const sent = previewFirewallPolicy.mock.calls[0][0];
    expect(sent.metadata.name).toBe('web-policy');
    expect(sent.spec.rules[0].name).toBe('allow-web2');
    expect(screen.getByText(/where this will be enforced/i)).toBeInTheDocument();
    expect(screen.getByText(/group web is expanded to 2 addresses/i)).toBeInTheDocument();
    expect(screen.getByText(/vm-demo\/new-vm/)).toBeInTheDocument();
    expect(screen.getByText(/waiting for an address/i)).toBeInTheDocument();
    expect(screen.getByText(/about 3 rule objects will be added or changed/i)).toBeInTheDocument();
  });

  it('shows the operator error and disables save while the preview has an Error', async () => {
    previewFirewallPolicy.mockResolvedValue({
      data: { error: 'applies to unknown group "web"', rules: [], objects: { added: 0, changed: 0, removed: 0 } },
    });
    render(<FirewallPolicyFormPage />);
    fillBasics();
    expect(screen.getByRole('button', { name: /^create$/i })).toBeDisabled();
    await flush();
    expect(screen.getByText('applies to unknown group "web"')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /^create$/i })).toBeDisabled();
  });

  it('warns when saving takes another policy out of enforcement, and still allows save', async () => {
    previewFirewallPolicy.mockResolvedValue({
      data: { ...okPreview.data, displaced: ['holder'] },
    });
    render(<FirewallPolicyFormPage />);
    fillBasics();
    addRule();
    await flush();
    expect(
      screen.getByText(/saving this takes policy holder out of enforcement: it holds the same category and sequence/i),
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /^create$/i })).toBeEnabled();
  });

  it('still lets the admin save when the preview service is unavailable', async () => {
    previewFirewallPolicy.mockResolvedValue({ error: { code: 'X', message: 'boom' } });
    render(<FirewallPolicyFormPage />);
    fillBasics();
    await flush();
    expect(screen.getByText(/preview is not available/i)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /^create$/i })).toBeEnabled();
  });

  it('blocks a Default deny until acknowledged, then sends acknowledge: true', async () => {
    render(<FirewallPolicyFormPage />);
    fillBasics();
    fireEvent.change(screen.getByLabelText('Category'), { target: { value: 'Default' } });
    fireEvent.change(screen.getByLabelText('Default action'), { target: { value: 'deny' } });
    expect(screen.getByRole('button', { name: /^create$/i })).toBeDisabled();
    fireEvent.click(screen.getByLabelText(/i understand this blocks/i));
    await flush();
    const btn = screen.getByRole('button', { name: /^create$/i });
    expect(btn).toBeEnabled();
    await act(async () => {
      fireEvent.click(btn);
    });
    expect(k8s.createFirewallPolicy).toHaveBeenCalledTimes(1);
    const saved = (k8s.createFirewallPolicy as jest.Mock).mock.calls[0][0];
    expect(saved.spec.defaultAction).toBe('deny');
    expect(saved.spec.acknowledge).toBe(true);
    expect(navigate).toHaveBeenCalledWith('/vpc-networking/firewall');
  });

  it('offers the default action and acknowledge box only for the Default category', () => {
    render(<FirewallPolicyFormPage />);
    expect(screen.queryByLabelText('Default action')).not.toBeInTheDocument();
    fireEvent.change(screen.getByLabelText('Category'), { target: { value: 'Default' } });
    expect(screen.getByLabelText('Default action')).toBeInTheDocument();
  });

  it('reorders rules with move up and move down', async () => {
    render(<FirewallPolicyFormPage />);
    fillBasics();
    addRule('first');
    fireEvent.click(screen.getByRole('button', { name: /add rule/i }));
    fireEvent.change(screen.getByLabelText('Rule 2 name'), { target: { value: 'second' } });
    expect(screen.getByRole('button', { name: 'Move rule 1 up' })).toBeDisabled();
    fireEvent.click(screen.getByRole('button', { name: 'Move rule 2 up' }));
    expect((screen.getByLabelText('Rule 1 name') as HTMLInputElement).value).toBe('second');
    await flush();
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /^create$/i }));
    });
    const saved = (k8s.createFirewallPolicy as jest.Mock).mock.calls[0][0];
    expect(saved.spec.rules.map((r: any) => r.name)).toEqual(['second', 'first']);
  });

  it('writes PerimeterToo from "Also enforce at the VPC"', async () => {
    render(<FirewallPolicyFormPage />);
    fillBasics();
    addRule();
    fireEvent.click(screen.getByLabelText('Rule 1 also enforce at the VPC'));
    await flush();
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /^create$/i }));
    });
    expect((k8s.createFirewallPolicy as jest.Mock).mock.calls[0][0].spec.rules[0].enforce).toBe('PerimeterToo');
  });

  it('edits an existing policy and keeps labels, resourceVersion and status', async () => {
    params = { name: 'base' };
    (k8s.getFirewallPolicy as jest.Mock).mockResolvedValue({
      apiVersion: 'vpc.rovs.ibm.com/v1alpha1',
      kind: 'FirewallPolicy',
      metadata: { name: 'base', resourceVersion: '9', labels: { team: 'net' } },
      spec: {
        category: 'Application',
        sequence: 10,
        appliedTo: ['web'],
        suspended: true,
        rules: [{ name: 'r1', action: 'allow', direction: 'in', peers: [{ any: true }] }],
      },
      status: { observedGeneration: 2 },
    });
    render(<FirewallPolicyFormPage />);
    await waitFor(() => expect(screen.getByLabelText('Rule 1 name')).toBeInTheDocument());
    expect((screen.getByLabelText('Name') as HTMLInputElement).value).toBe('base');
    expect(screen.getByLabelText('Name')).toHaveAttribute('readonly');
    fireEvent.change(screen.getByLabelText('Sequence'), { target: { value: '20' } });
    await flush();
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /^save$/i }));
    });
    expect(k8s.createFirewallPolicy).not.toHaveBeenCalled();
    const saved = (k8s.updateFirewallPolicy as jest.Mock).mock.calls[0][0];
    expect(saved.metadata).toEqual({ name: 'base', resourceVersion: '9', labels: { team: 'net' } });
    expect(saved.status).toEqual({ observedGeneration: 2 });
    expect(saved.spec.suspended).toBe(true);
    expect(saved.spec.sequence).toBe(20);
  });

  it('shows a save failure', async () => {
    (k8s.createFirewallPolicy as jest.Mock).mockRejectedValue(new Error('conflict'));
    render(<FirewallPolicyFormPage />);
    fillBasics();
    await flush();
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /^create$/i }));
    });
    expect(screen.getByText('conflict')).toBeInTheDocument();
    expect(navigate).not.toHaveBeenCalled();
  });

  it('says why save is blocked: an invalid CIDR shows a message and disables save', async () => {
    render(<FirewallPolicyFormPage />);
    fillBasics();
    addRule();
    fireEvent.change(screen.getByLabelText('Rule 1 peer 1 kind'), { target: { value: 'cidr' } });
    fireEvent.change(screen.getByLabelText('Rule 1 peer 1 CIDR'), { target: { value: 'nope' } });
    expect(screen.getByText(/"nope" is not a valid IPv4 CIDR/)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /^create$/i })).toBeDisabled();
  });

  it('shows no message on an untouched create form', () => {
    render(<FirewallPolicyFormPage />);
    expect(screen.queryByText(/enter a name/i)).not.toBeInTheDocument();
  });

  it('shows only the error when the edit load fails', async () => {
    params = { name: 'gone' };
    (k8s.getFirewallPolicy as jest.Mock).mockRejectedValue(new Error('not found'));
    render(<FirewallPolicyFormPage />);
    await waitFor(() => expect(screen.getByText('not found')).toBeInTheDocument());
    expect(screen.queryByLabelText('Name')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /save/i })).not.toBeInTheDocument();
  });

  it('clears the acknowledge tick when leaving Default deny', async () => {
    render(<FirewallPolicyFormPage />);
    fillBasics();
    fireEvent.change(screen.getByLabelText('Category'), { target: { value: 'Default' } });
    fireEvent.change(screen.getByLabelText('Default action'), { target: { value: 'deny' } });
    fireEvent.click(screen.getByLabelText(/i understand this blocks/i));
    expect(screen.getByLabelText(/i understand this blocks/i)).toBeChecked();
    fireEvent.change(screen.getByLabelText('Default action'), { target: { value: 'allow' } });
    fireEvent.change(screen.getByLabelText('Default action'), { target: { value: 'deny' } });
    expect(screen.getByLabelText(/i understand this blocks/i)).not.toBeChecked();
    await flush();
    expect(screen.getByRole('button', { name: /^create$/i })).toBeDisabled();
  });

  it('keeps save disabled while a preview for the current form is pending', async () => {
    render(<FirewallPolicyFormPage />);
    fillBasics();
    await flush();
    expect(screen.getByRole('button', { name: /^create$/i })).toBeEnabled();
    fireEvent.change(screen.getByLabelText('Sequence'), { target: { value: '5' } });
    expect(screen.getByRole('button', { name: /^create$/i })).toBeDisabled();
    await flush();
    expect(screen.getByRole('button', { name: /^create$/i })).toBeEnabled();
  });
});
