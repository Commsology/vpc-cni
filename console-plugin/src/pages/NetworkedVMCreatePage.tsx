import React, { useState, useEffect } from 'react';
import {
  PageSection,
  PageSectionVariants,
  Title,
  Form,
  FormGroup,
  FormHelperText,
  HelperText,
  HelperTextItem,
  TextInput,
  FormSelect,
  FormSelectOption,
  Checkbox,
  Radio,
  Button,
  Alert,
  AlertVariant,
  Divider,
  ExpandableSection,
  TextArea,
  Grid,
  GridItem,
  Spinner,
  ActionGroup,
} from '@patternfly/react-core';
import { PlusCircleIcon, MinusCircleIcon } from '@patternfly/react-icons';
import { useNavigate, useLocation } from 'react-router-dom-v5-compat';
import { useNetworkDefinitions, useNamespaces } from '../api/hooks';
import apiClient from '../api/client';
import { useTenantScope } from '../tenant/scope';
import { CreateVPCVMNetworkRequest, NetworkDefinition, VPCVirtualMachine } from '../api/types';
import {
  listDataSources,
  DataSourceResource,
  listStorageClasses,
  StorageClassResource,
  nadExists,
} from '../api/k8s';
import { buildVMTemplate, DiskSource, defaultUsernameForImage } from '../utils/networkedVMTemplate';
import VPCNetworkingShell from '../components/VPCNetworkingShell';
import { isValidIPv4, prefixInRange } from '../validation/cidr';
import { resolveNetworkHealth } from '../health/resolve';

interface NetworkRow {
  name: string;
  cudnRef: string;
  floatingIP: boolean;
  securityGroups: string;
  ipMode: 'auto' | 'static';
  address: string;
  prefixLength: string; // form string; parsed on submit
  gateway: string;
}

const defaultNetworkRow = (): NetworkRow => ({
  name: '',
  cudnRef: '',
  floatingIP: false,
  securityGroups: '',
  ipMode: 'auto',
  address: '',
  prefixLength: '',
  gateway: '',
});

// networkRowsFromSpec maps a VPCVirtualMachine's spec.networks back into editable
// form rows, used to pre-fill the form when recreating an existing (e.g. failed)
// VM so the user can fix one field and resubmit.
export function networkRowsFromSpec(
  networks?: NonNullable<VPCVirtualMachine['spec']>['networks'],
): NetworkRow[] {
  return (networks || []).map((n) => ({
    name: n.name || '',
    cudnRef: n.cudnRef || '',
    floatingIP: !!n.floatingIP,
    securityGroups: (n.securityGroups || []).join(','),
    ipMode: n.ipConfig?.mode === 'static' ? 'static' : 'auto',
    address: n.ipConfig?.address || '',
    prefixLength: n.ipConfig?.prefixLength ? String(n.ipConfig.prefixLength) : '',
    gateway: n.ipConfig?.gateway || '',
  }));
}

// networkRowError validates one network row against its resolved topology and
// returns a human-readable error, or null when the row is valid. Mirrors the
// operator's per-mode validation so invalid config is caught before submit
// instead of producing a Failed VPCVirtualMachine.
export function networkRowError(
  row: NetworkRow,
  meta: Pick<NetworkDefinition, 'name' | 'topology' | 'ip_mode'> | null,
): string | null {
  if (meta?.topology === 'Layer2' && row.ipMode === 'static') {
    if (!row.address.trim()) {
      return 'A static Layer2 network requires an IP address.';
    }
    if (!row.prefixLength.trim()) {
      return 'A static Layer2 network requires a prefix length.';
    }
    if (!isValidIPv4(row.address) || !prefixInRange(Number(row.prefixLength))) {
      return 'Enter a valid IP (e.g. 10.0.0.5) and a prefix length 0-32.';
    }
  }
  return null;
}

