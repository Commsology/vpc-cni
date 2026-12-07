import React, { useEffect, useMemo, useState } from 'react';
import {
  PageSection,
  Title,
  Form,
  FormGroup,
  FormHelperText,
  HelperText,
  HelperTextItem,
  TextInput,
  FormSelect,
  FormSelectOption,
  Radio,
  Button,
  ButtonVariant,
  Alert,
  AlertVariant,
  Spinner,
  ActionGroup,
  Card,
  CardTitle,
  CardBody,
  Modal,
  ModalVariant,
} from '@patternfly/react-core';
import { PlusCircleIcon, MinusCircleIcon } from '@patternfly/react-icons';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { useLocation, useNavigate, useParams } from 'react-router-dom-v5-compat';
import { useLoadBalancer, useNamespaces, useNetworkDefinitions, useNetworkGateways } from '../api/hooks';
import { useDebouncedPreview } from '../api/useDebouncedPreview';
import { apiClient } from '../api/client';
import { LBMemberPreview, LBPool, VPCLoadBalancer } from '../api/types';
import {
  LBFormState,
  LBListenerForm,
  LBPoolForm,
  buildLoadBalancer,
  buildPool,
  emptyLBForm,
  emptyLBListener,
  emptyLBPool,
  exposureChanged,
  placementChanged,
  renamePool,
  picksVMs,
  keptAsIs,
  lbToFormState,
  validateLBForm,
} from '../api/loadBalancerForm';
import VPCNetworkingShell from '../components/VPCNetworkingShell';
import { LB_LIST_PATH } from './LoadBalancersListPage';

const INTERNET_WARNING = 'This puts the selected VMs on the internet.';
const REBUILD_WARNING = 'The load balancer is rebuilt and its address changes.';
const CONFLICT_MESSAGE = 'Someone changed this load balancer since you opened it. Reload to see their change.';

// A new form starts with one empty label row, so the picker is visible at once.
const newForm = (): LBFormState => {
  const f = emptyLBForm();
  f.pools[0].labels = [{ key: '', value: '' }];
  return f;
};

// gateway is the gateway the load balancer is in, or '' for a VPC load balancer.
const PoolPreview: React.FC<{ namespace: string; gateway: string; pool: LBPoolForm; original?: LBPool }> = ({
  namespace,
  gateway,
  pool,
  original,
}) => {
  const picks = picksVMs(pool, original) && namespace.trim() !== '';
  const candidate = useMemo(() => (picks ? buildPool(pool, original) : null), [picks, pool, original]);
  const key = candidate ? namespace + gateway + JSON.stringify(candidate.members.selector) + candidate.members.network : '';
  const { result, unavailable, loading } = useDebouncedPreview<LBPool, LBMemberPreview>(candidate, key, (c) =>
    gateway
      ? apiClient.previewLoadBalancerMembers(namespace.trim(), c, gateway)
      : apiClient.previewLoadBalancerMembers(namespace.trim(), c),
  );
  if (!picksVMs(pool, original)) return <div>No labels: this pool has no VMs.</div>;
  if (!picks) return <div>Choose the namespace to see which VMs match.</div>;
  if (unavailable) {
    return (
      <Alert variant={AlertVariant.warning} isInline title="Member preview is not available">
        {unavailable}
      </Alert>
    );
  }
  if (loading || !result) return <Spinner size="sm" />;
  const leasesNote = result.leasesUnreadable ? (
    <Alert variant={AlertVariant.warning} isInline title="Some VMs may be missing">
      The gateway router cannot be read, so VMs that get their address from its DHCP are not shown.
    </Alert>
  ) : null;
  if (result.members.length === 0) {
    return (
      <>
        {leasesNote}
        <div>No VMs match these labels yet.</div>
      </>
    );
  }
  return (
    <>
      {leasesNote}
      <Table aria-label={`VMs in pool ${pool.name || 'new'}`} variant="compact">
        <Thead>
          <Tr>
            <Th>VM</Th>
            <Th>Address</Th>
          </Tr>
        </Thead>
        <Tbody>
          {result.members.map((m) => (
            <Tr key={m.address}>
              <Td>{m.vm}</Td>
              <Td>{m.address}</Td>
            </Tr>
          ))}
        </Tbody>
      </Table>
    </>
  );
};

