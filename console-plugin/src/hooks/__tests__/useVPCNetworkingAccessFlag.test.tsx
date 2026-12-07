import { renderHook, waitFor } from '@testing-library/react';
import apiClient from '../../api/client';
import { resetTenantCache } from '../../tenant/scope';
import { useAccessReview } from '@openshift-console/dynamic-plugin-sdk';
import {
  FLAG_VPC_NETWORKING_ACCESS,
  useVPCNetworkingAccessFlag,
} from '../useVPCNetworkingAccessFlag';
import extensions from '../../../console-extensions.json';
import pkg from '../../../package.json';

jest.mock('../../api/client', () => ({ __esModule: true, default: { listTenants: jest.fn() } }));
const mockedAccessReview = useAccessReview as jest.Mock;
const listTenants = (apiClient as unknown as { listTenants: jest.Mock }).listTenants;

describe('useVPCNetworkingAccessFlag', () => {
  beforeEach(() => { resetTenantCache(); listTenants.mockResolvedValue({ data: [] }); });
  afterEach(() => mockedAccessReview.mockReset());

  // The menu entry must follow the same check the BFF gate applies to reads.
  it('asks about the BFF gate resource', () => {
    mockedAccessReview.mockReturnValue([true, false]);
    renderHook(() => useVPCNetworkingAccessFlag(jest.fn()));
    expect(mockedAccessReview).toHaveBeenCalledWith({
      group: 'vpc.rovs.ibm.com',
      resource: 'vpcnetworking',
      verb: 'get',
    });
  });

  it('sets the flag for a user the BFF lets in', () => {
    mockedAccessReview.mockReturnValue([true, false]);
    const setFlag = jest.fn();
    renderHook(() => useVPCNetworkingAccessFlag(setFlag));
    expect(setFlag).toHaveBeenCalledWith(FLAG_VPC_NETWORKING_ACCESS, true);
  });

  it('clears the flag for a user the BFF refuses', () => {
    mockedAccessReview.mockReturnValue([false, false]);
    const setFlag = jest.fn();
    renderHook(() => useVPCNetworkingAccessFlag(setFlag));
    expect(setFlag).toHaveBeenCalledWith(FLAG_VPC_NETWORKING_ACCESS, false);
  });

  it('sets nothing while the review is loading', () => {
    mockedAccessReview.mockReturnValue([false, true]);
    const setFlag = jest.fn();
    renderHook(() => useVPCNetworkingAccessFlag(setFlag));
    expect(setFlag).not.toHaveBeenCalled();
  });
});

describe('useVPCNetworkingAccessFlag for a tenant user', () => {
  beforeEach(() => resetTenantCache());
  afterEach(() => { mockedAccessReview.mockReset(); listTenants.mockReset(); });

  it('sets the flag for a user who is refused the platform check but belongs to a tenant', async () => {
    mockedAccessReview.mockReturnValue([false, false]);
    listTenants.mockResolvedValue({ data: [{ name: 'blue', namespaces: ['blue-a'], role: 'admin' }] });
    const setFlag = jest.fn();
    renderHook(() => useVPCNetworkingAccessFlag(setFlag));
    await waitFor(() => expect(setFlag).toHaveBeenLastCalledWith(FLAG_VPC_NETWORKING_ACCESS, true));
  });

  it('leaves the flag off for a user who belongs to no tenant', async () => {
    mockedAccessReview.mockReturnValue([false, false]);
    listTenants.mockResolvedValue({ data: [] });
    const setFlag = jest.fn();
    renderHook(() => useVPCNetworkingAccessFlag(setFlag));
    await waitFor(() => expect(listTenants).toHaveBeenCalled());
    expect(setFlag).not.toHaveBeenCalledWith(FLAG_VPC_NETWORKING_ACCESS, true);
  });

  it('does not ask the BFF for tenants when the platform check passes', () => {
    mockedAccessReview.mockReturnValue([true, false]);
    renderHook(() => useVPCNetworkingAccessFlag(jest.fn()));
    expect(listTenants).not.toHaveBeenCalled();
  });
});

describe('console extensions', () => {
  const ext = extensions as Array<{ type: string; properties: Record<string, any> }>;

  it('shows the IBM VPC Networking menu entry only with the access flag', () => {
    const nav = ext.filter((e) => e.type === 'console.navigation/href');
    expect(nav.length).toBeGreaterThan(0);
    nav.forEach((e) => expect((e as any).flags).toEqual({ required: [FLAG_VPC_NETWORKING_ACCESS] }));
  });

  // Admins managing VM networks often work in the Virtualization view, so the
  // entry appears in its Networking section as well as in Core platform.
  it('places the menu entry in Core platform and Virtualization networking', () => {
    const places = ext
      .filter((e) => e.type === 'console.navigation/href' && e.properties.href === '/vpc-networking')
      .map((e) => `${e.properties.perspective ?? 'admin'}:${e.properties.section}`)
      .sort();
    expect(places).toEqual(['admin:networking', 'virtualization-perspective:networking-virt-perspective']);
  });

  it('registers the flag hook from an exposed module', () => {
    const providers = ext.filter((e) => e.type === 'console.flag/hookProvider');
    expect(providers).toHaveLength(1);
    const ref: string = providers[0].properties.handler.$codeRef;
    const [module] = ref.split('.');
    expect(pkg.consolePlugin.exposedModules).toHaveProperty(module);
  });
});