export function rowToNetworkRequest(
  row: NetworkRow,
  meta: Pick<NetworkDefinition, 'name' | 'topology' | 'ip_mode'> | null,
): CreateVPCVMNetworkRequest {
  const isL2 = meta?.topology === 'Layer2';
  const base: CreateVPCVMNetworkRequest = { name: row.name || row.cudnRef, cudnRef: row.cudnRef };
  if (!isL2) {
    // LocalNet (or unknown topology): keep FIP + SG; optional reserved IP
    if (row.floatingIP) base.floatingIP = row.floatingIP;
    if (row.securityGroups) {
      const sgs = row.securityGroups.split(',').map((s) => s.trim()).filter(Boolean);
      if (sgs.length > 0) base.securityGroups = sgs;
    }
    if (row.address) base.ipConfig = { mode: 'static', address: row.address };
  } else if (row.ipMode === 'static') {
    // Layer2 static: map address/prefix/gateway; drop FIP + SG
    base.ipConfig = {
      mode: 'static',
      address: row.address,
      prefixLength: row.prefixLength ? parseInt(row.prefixLength, 10) : undefined,
      gateway: row.gateway || undefined,
    };
  }
  return base;
}

const NetworkedVMCreatePage: React.FC = () => {
  const navigate = useNavigate();
  // Fetch the networks list once, then stop polling. This is a create form —
  // the background 10s refetch re-renders the page and steals focus from input
  // fields while the user is typing. Pause the hook after the first load.
  const [networksLoaded, setNetworksLoaded] = useState(false);
  const { networks: allNetworks, loading: rawNetworksLoading } = useNetworkDefinitions(networksLoaded);
  // A tenant user cannot list the cluster's networks. They choose among the
  // ones the tenant may use, which the BFF sends with the tenant.
  const tenantScope = useTenantScope();
  const networks: NetworkDefinition[] | null = tenantScope.isTenantUser
    ? tenantScope.visible
        .flatMap((t) => [...(t.allow?.networks ?? []), ...(t.allow?.sharedNetworks ?? [])])
        .filter((n, i, all) => all.indexOf(n) === i)
        .map((n) => ({ name: n, kind: 'ClusterUserDefinedNetwork', namespace: '' } as NetworkDefinition))
    : allNetworks;
  const networksLoading = tenantScope.isTenantUser ? false : rawNetworksLoading;
  useEffect(() => {
    if (networks && !networksLoaded) setNetworksLoaded(true);
  }, [networks, networksLoaded]);
  const { namespaces } = useNamespaces();

  // Basic fields
  const [name, setName] = useState('');
  const [namespace, setNamespace] = useState('default');
  const [image, setImage] = useState('');
  const [cpu, setCpu] = useState('1');
  const [memory, setMemory] = useState('2Gi');
  const [diskSource, setDiskSource] = useState<DiskSource>('bootable');
  const [dataSource, setDataSource] = useState('');
  const [diskSize, setDiskSize] = useState('30Gi');
  const [storageClass, setStorageClass] = useState('');
  const [running, setRunning] = useState(true);
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [sshKey, setSshKey] = useState('');
  const [dataSources, setDataSources] = useState<DataSourceResource[]>([]);
  const [storageClasses, setStorageClasses] = useState<StorageClassResource[]>([]);

  useEffect(() => {
    let mounted = true;
    listDataSources()
      .then((ds) => { if (mounted) setDataSources(ds); })
      .catch(() => { /* leave empty — user can switch to container disk or advanced YAML */ });
    listStorageClasses()
      .then((sc) => { if (mounted) setStorageClasses(sc); })
      .catch(() => { /* leave empty — cluster default storage class is used */ });
    return () => { mounted = false; };
  }, []);

  // Pre-fill from a VM passed via router state (the detail page's "Recreate"),
  // so the user can correct one field (usually the namespace) and resubmit.
  const location = useLocation();
  useEffect(() => {
    const prefill = (location.state as { prefill?: VPCVirtualMachine } | null)?.prefill;
    if (!prefill) return;
    if (prefill.metadata?.name) setName(prefill.metadata.name);
    if (prefill.metadata?.namespace) setNamespace(prefill.metadata.namespace);
    const rows = networkRowsFromSpec(prefill.spec?.networks);
    if (rows.length > 0) setNetworkRows(rows);
    // Best-effort restore of the bootable image + disk size from the template.
    const tmpl = prefill.spec?.virtualMachineTemplate as
      | { dataVolumeTemplates?: Array<{ spec?: { sourceRef?: { name?: string }; storage?: { resources?: { requests?: { storage?: string } } } } }> }
      | undefined;
    const dv = tmpl?.dataVolumeTemplates?.[0];
    if (dv?.spec?.sourceRef?.name) {
      setDiskSource('bootable');
      setDataSource(dv.spec.sourceRef.name);
    }
    if (dv?.spec?.storage?.resources?.requests?.storage) {
      setDiskSize(dv.spec.storage.resources.requests.storage);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  // Network rows
  const [networkRows, setNetworkRows] = useState<NetworkRow[]>([defaultNetworkRow()]);

  // Networks whose NetworkAttachmentDefinition is absent in the selected
  // namespace — a VM attaching to them would fail at reconcile, so warn and
  // block submit. Mirrors the operator's NAD-existence check.
  const [unavailableNetworks, setUnavailableNetworks] = useState<string[]>([]);
  const cudnRefsKey = networkRows.map((r) => r.cudnRef).filter(Boolean).join(',');
  useEffect(() => {
    const refs = Array.from(new Set(cudnRefsKey.split(',').filter(Boolean)));
    if (!namespace || refs.length === 0) {
      setUnavailableNetworks([]);
      return;
    }
    let active = true;
    Promise.all(refs.map(async (ref) => ({ ref, ok: await nadExists(namespace, ref) }))).then((results) => {
      if (active) setUnavailableNetworks(results.filter((r) => !r.ok).map((r) => r.ref));
    });
    return () => {
      active = false;
    };
  }, [namespace, cudnRefsKey]);

  // Advanced YAML
  const [advancedExpanded, setAdvancedExpanded] = useState(false);
  const [advancedYaml, setAdvancedYaml] = useState('');

  // Submission
  const [submitting, setSubmitting] = useState(false);
  const [submitError, setSubmitError] = useState<string | null>(null);

  // Name validation
  const nameError =
    name.length >= 2 && !/^[a-z0-9][a-z0-9-]*[a-z0-9]$/.test(name)
      ? 'Must be lowercase alphanumeric with hyphens; start and end with alphanumeric'
      : null;

  const addNetworkRow = () => {
    setNetworkRows((prev) => [...prev, defaultNetworkRow()]);
  };

  const removeNetworkRow = (idx: number) => {
    setNetworkRows((prev) => prev.filter((_, i) => i !== idx));
  };

  const updateNetworkRow = <K extends keyof NetworkRow>(idx: number, field: K, value: NetworkRow[K]) => {
    setNetworkRows((prev) =>
      prev.map((row, i) => (i === idx ? { ...row, [field]: value } : row)),
    );
  };

  // Look up topology + ip_mode from the already-loaded networks list
  const netMeta = (cudnRef: string): Pick<NetworkDefinition, 'name' | 'topology' | 'ip_mode'> | null =>
    (networks || []).find((n) => n.name === cudnRef) ?? null;

  const handleSubmit = async () => {
    if (!name || !namespace) return;

    let virtualMachineTemplate: Record<string, unknown>;
    if (advancedYaml.trim()) {
      try {
        virtualMachineTemplate = JSON.parse(advancedYaml) as Record<string, unknown>;
      } catch {
        setSubmitError('Advanced JSON is not valid JSON. Please fix it or clear the field to use basic fields.');
        return;
      }
    } else {
      if (diskSource === 'bootable' && !dataSource) {
        setSubmitError('Select a bootable volume (operating system), or switch to a container disk image.');
        return;
      }
      virtualMachineTemplate = buildVMTemplate({
        diskSource,
        vmName: name,
        cpu,
        memory,
        running,
        dataSourceName: dataSource,
        diskSize,
        storageClass,
        image,
        // Default to the image's conventional cloud user when left blank, so
        // cloud-init declares a username the console can show and the guest can
        // log in with (instead of "No username set").
        username: username || defaultUsernameForImage(dataSource),
        password,
        sshKey,
      });
    }

    const vmNetworks: CreateVPCVMNetworkRequest[] = networkRows
      .filter((row) => row.cudnRef)
      .map((row) => rowToNetworkRequest(row, netMeta(row.cudnRef)));

    if (vmNetworks.length === 0) {
      setSubmitError('At least one network with a CUDN selected is required.');
      return;
    }

    const rowErr = networkRows
      .filter((r) => r.cudnRef)
      .map((r) => networkRowError(r, netMeta(r.cudnRef)))
      .find((e) => e !== null);
    if (rowErr) {
      setSubmitError(rowErr);
      return;
    }

    if (unavailableNetworks.length > 0) {
      setSubmitError(
        `Network "${unavailableNetworks.join('", "')}" is not available in namespace "${namespace}". ` +
          'Choose a namespace the network targets, or a different network.',
      );
      return;
    }

    setSubmitting(true);
    setSubmitError(null);

    try {
      const resp = await apiClient.createVPCVM({
        name,
        namespace,
        virtualMachineTemplate,
        networks: vmNetworks,
      });

      if (resp.error) {
        setSubmitError(resp.error.message);
      } else {
        // Go to the VPCVirtualMachine detail page — it reflects the async
        // reconcile outcome (Provisioning -> Ready, or Failed with the reason).
        // redirectOnReady (in the URL, so it survives a refresh) tells that page
        // to jump to the KubeVirt VM once the operator has created it, so a
        // successful create lands on the VM while a failure stays on the detail
        // page with the reason (no 404).
        navigate(`/vpc-networking/networked-vms/${namespace}/${name}?redirectOnReady=1`);
      }
    } catch (err) {
      setSubmitError(err instanceof Error ? err.message : 'An unexpected error occurred.');
    } finally {
      setSubmitting(false);
    }
  };

  const cudnOptions = (networks || []).filter(
    (n) => n.kind === 'ClusterUserDefinedNetwork' || n.kind === 'UserDefinedNetwork',
  );

  const namespaceOptions = namespaces?.length
    ? namespaces.map((ns) => ({ value: ns.name, label: ns.name }))
    : [{ value: 'default', label: 'default' }];

  const isSubmitDisabled =
    submitting ||
    !name ||
    !namespace ||
    !!nameError ||
    (diskSource === 'bootable' && !dataSource) ||
    networkRows.filter((r) => r.cudnRef).length === 0 ||
    networkRows.filter((r) => r.cudnRef).some((r) => networkRowError(r, netMeta(r.cudnRef)) !== null) ||
    unavailableNetworks.length > 0;

  return (
    <VPCNetworkingShell>
      <PageSection variant={PageSectionVariants.light}>
        <Title headingLevel="h1" size="2xl" style={{ marginBottom: '24px' }}>
          Create Networked VM
        </Title>

        {submitError && (
          <Alert
            variant={AlertVariant.danger}
            title="Create failed"
            style={{ marginBottom: '16px' }}
          >
            {submitError}
          </Alert>
        )}

        <Form style={{ maxWidth: '720px' }}>
          {/* Identity */}
          <FormGroup label="Name" fieldId="vm-name" isRequired>
            <TextInput
              id="vm-name"
              value={name}
              onChange={(_e, v) => setName(v)}
              placeholder="my-vm"
              validated={nameError ? 'error' : 'default'}
              isRequired
            />
            {nameError && (
              <FormHelperText>
                <HelperText>
                  <HelperTextItem variant="error">{nameError}</HelperTextItem>
                </HelperText>
              </FormHelperText>
            )}
          </FormGroup>

          <FormGroup label="Namespace" fieldId="vm-namespace" isRequired>
            <FormSelect
              id="vm-namespace"
              value={namespace}
              onChange={(_e, v) => setNamespace(v)}
              aria-label="Select namespace"
            >
              {namespaceOptions.map((opt) => (
                <FormSelectOption key={opt.value} value={opt.value} label={opt.label} />
              ))}
            </FormSelect>
          </FormGroup>

          <Divider style={{ margin: '16px 0' }} />

          {/* VM Resources */}
          {/* Disk source */}
          <FormGroup label="Disk source" fieldId="vm-disk-source" isRequired>
            <Radio
              id="disk-source-bootable"
              name="disk-source"
              label="Bootable volume (from cluster catalog)"
              isChecked={diskSource === 'bootable'}
              onChange={() => setDiskSource('bootable')}
            />
            <Radio
              id="disk-source-container"
              name="disk-source"
              label="Container disk image"
              isChecked={diskSource === 'container'}
              onChange={() => setDiskSource('container')}
              style={{ marginTop: '8px' }}
            />
          </FormGroup>

          {diskSource === 'bootable' ? (
            <>
              <FormGroup label="Operating system" fieldId="vm-datasource" isRequired>
                <FormSelect
                  id="vm-datasource"
                  aria-label="Operating system"
                  value={dataSource}
                  onChange={(_e, v) => setDataSource(v)}
                >
                  <FormSelectOption value="" label="-- Select bootable volume --" />
                  {dataSources.map((ds) => (
                    <FormSelectOption key={ds.metadata.name} value={ds.metadata.name} label={ds.metadata.name} />
                  ))}
                </FormSelect>
                <FormHelperText>
                  <HelperText>
                    <HelperTextItem>
                      Golden image from openshift-virtualization-os-images (cloned into a new persistent volume).
                    </HelperTextItem>
                  </HelperText>
                </FormHelperText>
              </FormGroup>
              <Grid hasGutter>
                <GridItem span={6}>
                  <FormGroup label="Disk size" fieldId="vm-disk-size">
                    <TextInput
                      id="vm-disk-size"
                      value={diskSize}
                      onChange={(_e, v) => setDiskSize(v)}
                      placeholder="30Gi"
                    />
                  </FormGroup>
                </GridItem>
                <GridItem span={6}>
                  <FormGroup label="Storage class" fieldId="vm-storage-class">
                    <FormSelect
                      id="vm-storage-class"
                      aria-label="Storage class"
                      value={storageClass}
                      onChange={(_e, v) => setStorageClass(v)}
                    >
                      <FormSelectOption value="" label="Use default storage class" />
                      {storageClasses.map((sc) => (
                        <FormSelectOption key={sc.metadata.name} value={sc.metadata.name} label={sc.metadata.name} />
                      ))}
                    </FormSelect>
                  </FormGroup>
                </GridItem>
              </Grid>
            </>
          ) : (
            <FormGroup label="Container Disk Image" fieldId="vm-image">
              <TextInput
                id="vm-image"
                value={image}
                onChange={(_e, v) => setImage(v)}
                placeholder="quay.io/containerdisks/fedora:latest"
              />
              <FormHelperText>
                <HelperText>
                  <HelperTextItem>OCI container image containing a VM disk image (containerDisk)</HelperTextItem>
                </HelperText>
              </FormHelperText>
            </FormGroup>
          )}

          <Grid hasGutter>
            <GridItem span={4}>
              <FormGroup label="CPU (cores)" fieldId="vm-cpu">
                <TextInput
                  id="vm-cpu"
                  type="number"
                  value={cpu}
                  onChange={(_e, v) => setCpu(v)}
                  placeholder="1"
                  min={1}
                />
              </FormGroup>
            </GridItem>
            <GridItem span={4}>
              <FormGroup label="Memory" fieldId="vm-memory">
                <TextInput
                  id="vm-memory"
                  value={memory}
                  onChange={(_e, v) => setMemory(v)}
                  placeholder="2Gi"
                />
              </FormGroup>
            </GridItem>
          </Grid>

          <Divider style={{ margin: '16px 0' }} />

          {/* Credentials (cloud-init) — optional, applies to both disk sources */}
          <Title headingLevel="h3" size="md">Credentials (cloud-init)</Title>
          <Grid hasGutter>
            <GridItem span={6}>
              <FormGroup label="Username" fieldId="vm-username">
                <TextInput
                  id="vm-username"
                  value={username}
                  onChange={(_e, v) => setUsername(v)}
                  placeholder={defaultUsernameForImage(dataSource) || 'e.g. fedora'}
                />
                <FormHelperText>
                  <HelperText>
                    <HelperTextItem>
                      {defaultUsernameForImage(dataSource)
                        ? `Leave blank to use the image default "${defaultUsernameForImage(dataSource)}".`
                        : 'Leave blank to use the image default (see the OS documentation).'}
                    </HelperTextItem>
                  </HelperText>
                </FormHelperText>
              </FormGroup>
            </GridItem>
            <GridItem span={6}>
              <FormGroup label="Password" fieldId="vm-password">
                <TextInput id="vm-password" type="password" value={password} onChange={(_e, v) => setPassword(v)} />
              </FormGroup>
            </GridItem>
          </Grid>
          <FormGroup label="SSH public key" fieldId="vm-ssh-key">
            <TextArea
              id="vm-ssh-key"
              value={sshKey}
              onChange={(_e, v) => setSshKey(v)}
              placeholder="ssh-rsa AAAA..."
              rows={2}
            />
            <FormHelperText>
              <HelperText>
                <HelperTextItem>Optional. Injected via cloud-init so you can log into the VM.</HelperTextItem>
              </HelperText>
            </FormHelperText>
          </FormGroup>

          <Divider style={{ margin: '16px 0' }} />

          {/* Networks */}
          <FormGroup label="Networks" fieldId="vm-networks" isRequired>
            {networksLoading ? (
              <Spinner size="sm" />
            ) : (
              <>
                {networkRows.map((row, idx) => {
                  const meta = netMeta(row.cudnRef);
                  const topology = meta?.topology;
                  const networkDef = (networks || []).find((n) => n.name === row.cudnRef) ?? null;
                  return (
                    <div key={idx} style={{ marginBottom: '16px' }}>
                      {/* Row 1: Name + CUDN select + Remove */}
                      <Grid hasGutter style={{ alignItems: 'center' }}>
                        <GridItem span={3}>
                          <TextInput
                            aria-label="Network attachment name"
                            value={row.name}
                            onChange={(_e, v) => updateNetworkRow(idx, 'name', v)}
                            placeholder="net0"
                          />
                        </GridItem>
                        <GridItem span={7}>
                          <FormSelect
                            aria-label="CUDN"
                            value={row.cudnRef}
                            onChange={(_e, v) => updateNetworkRow(idx, 'cudnRef', v)}
                          >
                            <FormSelectOption value="" label="-- Select CUDN --" />
                            {cudnOptions.map((n) => (
                              <FormSelectOption
                                key={n.name}
                                value={n.name}
                                label={`${n.name}${n.kind === 'UserDefinedNetwork' ? ` (${n.namespace})` : ''}`}
                              />
                            ))}
                          </FormSelect>
                        </GridItem>
                        <GridItem span={2}>
                          <Button
                            variant="plain"
                            aria-label="Remove network row"
                            isDisabled={networkRows.length <= 1}
                            onClick={() => removeNetworkRow(idx)}
                          >
                            <MinusCircleIcon />
                          </Button>
                        </GridItem>
                      </Grid>

                      {row.cudnRef && unavailableNetworks.includes(row.cudnRef) && (
                        <Alert
                          variant="warning"
                          isInline
                          isPlain
                          title={`"${row.cudnRef}" is not available in namespace "${namespace}" — the VM would fail to attach. Pick a namespace this network targets.`}
                          style={{ marginTop: '8px' }}
                        />
                      )}

                      {row.cudnRef && networkDef && ['working', 'attention'].includes(resolveNetworkHealth(networkDef).state) && (
                        <Alert
                          variant="warning"
                          isInline
                          isPlain
                          title="This network isn't Ready yet; the VM may wait or fail to attach."
                          style={{ marginTop: '8px' }}
                        />
                      )}

                      {/* LocalNet controls: Floating IP + optional Reserved IP */}
                      {topology === 'LocalNet' && (
                        <Grid hasGutter style={{ alignItems: 'center', marginTop: '8px' }}>
                          <GridItem span={3}>
                            <Checkbox
                              id={`vm-fip-${idx}`}
                              label="Floating IP"
                              isChecked={row.floatingIP}
                              onChange={(_e, v) => updateNetworkRow(idx, 'floatingIP', v)}
                            />
                          </GridItem>
                          <GridItem span={6}>
                            <TextInput
                              aria-label="Reserved IP (optional)"
                              value={row.address}
                              onChange={(_e, v) => updateNetworkRow(idx, 'address', v)}
                              placeholder="Reserved IP (optional)"
                            />
                          </GridItem>
                        </Grid>
                      )}

                      {/* Layer2 controls: DHCP/Static radio + static fields + IPAM warning */}
                      {topology === 'Layer2' && (
                        <div style={{ marginTop: '8px' }}>
                          <div style={{ display: 'flex', gap: '16px' }}>
                            <Radio
                              id={`vm-ipmode-auto-${idx}`}
                              name={`vm-ipmode-${idx}`}
                              label="DHCP"
                              isChecked={row.ipMode === 'auto'}
                              onChange={() => updateNetworkRow(idx, 'ipMode', 'auto')}
                            />
                            <Radio
                              id={`vm-ipmode-static-${idx}`}
                              name={`vm-ipmode-${idx}`}
                              label="Static"
                              isChecked={row.ipMode === 'static'}
                              onChange={() => updateNetworkRow(idx, 'ipMode', 'static')}
                            />
                          </div>
                          {row.ipMode === 'auto' && meta?.ip_mode === 'none' && (
                            <Alert
                              variant={AlertVariant.warning}
                              isInline
                              title="This network has no OVN IPAM; choose Static or enable IPAM."
                              style={{ marginTop: '8px' }}
                            />
                          )}
                          {row.ipMode === 'static' && (
                            <Grid hasGutter style={{ marginTop: '8px' }}>
                              <GridItem span={4}>
                                <TextInput
                                  aria-label="Address"
                                  value={row.address}
                                  onChange={(_e, v) => updateNetworkRow(idx, 'address', v)}
                                  placeholder="192.168.1.10 (required)"
                                  validated={row.address.trim() ? 'default' : 'error'}
                                />
                              </GridItem>
                              <GridItem span={4}>
                                <TextInput
                                  aria-label="Prefix length"
                                  type="number"
                                  value={row.prefixLength}
                                  onChange={(_e, v) => updateNetworkRow(idx, 'prefixLength', v)}
                                  placeholder="24 (required)"
                                  validated={row.prefixLength.trim() ? 'default' : 'error'}
                                />
                              </GridItem>
                              <GridItem span={4}>
                                <TextInput
                                  aria-label="Gateway"
                                  value={row.gateway}
                                  onChange={(_e, v) => updateNetworkRow(idx, 'gateway', v)}
                                  placeholder="192.168.1.1"
                                />
                              </GridItem>
                            </Grid>
                          )}
                        </div>
                      )}
                    </div>
                  );
                })}
                <Button variant="link" icon={<PlusCircleIcon />} onClick={addNetworkRow}>
                  Add network
                </Button>
                <FormHelperText>
                  <HelperText>
                    <HelperTextItem>
                      At least one network with a CUDN selected is required.
                    </HelperTextItem>
                  </HelperText>
                </FormHelperText>
              </>
            )}
          </FormGroup>

          <Divider style={{ margin: '16px 0' }} />

          {/* Advanced: raw JSON override */}
          <ExpandableSection
            toggleText="Advanced: VirtualMachineTemplate JSON"
            isExpanded={advancedExpanded}
            onToggle={(_e, expanded) => setAdvancedExpanded(expanded)}
            isIndented
          >
            <FormGroup label="virtualMachineTemplate (JSON)" fieldId="vm-advanced-yaml">
              <TextArea
                id="vm-advanced-yaml"
                value={advancedYaml}
                onChange={(_e, v) => setAdvancedYaml(v)}
                placeholder={'{\n  "running": false,\n  "template": { ... }\n}'}
                rows={12}
                style={{ fontFamily: 'monospace', fontSize: '13px' }}
              />
              <FormHelperText>
                <HelperText>
                  <HelperTextItem>
                    When provided, this JSON overrides the template assembled from the basic fields above.
                    Must be a valid JSON object matching the KubeVirt VirtualMachineSpec.
                  </HelperTextItem>
                </HelperText>
              </FormHelperText>
            </FormGroup>
          </ExpandableSection>

          <Divider style={{ margin: '16px 0' }} />

          <Checkbox
            id="vm-running"
            label="Start VirtualMachine after creation"
            isChecked={running}
            onChange={(_e, v) => setRunning(v)}
          />

          <ActionGroup>
            <Button
              variant="primary"
              isLoading={submitting}
              isDisabled={isSubmitDisabled}
              onClick={handleSubmit}
            >
              Create
            </Button>
            <Button
              variant="link"
              isDisabled={submitting}
              onClick={() => navigate('/vpc-networking/networked-vms')}
            >
              Cancel
            </Button>
          </ActionGroup>
        </Form>
      </PageSection>
    </VPCNetworkingShell>
  );
};

NetworkedVMCreatePage.displayName = 'NetworkedVMCreatePage';

export default NetworkedVMCreatePage;
