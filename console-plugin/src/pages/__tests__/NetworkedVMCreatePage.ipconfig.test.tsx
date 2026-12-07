import React from 'react';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import NetworkedVMCreatePage, { rowToNetworkRequest, networkRowError, networkRowsFromSpec } from '../NetworkedVMCreatePage';

jest.mock('react-router-dom-v5-compat', () => ({
  useNavigate: () => jest.fn(),
  useLocation: () => ({ pathname: '/vpc-networking/networked-vms' }),
}));

// NetworkedVMCreatePage wraps content in VPCNetworkingShell, which calls
// useClusterInfo() and useLocation() — both must be mocked or the render throws.
jest.mock('../../api/hooks', () => ({
  useNetworkDefinitions: () => ({
    networks: [{ name: 'demo-l2', kind: 'ClusterUserDefinedNetwork', namespace: '', topology: 'Layer2', ip_mode: 'none' }],
    loading: false,
  }),
  useNamespaces: () => ({ namespaces: [{ name: 'default' }] }),
  useClusterInfo: () => ({ clusterInfo: null }),
}));

jest.mock('../../api/k8s', () => ({
  listDataSources: jest.fn().mockResolvedValue([{ metadata: { name: 'fedora' } }]),
  listStorageClasses: jest.fn().mockResolvedValue([{ metadata: { name: 'lvms-vg1' } }]),
  nadExists: jest.fn().mockResolvedValue(true),
}));

const createVPCVM = jest.fn().mockResolvedValue({ data: {} });
jest.mock('../../api/client', () => ({
  __esModule: true,
  default: { createVPCVM: (...args: unknown[]) => createVPCVM(...args) },
}));

describe('NetworkedVMCreatePage static IP validation blocks submit', () => {
  afterEach(() => jest.clearAllMocks());

  it('disables Create when a Layer2 static row has an invalid IP/prefix', async () => {
    render(<NetworkedVMCreatePage />);
    await waitFor(() => expect(screen.getByRole('option', { name: 'demo-l2' })).toBeInTheDocument());

    await userEvent.type(screen.getByPlaceholderText('my-vm'), 'test-vm');
    await userEvent.selectOptions(screen.getByLabelText('Operating system'), 'fedora');
    await userEvent.selectOptions(screen.getByLabelText('CUDN'), 'demo-l2');
    await userEvent.click(screen.getByLabelText('Static'));

    // Invalid IP and out-of-range prefix length.
    await userEvent.type(screen.getByLabelText('Address'), '999.999.999.999');
    await userEvent.type(screen.getByLabelText('Prefix length'), '99');

    expect(screen.getByRole('button', { name: 'Create' })).toBeDisabled();
  });
});

test('networkRowsFromSpec maps a Layer2 static spec back to an editable row', () => {
  const rows = networkRowsFromSpec([
    { name: 'net0', cudnRef: 'nrt-l2', ipConfig: { mode: 'static', address: '192.168.1.10', prefixLength: 24, gateway: '192.168.1.1' } },
  ]);
  expect(rows).toEqual([
    { name: 'net0', cudnRef: 'nrt-l2', floatingIP: false, securityGroups: '', ipMode: 'static', address: '192.168.1.10', prefixLength: '24', gateway: '192.168.1.1' },
  ]);
});

test('networkRowsFromSpec maps a LocalNet auto spec (no ipConfig)', () => {
  const rows = networkRowsFromSpec([{ name: 'n', cudnRef: 'ln', floatingIP: true, securityGroups: ['sg-1', 'sg-2'] }]);
  expect(rows[0]).toEqual({ name: 'n', cudnRef: 'ln', floatingIP: true, securityGroups: 'sg-1,sg-2', ipMode: 'auto', address: '', prefixLength: '', gateway: '' });
});

test('networkRowsFromSpec handles missing networks', () => {
  expect(networkRowsFromSpec(undefined)).toEqual([]);
});

const row = (over: Partial<Parameters<typeof rowToNetworkRequest>[0]>) => ({
  name: '', cudnRef: 'n', floatingIP: false, securityGroups: '',
  ipMode: 'auto' as const, address: '', prefixLength: '', gateway: '', ...over,
});

test('Layer2 static without an address is an error', () => {
  const err = networkRowError(row({ ipMode: 'static' }), { name: 'n', topology: 'Layer2', ip_mode: 'none' });
  expect(err).toMatch(/address/i);
});

test('Layer2 static without a prefix length is an error', () => {
  const err = networkRowError(
    row({ ipMode: 'static', address: '192.168.1.10' }),
    { name: 'n', topology: 'Layer2', ip_mode: 'none' },
  );
  expect(err).toMatch(/prefix/i);
});

test('Layer2 static with address + prefix is valid', () => {
  const err = networkRowError(
    row({ ipMode: 'static', address: '192.168.1.10', prefixLength: '24' }),
    { name: 'n', topology: 'Layer2', ip_mode: 'none' },
  );
  expect(err).toBeNull();
});

test('Layer2 DHCP is valid', () => {
  expect(networkRowError(row({ ipMode: 'auto' }), { name: 'n', topology: 'Layer2', ip_mode: 'none' })).toBeNull();
});

test('LocalNet with a blank reserved IP is valid (auto)', () => {
  expect(networkRowError(row({}), { name: 'n', topology: 'LocalNet', ip_mode: 'static_reserved' })).toBeNull();
});

test('Layer2 static maps ip/prefix/gateway, drops FIP/SG', () => {
  const req = rowToNetworkRequest(
    {
      name: '',
      cudnRef: 'l2',
      floatingIP: true,
      securityGroups: 'sg-1',
      ipMode: 'static',
      address: '192.168.5.10',
      prefixLength: '24',
      gateway: '192.168.5.1',
    },
    { name: 'l2', topology: 'Layer2', ip_mode: 'none' },
  );
  expect(req.floatingIP).toBeUndefined();
  expect(req.securityGroups).toBeUndefined();
  expect(req.ipConfig).toEqual({ mode: 'static', address: '192.168.5.10', prefixLength: 24, gateway: '192.168.5.1' });
});

test('LocalNet with reserved IP maps static address only, keeps FIP', () => {
  const req = rowToNetworkRequest(
    {
      name: '',
      cudnRef: 'ln',
      floatingIP: true,
      securityGroups: '',
      ipMode: 'auto',
      address: '10.240.64.9',
      prefixLength: '',
      gateway: '',
    },
    { name: 'ln', topology: 'LocalNet', ip_mode: 'static_reserved' },
  );
  expect(req.floatingIP).toBe(true);
  expect(req.ipConfig).toEqual({ mode: 'static', address: '10.240.64.9' });
});

test('LocalNet auto omits ipConfig', () => {
  const req = rowToNetworkRequest(
    {
      name: '',
      cudnRef: 'ln',
      floatingIP: false,
      securityGroups: '',
      ipMode: 'auto',
      address: '',
      prefixLength: '',
      gateway: '',
    },
    { name: 'ln', topology: 'LocalNet', ip_mode: 'static_reserved' },
  );
  expect(req.ipConfig).toBeUndefined();
});
