import { k8sCreate, k8sUpdate, k8sDelete, k8sPatch, consoleFetch } from '@openshift-console/dynamic-plugin-sdk';
import {
  FirewallPolicyModel,
  WorkloadGroupModel,
  createFirewallPolicy,
  updateFirewallPolicy,
  setFirewallPolicySuspended,
  deleteFirewallPolicy,
  createWorkloadGroup,
  updateWorkloadGroup,
  deleteWorkloadGroup,
} from '../k8s';
import type { FirewallPolicy, WorkloadGroup } from '../types';

const { apiClient } = require('../client');
const mockConsoleFetch = consoleFetch as jest.MockedFunction<typeof consoleFetch>;

const policy: FirewallPolicy = {
  apiVersion: 'vpc.rovs.ibm.com/v1alpha1',
  kind: 'FirewallPolicy',
  metadata: { name: 'p1' },
  spec: { category: 'Application', sequence: 10, appliedTo: ['web'], rules: [] },
};
const group: WorkloadGroup = {
  apiVersion: 'vpc.rovs.ibm.com/v1alpha1',
  kind: 'WorkloadGroup',
  metadata: { name: 'web' },
  spec: { selector: { matchLabels: { tier: 'web' } } },
};

beforeEach(() => jest.clearAllMocks());

describe('firewall models', () => {
  it('are cluster-scoped with version-only apiVersion', () => {
    expect(FirewallPolicyModel).toMatchObject({
      apiVersion: 'v1alpha1',
      apiGroup: 'vpc.rovs.ibm.com',
      kind: 'FirewallPolicy',
      plural: 'firewallpolicies',
      namespaced: false,
    });
    expect(WorkloadGroupModel).toMatchObject({
      apiVersion: 'v1alpha1',
      apiGroup: 'vpc.rovs.ibm.com',
      kind: 'WorkloadGroup',
      plural: 'workloadgroups',
      namespaced: false,
    });
  });
});

describe('firewall policy writes', () => {
  it('creates with the model and payload', async () => {
    (k8sCreate as jest.Mock).mockResolvedValue(policy);
    await createFirewallPolicy(policy);
    expect(k8sCreate).toHaveBeenCalledWith({ model: FirewallPolicyModel, data: policy });
  });
  it('updates with the full object', async () => {
    (k8sUpdate as jest.Mock).mockResolvedValue(policy);
    await updateFirewallPolicy(policy);
    expect(k8sUpdate).toHaveBeenCalledWith({ model: FirewallPolicyModel, data: policy });
  });
  it('suspends with a JSON patch on /spec/suspended only', async () => {
    (k8sPatch as jest.Mock).mockResolvedValue(policy);
    await setFirewallPolicySuspended('p1', true);
    expect(k8sPatch).toHaveBeenCalledWith({
      model: FirewallPolicyModel,
      resource: { metadata: { name: 'p1' } },
      data: [{ op: 'add', path: '/spec/suspended', value: true }],
    });
  });
  it('resumes by patching false', async () => {
    (k8sPatch as jest.Mock).mockResolvedValue(policy);
    await setFirewallPolicySuspended('p1', false);
    expect((k8sPatch as jest.Mock).mock.calls[0][0].data).toEqual([
      { op: 'add', path: '/spec/suspended', value: false },
    ]);
  });
  it('deletes by name', async () => {
    (k8sDelete as jest.Mock).mockResolvedValue(undefined);
    await deleteFirewallPolicy('p1');
    expect(k8sDelete).toHaveBeenCalledWith({ model: FirewallPolicyModel, resource: { metadata: { name: 'p1' } } });
  });
});

describe('workload group writes', () => {
  it('creates, updates and deletes', async () => {
    (k8sCreate as jest.Mock).mockResolvedValue(group);
    (k8sUpdate as jest.Mock).mockResolvedValue(group);
    (k8sDelete as jest.Mock).mockResolvedValue(undefined);
    await createWorkloadGroup(group);
    await updateWorkloadGroup(group);
    await deleteWorkloadGroup('web');
    expect(k8sCreate).toHaveBeenCalledWith({ model: WorkloadGroupModel, data: group });
    expect(k8sUpdate).toHaveBeenCalledWith({ model: WorkloadGroupModel, data: group });
    expect(k8sDelete).toHaveBeenCalledWith({ model: WorkloadGroupModel, resource: { metadata: { name: 'web' } } });
  });
});

describe('firewall BFF client', () => {
  const ok = (data: unknown) =>
    mockConsoleFetch.mockResolvedValue({ ok: true, json: () => Promise.resolve(data) } as unknown as Response);

  it('getFirewallRules calls GET /firewall/rules', async () => {
    ok({ rows: [], gateway: [], problems: [] });
    const res = await apiClient.getFirewallRules();
    expect(res.data).toEqual({ rows: [], gateway: [], problems: [] });
    expect(mockConsoleFetch).toHaveBeenCalledWith(
      expect.stringContaining('/firewall/rules'),
      expect.objectContaining({ method: 'GET' }),
    );
  });
  it('listWorkloadGroups calls GET /firewall/groups', async () => {
    ok([]);
    await apiClient.listWorkloadGroups();
    expect(mockConsoleFetch).toHaveBeenCalledWith(
      expect.stringContaining('/firewall/groups'),
      expect.objectContaining({ method: 'GET' }),
    );
  });
  it('getFirewallEffective encodes namespace and vm', async () => {
    ok({ groups: [], in: [], out: [] });
    await apiClient.getFirewallEffective('my ns', 'vm/1');
    expect(mockConsoleFetch).toHaveBeenCalledWith(
      expect.stringContaining('/firewall/effective?namespace=my%20ns&vm=vm%2F1'),
      expect.objectContaining({ method: 'GET' }),
    );
  });
  it('previewFirewallPolicy posts {policy}', async () => {
    ok({ rules: [], objects: { added: 0, changed: 0, removed: 0 } });
    await apiClient.previewFirewallPolicy(policy);
    const [url, init] = mockConsoleFetch.mock.calls[0];
    expect(url).toContain('/firewall/preview');
    expect(init).toMatchObject({ method: 'POST' });
    expect(JSON.parse((init as RequestInit).body as string)).toEqual({ policy });
  });
  it('previewWorkloadGroup posts {group}', async () => {
    ok({ members: [] });
    await apiClient.previewWorkloadGroup(group);
    const [url, init] = mockConsoleFetch.mock.calls[0];
    expect(url).toContain('/firewall/preview');
    expect(JSON.parse((init as RequestInit).body as string)).toEqual({ group });
  });
});
