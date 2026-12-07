import React from 'react';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import NetworkedVMCreatePage from '../NetworkedVMCreatePage';

jest.mock('react-router-dom-v5-compat', () => ({
  useNavigate: () => jest.fn(),
  useLocation: () => ({ pathname: '/vpc-networking/networked-vms' }),
}));

// NetworkedVMCreatePage wraps content in VPCNetworkingShell, which calls
// useClusterInfo() and useLocation() — both must be mocked or the render throws.
let mockNetworks: any[] = [{ name: 'demo-localnet', kind: 'ClusterUserDefinedNetwork', namespace: '' }];
jest.mock('../../api/hooks', () => ({
  useNetworkDefinitions: () => ({
    networks: mockNetworks,
    loading: false,
  }),
  useNamespaces: () => ({ namespaces: [{ name: 'default' }] }),
  useClusterInfo: () => ({ clusterInfo: null }),
}));

jest.mock('../../api/k8s', () => ({
  listDataSources: jest.fn().mockResolvedValue([
    { metadata: { name: 'fedora' } },
    { metadata: { name: 'rhel9' } },
  ]),
  listStorageClasses: jest.fn().mockResolvedValue([{ metadata: { name: 'lvms-vg1' } }]),
  nadExists: jest.fn().mockResolvedValue(true),
}));

const createVPCVM = jest.fn().mockResolvedValue({ data: {} });
jest.mock('../../api/client', () => ({
  __esModule: true,
  default: { createVPCVM: (...args: unknown[]) => createVPCVM(...args) },
}));

describe('NetworkedVMCreatePage disk source + basics', () => {
  afterEach(() => jest.clearAllMocks());

  it('defaults to bootable, populates dropdowns, and starts on creation by default', async () => {
    render(<NetworkedVMCreatePage />);
    await waitFor(() => expect(screen.getByRole('option', { name: 'fedora' })).toBeInTheDocument());
    expect(screen.getByRole('option', { name: 'rhel9' })).toBeInTheDocument();
    expect(screen.getByRole('option', { name: 'lvms-vg1' })).toBeInTheDocument();
    expect(screen.getByLabelText('Start VirtualMachine after creation')).toBeChecked();
    // container-disk image *field* is not shown in bootable mode
    expect(screen.queryByPlaceholderText('quay.io/containerdisks/fedora:latest')).not.toBeInTheDocument();
  });

  it('switching to container disk shows the image field', async () => {
    render(<NetworkedVMCreatePage />);
    await waitFor(() => expect(screen.getByRole('option', { name: 'fedora' })).toBeInTheDocument());
    await userEvent.click(screen.getByLabelText('Container disk image'));
    expect(screen.getByPlaceholderText('quay.io/containerdisks/fedora:latest')).toBeInTheDocument();
  });

  it('submits a bootable template with running, DataSource, and cloud-init', async () => {
    render(<NetworkedVMCreatePage />);
    await waitFor(() => expect(screen.getByRole('option', { name: 'fedora' })).toBeInTheDocument());

    await userEvent.type(screen.getByPlaceholderText('my-vm'), 'test-vm');
    await userEvent.selectOptions(screen.getByLabelText('Operating system'), 'fedora');
    await userEvent.selectOptions(screen.getByLabelText('CUDN'), 'demo-localnet');
    await userEvent.type(screen.getByLabelText('Username'), 'fedora');
    await userEvent.type(screen.getByLabelText('Password'), 'secret');
    await userEvent.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => expect(createVPCVM).toHaveBeenCalled());
    const arg = createVPCVM.mock.calls[0][0] as any;
    expect(arg.name).toBe('test-vm');
    expect(arg.virtualMachineTemplate.running).toBe(true);
    expect(arg.virtualMachineTemplate.dataVolumeTemplates[0].spec.sourceRef.name).toBe('fedora');
    const cloudVol = arg.virtualMachineTemplate.template.spec.volumes.find(
      (v: any) => v.name === 'cloudinitdisk',
    );
    expect(cloudVol.cloudInitNoCloud.userData).toContain('user: fedora');
  });
});

describe('NetworkedVMCreatePage not-ready warning', () => {
  const warning = "This network isn't Ready yet; the VM may wait or fail to attach.";
  const base = { name: 'demo-localnet', kind: 'ClusterUserDefinedNetwork', namespace: '', topology: 'LocalNet' };
  afterEach(() => {
    mockNetworks = [{ name: 'demo-localnet', kind: 'ClusterUserDefinedNetwork', namespace: '' }];
    jest.clearAllMocks();
  });

  it('does not warn for a not-managed LocalNet network', async () => {
    mockNetworks = [{ ...base, management: 'not-managed' }];
    render(<NetworkedVMCreatePage />);
    await waitFor(() => expect(screen.getByRole('option', { name: 'fedora' })).toBeInTheDocument());
    await userEvent.selectOptions(screen.getByLabelText('CUDN'), 'demo-localnet');
    expect(screen.queryByText(warning)).not.toBeInTheDocument();
  });

  it('still warns for a managed network that is provisioning', async () => {
    mockNetworks = [{ ...base, management: 'managed', readiness: { state: 'provisioning', ready: false } }];
    render(<NetworkedVMCreatePage />);
    await waitFor(() => expect(screen.getByRole('option', { name: 'fedora' })).toBeInTheDocument());
    await userEvent.selectOptions(screen.getByLabelText('CUDN'), 'demo-localnet');
    expect(screen.getByText(warning)).toBeInTheDocument();
  });
});
