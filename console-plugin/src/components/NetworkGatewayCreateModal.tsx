import React, { useState, useEffect } from 'react';
import {
  Modal,
  ModalVariant,
  Form,
  FormGroup,
  FormSelect,
  FormSelectOption,
  TextInput,
  Switch,
  Button,
  Alert,
  AlertVariant,
  Divider,
  ExpandableSection,
  Grid,
  GridItem,
  ToggleGroup,
  ToggleGroupItem,
  Label,
  FormHelperText,
  HelperText,
  HelperTextItem,
} from '@patternfly/react-core';
import { PlusCircleIcon, MinusCircleIcon } from '@patternfly/react-icons';
import { useNamespaces, useNetworkDefinitions } from '../api/hooks';
import type { NetworkDefinition } from '../api/types';
import apiClient from '../api/client';
import { isValidCidr } from '../validation/cidr';

interface NetworkEntry {
  name: string;
  kind: 'ClusterUserDefinedNetwork' | 'UserDefinedNetwork';
  namespace: string;
  address: string;
  topology?: 'LocalNet' | 'Layer2';
}

interface NetworkGatewayCreateModalProps {
  isOpen: boolean;
  onClose: () => void;
  onCreated: () => void;
}

const defaultNetwork: NetworkEntry = { name: '', kind: 'ClusterUserDefinedNetwork', namespace: '', address: '' };

