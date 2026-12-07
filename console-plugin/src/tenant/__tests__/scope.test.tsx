import { act, renderHook, waitFor } from '@testing-library/react';
import { useAccessReview } from '@openshift-console/dynamic-plugin-sdk';
import apiClient from '../../api/client';
import { Tenant } from '../../api/types';
import { resetTenantCache, setSelectedTenant, useTenantScope } from '../scope';

jest.mock('../../api/client', () => ({
  __esModule: true,
  default: { listTenants: jest.fn() },
}));

const mockedAccess = useAccessReview as jest.Mock;
const listTenants = (apiClient as unknown as { listTenants: jest.Mock }).listTenants;

const tenant = (name: string, role: 'admin' | 'viewer', namespaces: string[], extra: Partial<Tenant> = {}): Tenant => ({
  name, role, namespaces, allow: {}, quota: {}, used: {}, headroom: {}, conditions: [], dryRun: false, ...extra,
});

const blue = tenant('blue', 'admin', ['blue-a', 'blue-b'], { quota: { vms: 5, loadBalancers: 0 }, used: { vms: 2 } });
const green = tenant('green', 'viewer', ['green-a']);

beforeEach(() => {
  resetTenantCache();
  setSelectedTenant('all');
  mockedAccess.mockReturnValue([false, false]);
});
afterEach(() => { mockedAccess.mockReset(); listTenants.mockReset(); });

describe('useTenantScope', () => {
  it('treats a platform admin as unrestricted', async () => {
    mockedAccess.mockReturnValue([true, false]);
    listTenants.mockResolvedValue({ data: [blue, green] });
    const { result } = renderHook(() => useTenantScope());
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.isTenantUser).toBe(false);
    expect(result.current.inScope('anything')).toBe(true);
    expect(result.current.canWrite('anything')).toBe(true);
    expect(result.current.tenants.map((t) => t.name)).toEqual(['blue', 'green']);
  });

  it('limits a tenant user to the namespaces of their tenants', async () => {
    listTenants.mockResolvedValue({ data: [blue, green] });
    const { result } = renderHook(() => useTenantScope());
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.isTenantUser).toBe(true);
    expect(result.current.inScope('blue-a')).toBe(true);
    expect(result.current.inScope('green-a')).toBe(true);
    expect(result.current.inScope('kube-system')).toBe(false);
  });

  it('follows the tenant chosen in the switcher', async () => {
    listTenants.mockResolvedValue({ data: [blue, green] });
    const { result } = renderHook(() => useTenantScope());
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => setSelectedTenant('green'));
    expect(result.current.inScope('green-a')).toBe(true);
    expect(result.current.inScope('blue-a')).toBe(false);
  });

  it('lets only an admin of the owning tenant write', async () => {
    listTenants.mockResolvedValue({ data: [blue, green] });
    const { result } = renderHook(() => useTenantScope());
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.canWrite('blue-a')).toBe(true);
    expect(result.current.canWrite('green-a')).toBe(false); // viewer
    expect(result.current.canWrite('kube-system')).toBe(false);
    expect(result.current.canWriteAnywhere).toBe(true);
  });

  it('a tenant user who is only a viewer can write nowhere', async () => {
    listTenants.mockResolvedValue({ data: [green] });
    const { result } = renderHook(() => useTenantScope());
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.canWriteAnywhere).toBe(false);
  });

  it('reports the quota left of the chosen tenant', async () => {
    listTenants.mockResolvedValue({ data: [blue] });
    const { result } = renderHook(() => useTenantScope());
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.quotaFor('vms')).toEqual({ limit: 5, used: 2, left: 3 });
    expect(result.current.quotaFor('loadBalancers')).toEqual({ limit: 0, used: 0, left: 0 });
    expect(result.current.quotaFor('gateways')).toEqual({ limit: undefined, used: 0, left: undefined });
  });

  it('survives a failed tenant list: nothing is shown as writable', async () => {
    listTenants.mockRejectedValue(new Error('down'));
    const { result } = renderHook(() => useTenantScope());
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.tenants).toEqual([]);
    expect(result.current.isTenantUser).toBe(false);
  });
});
