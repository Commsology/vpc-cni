import React from 'react';
import { render, screen, fireEvent, act, waitFor, within } from '@testing-library/react';
import '@testing-library/jest-dom';
import { useAccessReview } from '@openshift-console/dynamic-plugin-sdk';
import FirewallGroupsPage from '../FirewallGroupsPage';
import FirewallGroupFormPage from '../FirewallGroupFormPage';
import * as k8s from '../../api/k8s';

const navigate = jest.fn();
let params: Record<string, string> = {};
jest.mock('react-router-dom-v5-compat', () => ({
  useNavigate: () => navigate,
  useParams: () => params,
  Link: ({ children, to }: any) => <a href={to}>{children}</a>,
}));
jest.mock('../../components/VPCNetworkingShell', () => ({ __esModule: true, default: ({ children }: any) => <div>{children}</div> }));

const refetch = jest.fn();
let groups: any[];
let policies: any[] | null;
let policiesError: any;
jest.mock('../../api/hooks', () => ({
  useWorkloadGroups: () => ({ groups, loading: false, error: null, refetch }),
  useFirewallPolicies: () => ({ policies, loading: policies === null && !policiesError, error: policiesError }),
}));
jest.mock('../../api/k8s', () => ({
  createWorkloadGroup: jest.fn(),
  updateWorkloadGroup: jest.fn(),
  deleteWorkloadGroup: jest.fn(),
}));
const previewWorkloadGroup = jest.fn();
jest.mock('../../api/client', () => ({
  __esModule: true,
  default: { previewWorkloadGroup: (...a: unknown[]) => previewWorkloadGroup(...a) },
}));

const mockAccess = useAccessReview as jest.Mock;

const pol = (name: string, appliedTo: string[], rules?: any[]) => ({ metadata: { name }, spec: { appliedTo, rules } });

const group = (name: string, over: any = {}) => ({
  apiVersion: 'vpc.rovs.ibm.com/v1alpha1',
  kind: 'WorkloadGroup',
  metadata: { name, resourceVersion: '7' },
  spec: { selector: { matchLabels: { app: name } }, namespaces: ['team-a'], networks: ['vlan250'] },
  status: {
    members: [
      { vm: 'vm-1', namespace: 'team-a', network: 'vlan250', ip: '10.0.0.5' },
      { vm: 'vm-2', namespace: 'team-a', network: 'vlan250', pending: true },
    ],
  },
  ...over,
});

const flush = async () => {
  await act(async () => {
    jest.advanceTimersByTime(500);
  });
};

beforeEach(() => {
  jest.useFakeTimers();
  jest.clearAllMocks();
  params = {};
  groups = [group('web'), group('db')];
  policiesError = undefined;
  policies = [pol('web-https', ['web'], [{ name: 'r1', peers: [{ any: true }] }])];
  mockAccess.mockReturnValue([true, false]);
  previewWorkloadGroup.mockResolvedValue({ data: { members: [{ vm: 'vm-9', namespace: 'team-a', network: 'vlan250', ip: '10.0.0.9' }] } });
  (k8s.createWorkloadGroup as jest.Mock).mockResolvedValue({});
  (k8s.updateWorkloadGroup as jest.Mock).mockResolvedValue({});
  (k8s.deleteWorkloadGroup as jest.Mock).mockResolvedValue(undefined);
});
afterEach(() => jest.useRealTimers());

describe('FirewallGroupsPage', () => {
  it('shows the selector as key=value chips and the member count', () => {
    render(<FirewallGroupsPage />);
    expect(screen.getByText('app=web')).toBeInTheDocument();
    expect(screen.getAllByText('2').length).toBeGreaterThan(0);
  });

  it('shows Pending for a member with no address when the row is expanded', () => {
    render(<FirewallGroupsPage />);
    fireEvent.click(screen.getAllByRole('button', { name: /details/i })[0]);
    expect(screen.getByText('vm-1')).toBeInTheDocument();
    expect(screen.getByText('10.0.0.5')).toBeInTheDocument();
    expect(screen.getByText('Pending')).toBeInTheDocument();
  });

  it('disables Delete for a group a policy uses and says why', () => {
    render(<FirewallGroupsPage />);
    expect(screen.getByText('Used by policy web-https')).toBeInTheDocument();
    const del = screen.getAllByRole('button', { name: 'Delete' });
    expect(del[0]).toBeDisabled();
    expect(del[1]).toBeEnabled();
  });

  it('also finds a group used as a peer', () => {
    policies = [pol('db-access', ['web'], [{ name: 'r', peers: [{ group: 'db' }] }])];
    render(<FirewallGroupsPage />);
    expect(screen.getAllByText('Used by policy db-access')).toHaveLength(2);
  });

  it('blocks delete for a group named by a policy that has no rules', () => {
    policies = [pol('empty-policy', ['db'])];
    render(<FirewallGroupsPage />);
    expect(screen.getByText('Used by policy empty-policy')).toBeInTheDocument();
    expect(screen.getAllByRole('button', { name: 'Delete' })[1]).toBeDisabled();
  });

  it('says policies when more than one uses the group', () => {
    policies = [pol('a', ['web']), pol('b', ['web'])];
    render(<FirewallGroupsPage />);
    expect(screen.getByText('Used by policies a, b')).toBeInTheDocument();
  });

  it('keeps Delete disabled while the policies are loading', () => {
    policies = null;
    render(<FirewallGroupsPage />);
    screen.getAllByRole('button', { name: 'Delete' }).forEach((b) => expect(b).toBeDisabled());
    expect(screen.getAllByText('Checking which policies use this group').length).toBeGreaterThan(0);
  });

  it('keeps Delete disabled when the policies could not be loaded', () => {
    policies = null;
    policiesError = new Error('forbidden');
    render(<FirewallGroupsPage />);
    screen.getAllByRole('button', { name: 'Delete' }).forEach((b) => expect(b).toBeDisabled());
    expect(screen.getAllByText('Could not check which policies use this group').length).toBeGreaterThan(0);
  });

  it('is read-only without write rights', () => {
    mockAccess.mockReturnValue([false, false]);
    render(<FirewallGroupsPage />);
    expect(screen.getByRole('button', { name: 'Create group' })).toBeDisabled();
    screen.getAllByRole('button', { name: 'Edit' }).forEach((b) => expect(b).toBeDisabled());
    screen.getAllByRole('button', { name: 'Delete' }).forEach((b) => expect(b).toBeDisabled());
  });

  it('asks for the verb that matches each button', () => {
    render(<FirewallGroupsPage />);
    const verbs = mockAccess.mock.calls.map((c) => `${c[0].resource}:${c[0].verb}`);
    expect(verbs).toEqual(expect.arrayContaining(['workloadgroups:create', 'workloadgroups:update', 'workloadgroups:delete']));
  });

  it('deletes an unused group after confirmation', async () => {
    render(<FirewallGroupsPage />);
    fireEvent.click(screen.getAllByRole('button', { name: 'Delete' })[1]);
    fireEvent.change(screen.getByPlaceholderText(/db/), { target: { value: 'db' } });
    await act(async () => {
      fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Delete' }));
    });
    expect(k8s.deleteWorkloadGroup).toHaveBeenCalledWith('db');
  });
});