const LoadBalancerFormPage: React.FC = () => {
  const { name: editName } = useParams<{ name?: string }>();
  const location = useLocation();
  const navigate = useNavigate();
  const isEdit = !!editName;
  const editNamespace = new URLSearchParams(location.search).get('namespace') || '';
  const { loadBalancer: original, loading } = useLoadBalancer(editName || '', editNamespace);
  // Load the networks once, then stop polling: a refetch re-renders the form
  // while someone types (as in the networked VM form).
  const [networksLoaded, setNetworksLoaded] = useState(false);
  const { networks } = useNetworkDefinitions(networksLoaded);
  useEffect(() => {
    if (networks && !networksLoaded) setNetworksLoaded(true);
  }, [networks, networksLoaded]);
  const { namespaces } = useNamespaces();

  const [form, setForm] = useState<LBFormState>(newForm());
  const [seeded, setSeeded] = useState(!isEdit);
  const [touched, setTouched] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const [confirming, setConfirming] = useState(false);

  useEffect(() => {
    if (isEdit && original && !seeded) {
      setForm(lbToFormState(original));
      setSeeded(true);
    }
  }, [isEdit, original, seeded]);

  const localNets = (networks || []).filter((n) => n.kind === 'ClusterUserDefinedNetwork' && n.topology === 'LocalNet').map((n) => n.name);
  // A gateway load balancer uses a gateway in its own namespace (spec decision 39).
  const { networkGateways } = useNetworkGateways();
  const gateways = (networkGateways || []).filter((g) => g.namespace === form.namespace.trim());
  const chosenGateway = gateways.find((g) => g.name === form.gateway);
  const gatewayNets = (chosenGateway?.networks || []).map((n) => n.name);
  const inGateway = form.placementKind === 'gateway';
  // Members in a gateway are on its networks; a VPC load balancer's on LocalNet networks.
  const poolNets = inGateway ? gatewayNets : localNets;
  const protocols = inGateway ? ['http', 'https', 'tcp', 'udp'] : ['http', 'https', 'tcp'];
  const orig: VPCLoadBalancer | undefined = isEdit ? original || undefined : undefined;

  const set = (patch: Partial<LBFormState>) => {
    setTouched(true);
    setForm((f) => ({ ...f, ...patch }));
  };
  const setPool = (i: number, patch: Partial<LBPoolForm>) => set({ pools: form.pools.map((p, idx) => (idx === i ? { ...p, ...patch } : p)) });
  const setListener = (i: number, patch: Partial<LBListenerForm>) =>
    set({ listeners: form.listeners.map((l, idx) => (idx === i ? { ...l, ...patch } : l)) });

  const problem = validateLBForm(form);
  const needsConfirm = isEdit ? exposureChanged(form, orig) || placementChanged(form, orig) : form.exposure === 'public';

  const save = async () => {
    setConfirming(false);
    setError(null);
    setSubmitting(true);
    const built = buildLoadBalancer(form, orig);
    const resp = isEdit ? await apiClient.updateLoadBalancer(built) : await apiClient.createLoadBalancer(built);
    setSubmitting(false);
    if (resp.error) {
      setError(resp.error.status === 409 ? CONFLICT_MESSAGE : resp.error.message);
      return;
    }
    navigate(LB_LIST_PATH);
  };

  const onSubmit = () => {
    if (problem) {
      setTouched(true);
      return;
    }
    if (needsConfirm) setConfirming(true);
    else save();
  };

  if (isEdit && !seeded) {
    return (
      <VPCNetworkingShell>
        <PageSection>
          {loading ? (
            <Spinner size="xl" />
          ) : (
            <Alert variant={AlertVariant.danger} title="Cannot load the load balancer" isInline>
              {`The load balancer "${editName}" was not found.`}
            </Alert>
          )}
        </PageSection>
      </VPCNetworkingShell>
    );
  }

  const kept = keptAsIs(orig);
  const showProblem = !!problem && touched;

  return (
    <VPCNetworkingShell>
      <PageSection>
        <Title headingLevel="h2" style={{ marginBottom: 16 }}>
          {isEdit ? `Edit load balancer ${editName}` : 'Create load balancer'}
        </Title>
        {error && (
          <Alert variant={AlertVariant.danger} title="Cannot save the load balancer" isInline style={{ marginBottom: 16 }}>
            {error}
          </Alert>
        )}
        <Form
          isWidthLimited
          onSubmit={(e) => {
            e.preventDefault();
            onSubmit();
          }}
        >
          <FormGroup label="Name" isRequired fieldId="lb-name">
            <TextInput id="lb-name" aria-label="Name" value={form.name} isDisabled={isEdit} onChange={(_e, v) => set({ name: v })} />
          </FormGroup>
          <FormGroup label="Namespace" isRequired fieldId="lb-namespace">
            <FormSelect
              id="lb-namespace"
              aria-label="Namespace"
              value={form.namespace}
              isDisabled={isEdit}
              onChange={(_e, v) => set({ namespace: v })}
            >
              <FormSelectOption value="" label="Choose a namespace" isPlaceholder />
              {(namespaces || []).map((n) => (
                <FormSelectOption key={n.name} value={n.name} label={n.name} />
              ))}
              {isEdit && !(namespaces || []).some((n) => n.name === form.namespace) && (
                <FormSelectOption value={form.namespace} label={form.namespace} />
              )}
            </FormSelect>
            <FormHelperText>
              <HelperText>
                <HelperTextItem>The VMs must be in this namespace.</HelperTextItem>
              </HelperText>
            </FormHelperText>
          </FormGroup>

          <FormGroup role="radiogroup" label="Who connects" isRequired fieldId="lb-exposure" isStack>
            <Radio
              id="lb-exposure-public"
              name="lb-exposure"
              label="The internet"
              isChecked={form.exposure === 'public'}
              onChange={() => set({ exposure: 'public' })}
            />
            <Radio
              id="lb-exposure-vpc"
              name="lb-exposure"
              label="The VPC"
              description="Clients in the VPC, or joined to it by Transit Gateway or Direct Link."
              isChecked={form.exposure === 'vpc'}
              onChange={() => set({ exposure: 'vpc' })}
            />
            <Radio
              id="lb-exposure-segment"
              name="lb-exposure"
              label="VMs on a network"
              description="Clients on a gateway network. A gateway serves it."
              isChecked={form.exposure === 'segment'}
              onChange={() => set({ exposure: 'segment', placementKind: 'gateway' })}
            />
          </FormGroup>

          <FormGroup role="radiogroup" label="Where the load balancer sits" fieldId="lb-placement" isStack>
            <Radio
              id="lb-placement-network"
              name="lb-placement"
              label="In a network's subnet"
              isChecked={form.placementKind === 'network'}
              onChange={() => set({ placementKind: 'network' })}
            />
            <Radio
              id="lb-placement-subnet"
              name="lb-placement"
              label="A VPC subnet ID"
              isChecked={form.placementKind === 'subnet'}
              onChange={() => set({ placementKind: 'subnet' })}
            />
            <Radio
              id="lb-placement-gateway"
              name="lb-placement"
              label="In a gateway"
              description="The gateway's router serves it. Needed for UDP and for VMs on a network."
              isChecked={inGateway}
              onChange={() => set({ placementKind: 'gateway' })}
            />
            {form.placementKind === 'network' && (
              <FormSelect id="lb-network" aria-label="Network" value={form.network} onChange={(_e, v) => set({ network: v })}>
                <FormSelectOption value="" label="Choose a LocalNet network" isPlaceholder />
                {localNets.map((n) => (
                  <FormSelectOption key={n} value={n} label={n} />
                ))}
              </FormSelect>
            )}
            {form.placementKind === 'subnet' && (
              <TextInput id="lb-subnet" aria-label="Subnet ID" value={form.subnetID} onChange={(_e, v) => set({ subnetID: v })} />
            )}
            {inGateway && (
              <FormSelect id="lb-gateway" aria-label="Gateway" value={form.gateway} onChange={(_e, v) => set({ gateway: v })}>
                <FormSelectOption value="" label="Choose a gateway in this namespace" isPlaceholder />
                {gateways.map((g) => (
                  <FormSelectOption key={g.name} value={g.name} label={g.name} />
                ))}
              </FormSelect>
            )}
            {inGateway && form.exposure === 'public' && (
              <HelperText>
                <HelperTextItem>
                  {chosenGateway?.floatingIP ? `Listens on the floating IP ${chosenGateway.floatingIP}.` : "Listens on the gateway's floating IP."}
                </HelperTextItem>
              </HelperText>
            )}
            {inGateway && form.exposure !== 'public' && (
              <FormSelect id="lb-gateway-network" aria-label="Gateway network" value={form.network} onChange={(_e, v) => set({ network: v })}>
                <FormSelectOption value="" label="Choose the network it listens on" isPlaceholder />
                {gatewayNets.map((n) => (
                  <FormSelectOption key={n} value={n} label={n} />
                ))}
              </FormSelect>
            )}
            {inGateway && form.exposure !== 'public' && (
              <TextInput
                id="lb-vip"
                aria-label="Address"
                placeholder="address (default: the gateway's address on the network)"
                value={form.vip}
                onChange={(_e, v) => set({ vip: v })}
              />
            )}
          </FormGroup>

          {inGateway && (
            <FormGroup role="radiogroup" label="Source address the VMs see" fieldId="lb-snat" isStack>
              <Radio
                id="lb-snat-automap"
                name="lb-snat"
                label="The gateway's address"
                isChecked={form.sourceNAT === 'automap'}
                onChange={() => set({ sourceNAT: 'automap' })}
              />
              <Radio
                id="lb-snat-transparent"
                name="lb-snat"
                label="The client's address"
                description="The VMs must send their replies through the gateway."
                isChecked={form.sourceNAT === 'transparent'}
                onChange={() => set({ sourceNAT: 'transparent' })}
              />
            </FormGroup>
          )}

          {!inGateway && (
            <FormGroup label="Security groups" fieldId="lb-sgs">
              <TextInput
                id="lb-sgs"
                aria-label="Security groups"
                placeholder="r010-..."
                value={form.securityGroupIDs}
                onChange={(_e, v) => set({ securityGroupIDs: v })}
              />
              <FormHelperText>
                <HelperText>
                  <HelperTextItem>Optional. VPC security group IDs, separated by commas. Empty uses the VPC's default group.</HelperTextItem>
                </HelperText>
              </FormHelperText>
            </FormGroup>
          )}

          {form.pools.map((p, i) => (
            <Card key={i} isFlat>
              <CardTitle>
                Pool {i + 1}
                {form.pools.length > 1 && (
                  <Button
                    variant="plain"
                    aria-label={`Remove pool ${i + 1}`}
                    onClick={() => set({ pools: form.pools.filter((_x, idx) => idx !== i) })}
                  >
                    <MinusCircleIcon />
                  </Button>
                )}
              </CardTitle>
              <CardBody>
                <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
                  <TextInput
                    aria-label={`Pool ${i + 1} name`}
                    placeholder="name"
                    value={p.name}
                    onChange={(_e, v) => {
                      setTouched(true);
                      setForm((f) => renamePool(f, i, v));
                    }}
                  />
                  <FormSelect aria-label={`Pool ${i + 1} protocol`} value={p.protocol} onChange={(_e, v) => setPool(i, { protocol: v as LBPoolForm['protocol'] })}>
                    {protocols.map((x) => (
                      <FormSelectOption key={x} value={x} label={x} />
                    ))}
                  </FormSelect>
                  <FormSelect aria-label={`Pool ${i + 1} algorithm`} value={p.algorithm} onChange={(_e, v) => setPool(i, { algorithm: v })}>
                    <FormSelectOption value="round_robin" label="Round robin" />
                    <FormSelectOption value="weighted_round_robin" label="Weighted round robin" />
                    <FormSelectOption value="least_connections" label="Least connections" />
                  </FormSelect>
                  <FormSelect aria-label={`Pool ${i + 1} network`} value={p.network} onChange={(_e, v) => setPool(i, { network: v })}>
                    <FormSelectOption value="" label="Network of the VMs" isPlaceholder />
                    {poolNets.map((n) => (
                      <FormSelectOption key={n} value={n} label={n} />
                    ))}
                  </FormSelect>
                  <TextInput aria-label={`Pool ${i + 1} port`} placeholder="VM port" value={p.port} onChange={(_e, v) => setPool(i, { port: v })} />
                </div>

                <div style={{ marginTop: 12 }}>Which VMs (every label must match)</div>
                {p.labels.map((l, j) => (
                  <div key={j} style={{ display: 'flex', gap: 8, marginTop: 8 }}>
                    <TextInput
                      aria-label={`Pool ${i + 1} label ${j + 1} key`}
                      placeholder="key"
                      value={l.key}
                      onChange={(_e, v) => setPool(i, { labels: p.labels.map((x, idx) => (idx === j ? { ...x, key: v } : x)) })}
                    />
                    <TextInput
                      aria-label={`Pool ${i + 1} label ${j + 1} value`}
                      placeholder="value"
                      value={l.value}
                      onChange={(_e, v) => setPool(i, { labels: p.labels.map((x, idx) => (idx === j ? { ...x, value: v } : x)) })}
                    />
                    <Button
                      variant="plain"
                      aria-label={`Remove pool ${i + 1} label ${j + 1}`}
                      onClick={() => setPool(i, { labels: p.labels.filter((_x, idx) => idx !== j) })}
                    >
                      <MinusCircleIcon />
                    </Button>
                  </div>
                ))}
                <Button variant="link" icon={<PlusCircleIcon />} onClick={() => setPool(i, { labels: [...p.labels, { key: '', value: '' }] })}>
                  Add label
                </Button>
                <div style={{ marginTop: 8 }}>
                  <PoolPreview namespace={form.namespace} gateway={inGateway ? form.gateway : ''} pool={p} original={orig?.spec.pools.find((x) => x.name === p.from)} />
                </div>

                <div style={{ marginTop: 12 }}>Health check</div>
                <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap', marginTop: 8 }}>
                  <FormSelect
                    aria-label={`Pool ${i + 1} health check type`}
                    value={p.monitor.type}
                    onChange={(_e, v) => setPool(i, { monitor: { ...p.monitor, type: v } })}
                  >
                    {(p.protocol === 'udp' ? ['udp', 'tcp'] : ['http', 'https', 'tcp']).map((x) => (
                      <FormSelectOption key={x} value={x} label={x} />
                    ))}
                  </FormSelect>
                  {p.monitor.type !== 'tcp' && p.monitor.type !== 'udp' && (
                    <TextInput
                      aria-label={`Pool ${i + 1} health check path`}
                      placeholder="/"
                      value={p.monitor.path}
                      onChange={(_e, v) => setPool(i, { monitor: { ...p.monitor, path: v } })}
                    />
                  )}
                  <TextInput
                    aria-label={`Pool ${i + 1} health check port`}
                    placeholder="port (default: VM port)"
                    value={p.monitor.port}
                    onChange={(_e, v) => setPool(i, { monitor: { ...p.monitor, port: v } })}
                  />
                  <TextInput
                    aria-label={`Pool ${i + 1} health check interval`}
                    placeholder="every (s), default 5"
                    value={p.monitor.interval}
                    onChange={(_e, v) => setPool(i, { monitor: { ...p.monitor, interval: v } })}
                  />
                  <TextInput
                    aria-label={`Pool ${i + 1} health check timeout`}
                    placeholder="timeout (s), default 2"
                    value={p.monitor.timeout}
                    onChange={(_e, v) => setPool(i, { monitor: { ...p.monitor, timeout: v } })}
                  />
                  <TextInput
                    aria-label={`Pool ${i + 1} health check retries`}
                    placeholder="retries, default 2"
                    value={p.monitor.retries}
                    onChange={(_e, v) => setPool(i, { monitor: { ...p.monitor, retries: v } })}
                  />
                </div>
              </CardBody>
            </Card>
          ))}
          <Button variant="link" icon={<PlusCircleIcon />} onClick={() => set({ pools: [...form.pools, { ...emptyLBPool(), labels: [{ key: '', value: '' }] }] })}>
            Add pool
          </Button>

          {form.listeners.map((l, i) => (
            <Card key={i} isFlat>
              <CardTitle>
                Listener {i + 1}
                {form.listeners.length > 1 && (
                  <Button
                    variant="plain"
                    aria-label={`Remove listener ${i + 1}`}
                    onClick={() => set({ listeners: form.listeners.filter((_x, idx) => idx !== i) })}
                  >
                    <MinusCircleIcon />
                  </Button>
                )}
              </CardTitle>
              <CardBody>
                <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
                  <TextInput aria-label={`Listener ${i + 1} name`} placeholder="name" value={l.name} onChange={(_e, v) => setListener(i, { name: v })} />
                  <FormSelect
                    aria-label={`Listener ${i + 1} protocol`}
                    value={l.protocol}
                    onChange={(_e, v) => setListener(i, { protocol: v as LBListenerForm['protocol'] })}
                  >
                    {protocols.map((x) => (
                      <FormSelectOption key={x} value={x} label={x} />
                    ))}
                  </FormSelect>
                  <TextInput aria-label={`Listener ${i + 1} port`} placeholder="port" value={l.port} onChange={(_e, v) => setListener(i, { port: v })} />
                  <FormSelect aria-label={`Listener ${i + 1} pool`} value={l.pool} onChange={(_e, v) => setListener(i, { pool: v })}>
                    <FormSelectOption value="" label="Choose a pool" isPlaceholder />
                    {form.pools
                      .filter((p) => p.name.trim() !== '')
                      .map((p) => (
                        <FormSelectOption key={p.name} value={p.name.trim()} label={p.name.trim()} />
                      ))}
                  </FormSelect>
                  {l.protocol === 'https' && inGateway && (
                    <TextInput
                      aria-label={`Listener ${i + 1} TLS Secret`}
                      placeholder="TLS Secret in this namespace"
                      value={l.secretRef}
                      onChange={(_e, v) => setListener(i, { secretRef: v })}
                    />
                  )}
                  {l.protocol === 'https' && !inGateway && (
                    <TextInput
                      aria-label={`Listener ${i + 1} certificate CRN`}
                      placeholder="Secrets Manager certificate CRN"
                      value={l.certificateCRN}
                      onChange={(_e, v) => setListener(i, { certificateCRN: v })}
                    />
                  )}
                </div>
              </CardBody>
            </Card>
          ))}
          <Button variant="link" icon={<PlusCircleIcon />} onClick={() => set({ listeners: [...form.listeners, emptyLBListener()] })}>
            Add listener
          </Button>

          {kept.length > 0 && (
            <div>
              <div>Kept as they are (edit them with oc):</div>
              <ul>
                {kept.map((k) => (
                  <li key={k}>{k}</li>
                ))}
              </ul>
            </div>
          )}

          {showProblem && (
            <HelperText>
              <HelperTextItem variant="error">{problem?.message}</HelperTextItem>
            </HelperText>
          )}
          <ActionGroup>
            <Button variant={ButtonVariant.primary} type="submit" isDisabled={submitting || !!problem} isLoading={submitting}>
              {isEdit ? 'Save' : 'Create'}
            </Button>
            <Button variant={ButtonVariant.link} onClick={() => navigate(LB_LIST_PATH)}>
              Cancel
            </Button>
          </ActionGroup>
        </Form>
      </PageSection>

      <Modal
        variant={ModalVariant.small}
        title={isEdit ? 'Rebuild the load balancer?' : 'Put these VMs on the internet?'}
        isOpen={confirming}
        onClose={() => setConfirming(false)}
        actions={[
          <Button key="go" variant={ButtonVariant.danger} onClick={save}>
            {isEdit ? 'Rebuild' : 'Put on the internet'}
          </Button>,
          <Button key="cancel" variant={ButtonVariant.link} onClick={() => setConfirming(false)}>
            Cancel
          </Button>,
        ]}
      >
        {isEdit && <p>{REBUILD_WARNING}</p>}
        {form.exposure === 'public' && (!isEdit || exposureChanged(form, orig)) && <p>{`${INTERNET_WARNING} Anyone on the internet can reach the listener ports.`}</p>}
      </Modal>
    </VPCNetworkingShell>
  );
};

export default LoadBalancerFormPage;
