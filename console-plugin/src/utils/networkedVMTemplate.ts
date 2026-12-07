export type DiskSource = 'bootable' | 'container';

const OS_IMAGES_NAMESPACE = 'openshift-virtualization-os-images';

// defaultUsernameForImage returns the conventional cloud-init user for a
// bootable-volume (DataSource) name, so a password-only VM still declares a
// username the console can display and the guest can log in with. Returns ''
// for images we don't recognize (caller leaves the username unset rather than
// guessing a wrong one).
export function defaultUsernameForImage(dataSourceName?: string): string {
  const n = (dataSourceName || '').toLowerCase();
  if (n.startsWith('fedora')) return 'fedora';
  if (n.startsWith('rhel') || n.startsWith('centos')) return 'cloud-user';
  return '';
}

// buildCloudInitUserData produces a #cloud-config userData string, or null when
// no credentials are supplied (so callers can skip the cloud-init volume).
export function buildCloudInitUserData(opts: {
  username?: string;
  password?: string;
  sshKey?: string;
}): string | null {
  const username = opts.username?.trim();
  const password = opts.password;
  const sshKey = opts.sshKey?.trim();
  if (!username && !password && !sshKey) return null;

  const lines = ['#cloud-config'];
  if (username) lines.push(`user: ${username}`);
  // ssh_pwauth: true so a password set here actually permits SSH login — most
  // golden images disable SSH password auth by default.
  if (password) lines.push(`password: ${password}`, 'chpasswd:', '  expire: false', 'ssh_pwauth: true');
  if (sshKey) lines.push('ssh_authorized_keys:', `  - ${sshKey}`);
  return lines.join('\n');
}

export interface BuildVMTemplateOptions {
  diskSource: DiskSource;
  vmName: string;
  cpu: string;
  memory: string;
  running: boolean;
  dataSourceName?: string;
  diskSize?: string;
  storageClass?: string;
  image?: string;
  username?: string;
  password?: string;
  sshKey?: string;
}

// buildVMTemplate returns the KubeVirt VirtualMachine spec that becomes
// VPCVirtualMachine.spec.virtualMachineTemplate.
export function buildVMTemplate(opts: BuildVMTemplateOptions): Record<string, unknown> {
  const cloudInit = buildCloudInitUserData(opts);

  const disks: Array<Record<string, unknown>> = [{ name: 'disk0', disk: { bus: 'virtio' } }];
  if (cloudInit) disks.push({ name: 'cloudinitdisk', disk: { bus: 'virtio' } });

  const domain = {
    devices: { disks },
    resources: { requests: { memory: opts.memory } },
    cpu: { cores: parseInt(opts.cpu, 10) || 1 },
  };

  const bootVolume =
    opts.diskSource === 'bootable'
      ? { name: 'disk0', dataVolume: { name: `${opts.vmName}-volume` } }
      : { name: 'disk0', containerDisk: { image: opts.image || '' } };

  const volumes: Array<Record<string, unknown>> = [bootVolume];
  if (cloudInit) volumes.push({ name: 'cloudinitdisk', cloudInitNoCloud: { userData: cloudInit } });

  const spec: Record<string, unknown> = {
    running: opts.running,
    template: { spec: { domain, volumes } },
  };

  if (opts.diskSource === 'bootable') {
    spec.dataVolumeTemplates = [
      {
        metadata: { name: `${opts.vmName}-volume` },
        spec: {
          sourceRef: {
            kind: 'DataSource',
            name: opts.dataSourceName,
            namespace: OS_IMAGES_NAMESPACE,
          },
          storage: {
            ...(opts.storageClass ? { storageClassName: opts.storageClass } : {}),
            resources: { requests: { storage: opts.diskSize || '30Gi' } },
          },
        },
      },
    ];
  }

  return spec;
}
