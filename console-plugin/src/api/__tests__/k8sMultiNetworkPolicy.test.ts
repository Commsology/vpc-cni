import { k8sCreate, k8sUpdate, k8sDelete, k8sGet, k8sList } from '@openshift-console/dynamic-plugin-sdk';
import {
  MultiNetworkPolicyModel,
  NetworkOperatorConfigModel,
  listMultiNetworkPolicies,
  createMultiNetworkPolicy,
  deleteMultiNetworkPolicy,
  isCrdMissingError,
  enableMultiNetworkPolicy,
} from '../k8s';
import { MultiNetworkPolicyResource } from '../multiNetworkPolicy';

const policy: MultiNetworkPolicyResource = {
  apiVersion: 'k8s.cni.cncf.io/v1beta1',
  kind: 'MultiNetworkPolicy',
  metadata: { name: 'p1', namespace: 'ns1' },
  spec: { podSelector: {} },
};

beforeEach(() => jest.clearAllMocks());

describe('MultiNetworkPolicy models', () => {
  it('uses version-only apiVersion with separate apiGroup (SDK URL rule)', () => {
    expect(MultiNetworkPolicyModel).toMatchObject({
      apiVersion: 'v1beta1',
      apiGroup: 'k8s.cni.cncf.io',
      plural: 'multi-networkpolicies',
      namespaced: true,
    });
    expect(NetworkOperatorConfigModel).toMatchObject({
      apiVersion: 'v1',
      apiGroup: 'operator.openshift.io',
      plural: 'networks',
    });
    // Cluster-scoped singleton — must NOT be marked namespaced, or the SDK
    // would insert a bogus /namespaces/{ns} URL segment.
    expect((NetworkOperatorConfigModel as { namespaced?: boolean }).namespaced).toBeUndefined();
  });
});

describe('CRUD wrappers', () => {
  it('lists across all namespaces and unwraps items', async () => {
    (k8sList as jest.Mock).mockResolvedValue({ items: [policy] });
    await expect(listMultiNetworkPolicies()).resolves.toEqual([policy]);
    expect(k8sList).toHaveBeenCalledWith({ model: MultiNetworkPolicyModel, queryParams: {} });
  });
  it('creates with the model and full payload', async () => {
    (k8sCreate as jest.Mock).mockResolvedValue(policy);
    await createMultiNetworkPolicy(policy);
    expect(k8sCreate).toHaveBeenCalledWith({ model: MultiNetworkPolicyModel, data: policy });
  });
  it('deletes by namespace + name', async () => {
    (k8sDelete as jest.Mock).mockResolvedValue(undefined);
    await deleteMultiNetworkPolicy('ns1', 'p1');
    expect(k8sDelete).toHaveBeenCalledWith({
      model: MultiNetworkPolicyModel,
      resource: { metadata: { name: 'p1', namespace: 'ns1' } },
    });
  });
});

describe('isCrdMissingError', () => {
  it('detects 404-shaped errors', () => {
    expect(isCrdMissingError({ response: { status: 404 } })).toBe(true);
    expect(isCrdMissingError({ code: 404 })).toBe(true);
    expect(isCrdMissingError(new Error('the server could not find the requested resource'))).toBe(true);
  });
  it('rejects other errors', () => {
    expect(isCrdMissingError({ response: { status: 403 } })).toBe(false);
    expect(isCrdMissingError(new Error('forbidden'))).toBe(false);
  });
  it('does not misclassify errors that merely mention 404', () => {
    expect(isCrdMissingError(new Error('upload rejected: exceeds 404KB limit'))).toBe(false);
  });
});

describe('enableMultiNetworkPolicy', () => {
  it('sets spec.useMultiNetworkPolicy true on the cluster config', async () => {
    (k8sGet as jest.Mock).mockResolvedValue({ metadata: { name: 'cluster' }, spec: { useMultiNetworkPolicy: false } });
    (k8sUpdate as jest.Mock).mockResolvedValue({});
    await enableMultiNetworkPolicy();
    expect(k8sGet).toHaveBeenCalledWith({ model: NetworkOperatorConfigModel, name: 'cluster' });
    expect(k8sUpdate).toHaveBeenCalledWith({
      model: NetworkOperatorConfigModel,
      data: { metadata: { name: 'cluster' }, spec: { useMultiNetworkPolicy: true } },
    });
  });
  it('is a no-op update-wise when already enabled', async () => {
    (k8sGet as jest.Mock).mockResolvedValue({ metadata: { name: 'cluster' }, spec: { useMultiNetworkPolicy: true } });
    await enableMultiNetworkPolicy();
    expect(k8sUpdate).not.toHaveBeenCalled();
  });
});
