import { k8sList } from '@openshift-console/dynamic-plugin-sdk';
import {
  listDataSources,
  DataSourceModel,
  OS_IMAGES_NAMESPACE,
  listStorageClasses,
  StorageClassModel,
  nadExists,
  NetworkAttachmentDefinitionModel,
} from '../k8s';

describe('k8s model apiVersion shape', () => {
  // k8sList builds the URL as /apis/{apiGroup}/{apiVersion}. A full
  // "group/version" apiVersion double-prefixes the group and 404s, which the
  // callers' silent .catch turns into an empty list. Lock version-only form.
  it('DataSourceModel apiVersion is version-only (no group prefix)', () => {
    expect(DataSourceModel.apiVersion).toBe('v1beta1');
    expect(DataSourceModel.apiVersion).not.toContain('/');
  });

  it('StorageClassModel apiVersion is version-only (no group prefix)', () => {
    expect(StorageClassModel.apiVersion).toBe('v1');
    expect(StorageClassModel.apiVersion).not.toContain('/');
  });
});

describe('listDataSources', () => {
  afterEach(() => jest.clearAllMocks());

  it('lists DataSources from the os-images namespace and returns items', async () => {
    (k8sList as jest.Mock).mockResolvedValue({
      items: [{ metadata: { name: 'fedora' } }, { metadata: { name: 'rhel9' } }],
    });
    const result = await listDataSources();
    expect(k8sList).toHaveBeenCalledWith({
      model: DataSourceModel,
      queryParams: { ns: OS_IMAGES_NAMESPACE },
    });
    expect(result).toEqual([{ metadata: { name: 'fedora' } }, { metadata: { name: 'rhel9' } }]);
  });

  it('returns [] when the list has no items', async () => {
    (k8sList as jest.Mock).mockResolvedValue([]);
    expect(await listDataSources()).toEqual([]);
  });
});

describe('listStorageClasses', () => {
  afterEach(() => jest.clearAllMocks());

  it('lists StorageClasses cluster-wide and returns items', async () => {
    (k8sList as jest.Mock).mockResolvedValue({ items: [{ metadata: { name: 'lvms-vg1' } }] });
    const result = await listStorageClasses();
    expect(k8sList).toHaveBeenCalledWith({ model: StorageClassModel, queryParams: {} });
    expect(result).toEqual([{ metadata: { name: 'lvms-vg1' } }]);
  });
});

describe('nadExists', () => {
  afterEach(() => jest.clearAllMocks());

  it('lists NADs in the namespace (not a per-object get) and finds the match', async () => {
    (k8sList as jest.Mock).mockResolvedValue({
      items: [{ metadata: { name: 'localnet-1' } }, { metadata: { name: 'nrt-l2' } }],
    });
    const ok = await nadExists('vm-demo', 'localnet-1');
    expect(ok).toBe(true);
    expect(k8sList).toHaveBeenCalledWith({
      model: NetworkAttachmentDefinitionModel,
      queryParams: { ns: 'vm-demo' },
    });
  });

  it('returns false when the NAD is not present in the namespace', async () => {
    (k8sList as jest.Mock).mockResolvedValue({ items: [{ metadata: { name: 'nrt-l2' } }] });
    expect(await nadExists('vm-demo', 'localnet-1')).toBe(false);
  });

  it('returns false on a list error rather than throwing', async () => {
    (k8sList as jest.Mock).mockRejectedValue(new Error('boom'));
    expect(await nadExists('vm-demo', 'localnet-1')).toBe(false);
  });

  it('returns false for empty namespace or name without calling the API', async () => {
    expect(await nadExists('', 'localnet-1')).toBe(false);
    expect(await nadExists('vm-demo', '')).toBe(false);
    expect(k8sList).not.toHaveBeenCalled();
  });
});
