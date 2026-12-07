import { buildVMTemplate, buildCloudInitUserData, defaultUsernameForImage } from '../networkedVMTemplate';

describe('defaultUsernameForImage', () => {
  it('maps fedora images to fedora', () => {
    expect(defaultUsernameForImage('fedora')).toBe('fedora');
    expect(defaultUsernameForImage('fedora-40')).toBe('fedora');
  });
  it('maps rhel and centos images to cloud-user', () => {
    expect(defaultUsernameForImage('rhel9')).toBe('cloud-user');
    expect(defaultUsernameForImage('centos-stream10')).toBe('cloud-user');
  });
  it('returns empty for unknown or missing images', () => {
    expect(defaultUsernameForImage('win11')).toBe('');
    expect(defaultUsernameForImage(undefined)).toBe('');
  });
});

describe('buildCloudInitUserData', () => {
  it('returns null when all inputs are empty', () => {
    expect(buildCloudInitUserData({})).toBeNull();
    expect(buildCloudInitUserData({ username: '', password: '', sshKey: '' })).toBeNull();
  });

  it('emits only the provided fields', () => {
    expect(buildCloudInitUserData({ username: 'fedora' })).toBe('#cloud-config\nuser: fedora');
    expect(buildCloudInitUserData({ password: 'pw' })).toBe(
      '#cloud-config\npassword: pw\nchpasswd:\n  expire: false\nssh_pwauth: true',
    );
    expect(buildCloudInitUserData({ sshKey: 'ssh-rsa AAAA' })).toBe(
      '#cloud-config\nssh_authorized_keys:\n  - ssh-rsa AAAA',
    );
  });

  it('combines all fields in order', () => {
    expect(buildCloudInitUserData({ username: 'fedora', password: 'pw', sshKey: 'ssh-rsa AAAA' })).toBe(
      '#cloud-config\nuser: fedora\npassword: pw\nchpasswd:\n  expire: false\nssh_pwauth: true\nssh_authorized_keys:\n  - ssh-rsa AAAA',
    );
  });
});

describe('buildVMTemplate', () => {
  const base = { vmName: 'my-vm', cpu: '2', memory: '4Gi', running: true };

  it('builds a bootable-volume template with dataVolumeTemplates + dataVolume', () => {
    const tpl = buildVMTemplate({
      ...base,
      diskSource: 'bootable',
      dataSourceName: 'fedora',
      diskSize: '40Gi',
    }) as any;

    expect(tpl.running).toBe(true);
    expect(tpl.dataVolumeTemplates).toEqual([
      {
        metadata: { name: 'my-vm-volume' },
        spec: {
          sourceRef: {
            kind: 'DataSource',
            name: 'fedora',
            namespace: 'openshift-virtualization-os-images',
          },
          storage: { resources: { requests: { storage: '40Gi' } } },
        },
      },
    ]);
    expect(tpl.template.spec.volumes).toEqual([
      { name: 'disk0', dataVolume: { name: 'my-vm-volume' } },
    ]);
    expect(tpl.template.spec.domain.cpu).toEqual({ cores: 2 });
  });

  it('adds storageClassName only when a storage class is chosen', () => {
    const withSc = buildVMTemplate({
      ...base, diskSource: 'bootable', dataSourceName: 'fedora', storageClass: 'lvms-vg1',
    }) as any;
    expect(withSc.dataVolumeTemplates[0].spec.storage.storageClassName).toBe('lvms-vg1');

    const withoutSc = buildVMTemplate({
      ...base, diskSource: 'bootable', dataSourceName: 'fedora',
    }) as any;
    expect(withoutSc.dataVolumeTemplates[0].spec.storage).not.toHaveProperty('storageClassName');
  });

  it('defaults bootable disk size to 30Gi when omitted', () => {
    const tpl = buildVMTemplate({ ...base, diskSource: 'bootable', dataSourceName: 'rhel9' }) as any;
    expect(tpl.dataVolumeTemplates[0].spec.storage.resources.requests.storage).toBe('30Gi');
  });

  it('honors running: false', () => {
    const tpl = buildVMTemplate({ ...base, running: false, diskSource: 'bootable', dataSourceName: 'fedora' }) as any;
    expect(tpl.running).toBe(false);
  });

  it('builds a container-disk template with no dataVolumeTemplates', () => {
    const tpl = buildVMTemplate({
      ...base, diskSource: 'container', image: 'quay.io/containerdisks/fedora:latest',
    }) as any;
    expect(tpl.dataVolumeTemplates).toBeUndefined();
    expect(tpl.template.spec.volumes).toEqual([
      { name: 'disk0', containerDisk: { image: 'quay.io/containerdisks/fedora:latest' } },
    ]);
  });

  it('adds a cloud-init disk + volume when credentials are provided', () => {
    const tpl = buildVMTemplate({
      ...base, diskSource: 'bootable', dataSourceName: 'fedora', username: 'fedora', password: 'pw',
    }) as any;
    expect(tpl.template.spec.domain.devices.disks).toEqual([
      { name: 'disk0', disk: { bus: 'virtio' } },
      { name: 'cloudinitdisk', disk: { bus: 'virtio' } },
    ]);
    const cloudVol = tpl.template.spec.volumes.find((v: any) => v.name === 'cloudinitdisk');
    expect(cloudVol.cloudInitNoCloud.userData).toContain('#cloud-config');
    expect(cloudVol.cloudInitNoCloud.userData).toContain('user: fedora');
  });

  it('omits cloud-init when no credentials are provided', () => {
    const tpl = buildVMTemplate({ ...base, diskSource: 'bootable', dataSourceName: 'fedora' }) as any;
    expect(tpl.template.spec.domain.devices.disks).toEqual([{ name: 'disk0', disk: { bus: 'virtio' } }]);
    expect(tpl.template.spec.volumes.some((v: any) => v.name === 'cloudinitdisk')).toBe(false);
  });
});