const NetworkGatewayCreateModal: React.FC<NetworkGatewayCreateModalProps> = ({ isOpen, onClose, onCreated }) => {
  const { namespaces } = useNamespaces();
  const { networks: netDefs, loading: netDefsLoading, error: netDefsError } = useNetworkDefinitions();

  // Mode
  const [mode, setMode] = useState<'Gateway' | 'Router'>('Gateway');

  // Common fields
  const [name, setName] = useState('');
  const [namespace, setNamespace] = useState('default');

  // Networks
  const [networks, setNetworks] = useState<NetworkEntry[]>([{ ...defaultNetwork }]);

  // Uplink (Gateway mode only) — a LocalNet CUDN/UDN selected from the list.
  const [uplink, setUplink] = useState<{ name: string; kind: string; namespace: string } | null>(null);
  const [fipEnabled, setFipEnabled] = useState(false);
  const [parEnabled, setParEnabled] = useState(false);
  const [parPrefixLength, setParPrefixLength] = useState('29');

  // DHCP
  const [dhcpEnabled, setDhcpEnabled] = useState(false);
  const [dhcpLeaseTime, setDhcpLeaseTime] = useState('12h');

  // Metrics
  const [metricsEnabled, setMetricsEnabled] = useState(false);

  // Form state
  const [submitting, setSubmitting] = useState(false);
  const [submitError, setSubmitError] = useState<string | null>(null);

  // Tracks whether the uplink default-fill has already run for this modal
  // "session" (since it was last opened), so a background poll of netDefs
  // doesn't fight a user who deliberately cleared the uplink field.
  const autoFilledUplinkRef = React.useRef(false);

  // Validation
  const nameValid = !name || /^[a-z0-9][a-z0-9-]*[a-z0-9]$/.test(name) || name.length < 2;
  const nameError = name.length >= 2 && !nameValid
    ? 'Must be lowercase alphanumeric with hyphens; start and end with alphanumeric'
    : null;

  const filledNetworks = networks.filter((n) => n.name && n.address);
  const badAddress = filledNetworks.find((n) => !isValidCidr(n.address));
  const addressError = badAddress ? `Address "${badAddress.address}" must be an IP with mask, e.g. 10.240.64.1/24.` : null;
  const uplinkMissing = mode === 'Gateway' && !uplink;
  const noNetworks = filledNetworks.length === 0;

  // Default win: if there's exactly one LocalNet available and no uplink chosen yet
  // in Gateway mode, pre-fill it so the common case needs no manual lookup.
  // Only auto-fill once per modal open — useNetworkDefinitions() polls every ~10s
  // and returns a fresh array each tick, so without the ref guard this would
  // re-populate the field even after the user deliberately cleared it.
  useEffect(() => {
    if (autoFilledUplinkRef.current) return;
    if (mode !== 'Gateway' || uplink !== null) return;
    const localNets = (netDefs || []).filter((n) => n.topology === 'LocalNet');
    if (localNets.length === 1) {
      const only = localNets[0];
      setUplink({ name: only.name, kind: only.kind, namespace: only.namespace || '' });
      autoFilledUplinkRef.current = true;
    }
  }, [netDefs, mode]); // eslint-disable-line react-hooks/exhaustive-deps

  const resetForm = () => {
    setMode('Gateway');
    setName('');
    setNamespace('default');
    setNetworks([{ ...defaultNetwork }]);
    setUplink(null);
    setFipEnabled(false);
    setParEnabled(false);
    setParPrefixLength('29');
    setDhcpEnabled(false);
    setDhcpLeaseTime('12h');
    setMetricsEnabled(false);
    setSubmitting(false);
    setSubmitError(null);
    autoFilledUplinkRef.current = false;
  };

  const handleClose = () => {
    resetForm();
    onClose();
  };

  const addNetwork = () => {
    setNetworks((prev) => [...prev, { ...defaultNetwork }]);
  };

  const removeNetwork = (idx: number) => {
    setNetworks((prev) => prev.filter((_, i) => i !== idx));
  };

  const updateNetwork = (idx: number, field: keyof NetworkEntry, value: string) => {
    setNetworks((prev) => prev.map((n, i) => (i === idx ? { ...n, [field]: value } : n)));
  };

  const networkKey = (kind: string, namespace: string, name: string) =>
    `${kind}/${namespace || ''}/${name}`;

  const selectNetwork = (idx: number, key: string) => {
    const nd: NetworkDefinition | undefined = (netDefs || []).find(
      (n) => networkKey(n.kind, n.namespace || '', n.name) === key,
    );
    setNetworks((prev) =>
      prev.map((n, i) =>
        i === idx
          ? nd
            ? { ...n, name: nd.name, kind: nd.kind, namespace: nd.namespace || '', topology: nd.topology }
            : { ...n, name: '', namespace: '', topology: undefined }
          : n,
      ),
    );
  };

  const networkPlaceholder = netDefsLoading
    ? 'Loading networks…'
    : netDefsError
    ? 'Failed to load networks'
    : !(netDefs && netDefs.length)
    ? 'No networks found — create a CUDN/UDN first'
    : 'Select a network';

  // Uplink is a VPC-facing LocalNet CUDN/UDN (per UplinkSpec); offer only those.
  const uplinkOptions = (netDefs || []).filter((n) => n.topology === 'LocalNet');

  const uplinkPlaceholder = netDefsLoading
    ? 'Loading networks…'
    : netDefsError
    ? 'Failed to load networks'
    : !uplinkOptions.length
    ? 'No LocalNet networks found'
    : 'Select an uplink network';

  const selectUplink = (key: string) => {
    const nd = (netDefs || []).find((n) => networkKey(n.kind, n.namespace || '', n.name) === key);
    setUplink(nd ? { name: nd.name, kind: nd.kind, namespace: nd.namespace || '' } : null);
  };

  const hasLayer2 = networks.some((n) => n.topology === 'Layer2');

  useEffect(() => {
    if (!hasLayer2 && dhcpEnabled) setDhcpEnabled(false);
  }, [hasLayer2, dhcpEnabled]);

  // Drop selections whose network no longer exists once a fresh list has loaded,
  // so a deleted CUDN/UDN can't be silently submitted with a stale name/address.
  useEffect(() => {
    if (!netDefs || netDefs.length === 0) return;
    const keys = new Set(netDefs.map((n) => networkKey(n.kind, n.namespace || '', n.name)));
    setNetworks((prev) => {
      let changed = false;
      const next = prev.map((n) => {
        if (n.name && !keys.has(networkKey(n.kind, n.namespace, n.name))) {
          changed = true;
          return { ...n, name: '', namespace: '', topology: undefined };
        }
        return n;
      });
      return changed ? next : prev;
    });
    setUplink((prev) =>
      prev && !keys.has(networkKey(prev.kind, prev.namespace, prev.name)) ? null : prev,
    );
  }, [netDefs]);

  const handleSubmit = async () => {
    if (!name || !namespace) return;
    setSubmitting(true);
    setSubmitError(null);

    const spec: Record<string, unknown> = {
      networks: networks
        .filter((n) => n.name && n.address)
        .map((n) => ({
          name: n.name,
          kind: n.kind,
          ...(n.namespace ? { namespace: n.namespace } : {}),
          address: n.address,
          ...(dhcpEnabled && n.topology === 'LocalNet' ? { dhcp: { enabled: false } } : {}),
        })),
    };

    if (mode === 'Gateway' && uplink) {
      spec.uplink = {
        network: uplink.name,
        ...(uplink.namespace ? { namespace: uplink.namespace } : {}),
        ...(fipEnabled ? { floatingIP: { enabled: true } } : {}),
        ...(parEnabled ? { publicAddressRange: { enabled: true, prefixLength: parseInt(parPrefixLength, 10) } } : {}),
      };
    }

    if (dhcpEnabled) {
      spec.dhcp = { enabled: true, ...(dhcpLeaseTime ? { leaseTime: dhcpLeaseTime } : {}) };
    }

    if (metricsEnabled) {
      spec.metrics = { enabled: true };
    }

    const resp = await apiClient.createNetworkGateway({ name, namespace, spec });
    setSubmitting(false);

    if (resp.error) {
      setSubmitError(resp.error.message);
    } else {
      resetForm();
      onCreated();
    }
  };

  const namespaceOptions = namespaces?.length
    ? namespaces.map((ns) => ({ value: ns.name, label: ns.name }))
    : [{ value: 'default', label: 'default' }];

  return (
    <Modal
      variant={ModalVariant.large}
      title="Create Network Gateway"
      isOpen={isOpen}
      onClose={handleClose}
      showClose
      actions={[
        <Button
          key="create"
          variant="primary"
          isLoading={submitting}
          isDisabled={submitting || !name || !namespace || !!nameError || !!addressError || uplinkMissing || noNetworks}
          onClick={handleSubmit}
        >
          Create
        </Button>,
        <Button
          key="cancel"
          variant="link"
          isDisabled={submitting}
          onClick={handleClose}
        >
          Cancel
        </Button>,
      ]}
    >
      <div style={{ maxHeight: '70vh', overflow: 'auto' }}>
        {submitError && (
          <Alert
            variant={AlertVariant.danger}
            title="Create failed"
            style={{ marginBottom: '16px' }}
          >
            {submitError}
          </Alert>
        )}

        <Form>
          {/* Mode Toggle */}
          <FormGroup label="Mode" fieldId="ng-mode">
            <ToggleGroup aria-label="Gateway mode">
              <ToggleGroupItem
                text="Full Gateway"
                isSelected={mode === 'Gateway'}
                onChange={() => setMode('Gateway')}
              />
              <ToggleGroupItem
                text="Internal Router"
                isSelected={mode === 'Router'}
                onChange={() => setMode('Router')}
              />
            </ToggleGroup>
            <div style={{ marginTop: '8px' }}>
              <Label isCompact color={mode === 'Gateway' ? 'green' : 'blue'}>
                {mode === 'Gateway'
                  ? 'Full Gateway: includes VPC uplink with optional FIP/PAR'
                  : 'Internal Router: no VPC uplink, routes between internal networks only'}
              </Label>
            </div>
          </FormGroup>

          <Divider style={{ margin: '16px 0' }} />

          {/* Common fields */}
          <FormGroup label="Name" fieldId="ng-name" isRequired>
            <TextInput
              id="ng-name"
              value={name}
              onChange={(_e, v) => setName(v)}
              placeholder="my-network-gateway"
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

          <FormGroup label="Namespace" fieldId="ng-namespace" isRequired>
            <FormSelect
              id="ng-namespace"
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

          {/* Networks */}
          <FormGroup label="Attached Networks" fieldId="ng-networks">
            {networks.map((net, idx) => (
              <Grid key={idx} hasGutter style={{ marginBottom: '12px', alignItems: 'center' }}>
                <GridItem span={6}>
                  <FormSelect
                    aria-label="Attached network"
                    value={net.name ? networkKey(net.kind, net.namespace, net.name) : ''}
                    isDisabled={netDefsLoading || !!netDefsError || !(netDefs && netDefs.length)}
                    onChange={(_e, v) => selectNetwork(idx, v)}
                  >
                    <FormSelectOption value="" label={networkPlaceholder} isDisabled />
                    {(netDefs || []).map((nd) => (
                      <FormSelectOption
                        key={networkKey(nd.kind, nd.namespace || '', nd.name)}
                        value={networkKey(nd.kind, nd.namespace || '', nd.name)}
                        label={`${nd.name} (${nd.kind === 'ClusterUserDefinedNetwork' ? 'CUDN' : 'UDN'} · ${nd.topology})`}
                      />
                    ))}
                  </FormSelect>
                </GridItem>
                <GridItem span={5}>
                  <TextInput
                    aria-label="Network address"
                    value={net.address}
                    onChange={(_e, v) => updateNetwork(idx, 'address', v)}
                    placeholder="192.168.1.1/24"
                  />
                </GridItem>
                <GridItem span={1}>
                  <Button
                    variant="plain"
                    aria-label="Remove network"
                    isDisabled={networks.length <= 1}
                    onClick={() => removeNetwork(idx)}
                  >
                    <MinusCircleIcon />
                  </Button>
                </GridItem>
              </Grid>
            ))}
            <Button
              variant="link"
              icon={<PlusCircleIcon />}
              onClick={addNetwork}
            >
              Add network
            </Button>
            {(addressError || noNetworks) && (
              <FormHelperText>
                <HelperText>
                  <HelperTextItem variant="error">
                    {addressError || 'Add at least one network with a name and address.'}
                  </HelperTextItem>
                </HelperText>
              </FormHelperText>
            )}
            <FormHelperText>
              <HelperText>
                <HelperTextItem>
                  Address is the router&apos;s IP and subnet mask on each network (e.g. 10.240.64.1/24). VMs use it as their gateway.
                </HelperTextItem>
              </HelperText>
            </FormHelperText>
          </FormGroup>

          {/* Gateway-only: Uplink */}
          {mode === 'Gateway' && (
            <>
              <Divider style={{ margin: '16px 0' }} />
              <FormGroup label="Uplink Network" fieldId="ng-uplink">
                <FormSelect
                  id="ng-uplink"
                  aria-label="Uplink network"
                  value={uplink ? networkKey(uplink.kind, uplink.namespace, uplink.name) : ''}
                  isDisabled={netDefsLoading || !!netDefsError || !uplinkOptions.length}
                  validated={uplinkMissing ? 'error' : 'default'}
                  onChange={(_e, v) => selectUplink(v)}
                >
                  <FormSelectOption value="" label={uplinkPlaceholder} />
                  {uplinkOptions.map((nd) => (
                    <FormSelectOption
                      key={networkKey(nd.kind, nd.namespace || '', nd.name)}
                      value={networkKey(nd.kind, nd.namespace || '', nd.name)}
                      label={`${nd.name} (${nd.kind === 'ClusterUserDefinedNetwork' ? 'CUDN' : 'UDN'} · ${nd.topology})`}
                    />
                  ))}
                </FormSelect>
                {uplinkMissing && (
                  <FormHelperText>
                    <HelperText>
                      <HelperTextItem variant="error">
                        Full Gateway needs an uplink network to route through. Pick a LocalNet, or switch to Internal Router.
                      </HelperTextItem>
                    </HelperText>
                  </FormHelperText>
                )}
              </FormGroup>

              <FormGroup label="Floating IP" fieldId="ng-fip">
                <Switch
                  id="ng-fip"
                  label="Enabled"
                  labelOff="Disabled"
                  isChecked={fipEnabled}
                  onChange={(_e, v) => setFipEnabled(v)}
                />
              </FormGroup>

              <FormGroup label="Public Address Range (PAR)" fieldId="ng-par">
                <Switch
                  id="ng-par"
                  label="Enabled"
                  labelOff="Disabled"
                  isChecked={parEnabled}
                  onChange={(_e, v) => setParEnabled(v)}
                />
                {parEnabled && (
                  <div style={{ marginTop: '8px' }}>
                    <FormSelect
                      id="ng-par-prefix"
                      value={parPrefixLength}
                      onChange={(_e, v) => setParPrefixLength(v)}
                      aria-label="PAR prefix length"
                      style={{ width: '200px' }}
                    >
                      <FormSelectOption value="28" label="/28 (16 IPs)" />
                      <FormSelectOption value="29" label="/29 (8 IPs)" />
                      <FormSelectOption value="30" label="/30 (4 IPs)" />
                    </FormSelect>
                  </div>
                )}
              </FormGroup>
            </>
          )}

          {/* DHCP Section */}
          <Divider style={{ margin: '16px 0' }} />
          <ExpandableSection toggleText="DHCP Configuration" isIndented>
            <FormGroup label="DHCP" fieldId="ng-dhcp">
              <Switch
                id="ng-dhcp"
                aria-label="DHCP"
                label="Enabled"
                labelOff="Disabled"
                isChecked={dhcpEnabled}
                isDisabled={!hasLayer2}
                onChange={(_e, v) => setDhcpEnabled(v)}
              />
              <FormHelperText>
                <HelperText>
                  <HelperTextItem>
                    {hasLayer2
                      ? 'The gateway router pod runs its own DHCP server (dnsmasq) on attached Layer2 networks. This is separate from OVN-Kubernetes IPAM.'
                      : 'DHCP serving applies to Layer2 networks. LocalNet networks use OVN-Kubernetes IPAM.'}
                  </HelperTextItem>
                </HelperText>
              </FormHelperText>
            </FormGroup>
            {dhcpEnabled && (
              <FormGroup label="Lease Time" fieldId="ng-dhcp-lease">
                <TextInput
                  id="ng-dhcp-lease"
                  value={dhcpLeaseTime}
                  onChange={(_e, v) => setDhcpLeaseTime(v)}
                  placeholder="12h"
                  style={{ width: '160px' }}
                />
              </FormGroup>
            )}
          </ExpandableSection>

          {/* Metrics */}
          <Divider style={{ margin: '16px 0' }} />
          <FormGroup label="Metrics" fieldId="ng-metrics">
            <Switch
              id="ng-metrics"
              label="Enabled"
              labelOff="Disabled"
              isChecked={metricsEnabled}
              onChange={(_e, v) => setMetricsEnabled(v)}
            />
          </FormGroup>
        </Form>
      </div>
    </Modal>
  );
};

NetworkGatewayCreateModal.displayName = 'NetworkGatewayCreateModal';

export default NetworkGatewayCreateModal;