describe('FirewallGroupFormPage', () => {
  const nameInput = () => screen.getByLabelText('Name');
  const cidrInput = () => screen.getByLabelText('CIDR ranges');

  it('updates the member list from the preview call', async () => {
    render(<FirewallGroupFormPage />);
    fireEvent.change(nameInput(), { target: { value: 'app' } });
    fireEvent.click(screen.getByRole('button', { name: 'Add label' }));
    fireEvent.change(screen.getByLabelText('Label 1 key'), { target: { value: 'tier' } });
    fireEvent.change(screen.getByLabelText('Label 1 value'), { target: { value: 'app' } });
    await flush();
    await waitFor(() => expect(screen.getByText('vm-9')).toBeInTheDocument());
    expect(previewWorkloadGroup).toHaveBeenCalledTimes(1);
    expect(previewWorkloadGroup.mock.calls[0][0].spec.selector.matchLabels).toEqual({ tier: 'app' });
    expect(screen.getByText('10.0.0.9')).toBeInTheDocument();
  });

  it('shows an inline error for a CIDR that is not IPv4 and blocks save', async () => {
    render(<FirewallGroupFormPage />);
    fireEvent.change(nameInput(), { target: { value: 'app' } });
    fireEvent.change(cidrInput(), { target: { value: 'fd00::/64' } });
    expect(screen.getByText(/"fd00::\/64" is not a valid IPv4 CIDR/)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Create' })).toBeDisabled();
    expect(cidrInput()).toHaveAttribute('aria-invalid', 'true');
    await flush();
    expect(previewWorkloadGroup).not.toHaveBeenCalled();
  });

  it('creates the group once the preview has settled', async () => {
    render(<FirewallGroupFormPage />);
    fireEvent.change(nameInput(), { target: { value: 'app' } });
    fireEvent.change(cidrInput(), { target: { value: '10.1.0.0/24' } });
    expect(screen.getByRole('button', { name: 'Create' })).toBeDisabled();
    await flush();
    await waitFor(() => expect(screen.getByRole('button', { name: 'Create' })).toBeEnabled());
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Create' }));
    });
    const sent = (k8s.createWorkloadGroup as jest.Mock).mock.calls[0][0];
    expect(sent.metadata.name).toBe('app');
    expect(sent.spec.cidrs).toEqual(['10.1.0.0/24']);
    expect(sent.spec.selector).toBeUndefined();
    expect(navigate).toHaveBeenCalledWith('/vpc-networking/firewall-groups');
  });

  it('edit keeps matchExpressions untouched and shows them read-only', async () => {
    params = { name: 'web' };
    const expr = [{ key: 'env', operator: 'In', values: ['prod'] }];
    groups = [group('web', { spec: { selector: { matchLabels: { app: 'web' }, matchExpressions: expr } } })];
    render(<FirewallGroupFormPage />);
    expect(screen.getByText(/env In prod/)).toBeInTheDocument();
    expect(nameInput()).toBeDisabled();
    fireEvent.change(screen.getByLabelText('Label 1 value'), { target: { value: 'web2' } });
    await flush();
    await waitFor(() => expect(screen.getByRole('button', { name: 'Save' })).toBeEnabled());
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    });
    const sent = (k8s.updateWorkloadGroup as jest.Mock).mock.calls[0][0];
    expect(sent.spec.selector.matchExpressions).toEqual(expr);
    expect(sent.spec.selector.matchLabels).toEqual({ app: 'web2' });
    expect(sent.metadata.resourceVersion).toBe('7');
  });

  it('shows an error when the group to edit does not exist', () => {
    params = { name: 'ghost' };
    render(<FirewallGroupFormPage />);
    expect(screen.getByText(/Cannot load group/)).toBeInTheDocument();
  });
});
