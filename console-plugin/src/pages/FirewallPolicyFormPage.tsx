import React, { useEffect, useMemo, useRef, useState } from 'react';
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
  Checkbox,
  Button,
  ButtonVariant,
  Alert,
  AlertVariant,
  Divider,
  Spinner,
  ActionGroup,
  Card,
  CardTitle,
  CardBody,
} from '@patternfly/react-core';
import { PlusCircleIcon, MinusCircleIcon, ArrowUpIcon, ArrowDownIcon } from '@patternfly/react-icons';
import { useNavigate, useParams } from 'react-router-dom-v5-compat';
import { useWorkloadGroups } from '../api/hooks';
import { useDebouncedPreview } from '../api/useDebouncedPreview';
import { getFirewallPolicy, createFirewallPolicy, updateFirewallPolicy } from '../api/k8s';
import apiClient from '../api/client';
import { FirewallPolicy, FirewallPreview } from '../api/types';
import {
  FirewallFormState,
  FwRuleForm,
  FwPeerForm,
  FwServiceForm,
  FW_CATEGORIES,
  FW_ACTIONS,
  FW_DIRECTIONS,
  FW_PROTOCOLS,
  emptyFirewallForm,
  emptyFwRule,
  emptyFwPeer,
  emptyFwService,
  moveRule,
  policyToFormState,
  buildFirewallPolicy,
  validateFirewallForm,
} from '../api/firewallPolicyForm';
import VPCNetworkingShell from '../components/VPCNetworkingShell';

const LIST_PATH = '/vpc-networking/firewall';

const DIRECTION_LABELS: Record<string, string> = {
  in: 'In (traffic coming to the VM)',
  out: 'Out (traffic leaving the VM)',
  both: 'Both directions',
};

const RuleEditor: React.FC<{
  rule: FwRuleForm;
  index: number;
  count: number;
  groupNames: string[];
  onChange: (next: FwRuleForm) => void;
  onRemove: () => void;
  onMove: (delta: number) => void;
}> = ({ rule, index, count, groupNames, onChange, onRemove, onMove }) => {
  const n = index + 1;
  const setPeer = (i: number, patch: Partial<FwPeerForm>) =>
    onChange({ ...rule, peers: rule.peers.map((p, idx) => (idx === i ? { ...p, ...patch } : p)) });
  const setService = (i: number, patch: Partial<FwServiceForm>) =>
    onChange({ ...rule, services: rule.services.map((s, idx) => (idx === i ? { ...s, ...patch } : s)) });
  return (
    <div
      style={{ border: '1px solid var(--pf-v5-global--BorderColor--100)', borderRadius: 4, padding: 12, marginBottom: 8 }}
    >
      <Title headingLevel="h4" size="md" style={{ marginBottom: 8 }}>
        Rule {n}
      </Title>
      <FormGroup label="Rule name" isRequired fieldId={`rule-${n}-name`}>
        <TextInput
          id={`rule-${n}-name`}
          aria-label={`Rule ${n} name`}
          value={rule.name}
          onChange={(_e, v) => onChange({ ...rule, name: v })}
        />
      </FormGroup>
      <FormGroup label="Action" fieldId={`rule-${n}-action`}>
        <FormSelect
          id={`rule-${n}-action`}
          aria-label={`Rule ${n} action`}
          value={rule.action}
          onChange={(_e, v) => onChange({ ...rule, action: v })}
        >
          {FW_ACTIONS.map((a) => (
            <FormSelectOption key={a} value={a} label={a === 'allow' ? 'Allow' : 'Deny'} />
          ))}
        </FormSelect>
      </FormGroup>
      <FormGroup label="Direction" fieldId={`rule-${n}-direction`}>
        <FormSelect
          id={`rule-${n}-direction`}
          aria-label={`Rule ${n} direction`}
          value={rule.direction}
          onChange={(_e, v) => onChange({ ...rule, direction: v as FwRuleForm['direction'] })}
        >
          {FW_DIRECTIONS.map((d) => (
            <FormSelectOption key={d} value={d} label={DIRECTION_LABELS[d]} />
          ))}
        </FormSelect>
      </FormGroup>

      <FormGroup label="Other end of the traffic" isRequired fieldId={`rule-${n}-peer-1-kind`}>
        {rule.peers.map((peer, i) => (
          <div key={i} style={{ display: 'flex', gap: 8, marginBottom: 4 }}>
            <FormSelect
              id={`rule-${n}-peer-${i + 1}-kind`}
              aria-label={`Rule ${n} peer ${i + 1} kind`}
              value={peer.kind}
              onChange={(_e, v) => setPeer(i, { kind: v as FwPeerForm['kind'], value: '' })}
            >
              <FormSelectOption value="any" label="Any address" />
              <FormSelectOption value="group" label="Group" />
              <FormSelectOption value="cidr" label="CIDR range" />
            </FormSelect>
            {peer.kind === 'group' && (
              <FormSelect
                aria-label={`Rule ${n} peer ${i + 1} group`}
                value={peer.value}
                onChange={(_e, v) => setPeer(i, { value: v })}
              >
                <FormSelectOption value="" label="Select a group" isDisabled />
                {(peer.value && !groupNames.includes(peer.value) ? [...groupNames, peer.value] : groupNames).map((g) => (
                  <FormSelectOption key={g} value={g} label={g} />
                ))}
              </FormSelect>
            )}
            {peer.kind === 'cidr' && (
              <TextInput
                aria-label={`Rule ${n} peer ${i + 1} CIDR`}
                value={peer.value}
                placeholder="10.0.0.0/24"
                onChange={(_e, v) => setPeer(i, { value: v })}
              />
            )}
            <Button
              variant={ButtonVariant.plain}
              aria-label={`Remove rule ${n} peer ${i + 1}`}
              isDisabled={rule.peers.length === 1}
              onClick={() => onChange({ ...rule, peers: rule.peers.filter((_p, idx) => idx !== i) })}
            >
              <MinusCircleIcon />
            </Button>
          </div>
        ))}
        <Button
          variant={ButtonVariant.link}
          icon={<PlusCircleIcon />}
          onClick={() => onChange({ ...rule, peers: [...rule.peers, emptyFwPeer()] })}
        >
          Add peer
        </Button>
      </FormGroup>

      <FormGroup label="Services (none = all protocols, including ICMP)" fieldId={`rule-${n}-service-1-port`}>
        {rule.services.map((svc, i) => (
          <div key={i} style={{ display: 'flex', gap: 8, marginBottom: 4 }}>
            <FormSelect
              aria-label={`Rule ${n} service ${i + 1} protocol`}
              value={svc.protocol}
              onChange={(_e, v) => setService(i, { protocol: v })}
            >
              {FW_PROTOCOLS.map((p) => (
                <FormSelectOption key={p} value={p} label={p} />
              ))}
            </FormSelect>
            <TextInput
              id={`rule-${n}-service-${i + 1}-port`}
              aria-label={`Rule ${n} service ${i + 1} port`}
              value={svc.port}
              placeholder="Port"
              onChange={(_e, v) => setService(i, { port: v })}
            />
            <TextInput
              aria-label={`Rule ${n} service ${i + 1} end port`}
              value={svc.endPort}
              placeholder="End port (optional)"
              onChange={(_e, v) => setService(i, { endPort: v })}
            />
            <Button
              variant={ButtonVariant.plain}
              aria-label={`Remove rule ${n} service ${i + 1}`}
              onClick={() => onChange({ ...rule, services: rule.services.filter((_s, idx) => idx !== i) })}
            >
              <MinusCircleIcon />
            </Button>
          </div>
        ))}
        <Button
          variant={ButtonVariant.link}
          icon={<PlusCircleIcon />}
          onClick={() => onChange({ ...rule, services: [...rule.services, emptyFwService()] })}
        >
          Add service
        </Button>
      </FormGroup>

      <Checkbox
        id={`rule-${n}-disabled`}
        label="Disabled (keep the rule, leave it out of enforcement)"
        aria-label={`Rule ${n} disabled`}
        isChecked={rule.disabled}
        onChange={(_e, c) => onChange({ ...rule, disabled: c })}
      />
      <Checkbox
        id={`rule-${n}-perimeter`}
        label="Also enforce at the VPC"
        aria-label={`Rule ${n} also enforce at the VPC`}
        description="Also turns on the VPC security group for the network, which stops inbound traffic before it reaches the host."
        isChecked={rule.perimeter}
        onChange={(_e, c) => onChange({ ...rule, perimeter: c })}
      />

      <div style={{ marginTop: 8 }}>
        <Button
          variant={ButtonVariant.plain}
          aria-label={`Move rule ${n} up`}
          isDisabled={index === 0}
          onClick={() => onMove(-1)}
        >
          <ArrowUpIcon />
        </Button>
        <Button
          variant={ButtonVariant.plain}
          aria-label={`Move rule ${n} down`}
          isDisabled={index === count - 1}
          onClick={() => onMove(1)}
        >
          <ArrowDownIcon />
        </Button>
        <Button variant={ButtonVariant.link} isDanger icon={<MinusCircleIcon />} onClick={onRemove}>
          Remove rule
        </Button>
      </div>
    </div>
  );
};

const PreviewPanel: React.FC<{
  preview: FirewallPreview | null;
  unavailable: string | null;
  loading: boolean;
}> = ({ preview, unavailable, loading }) => (
  <Card isCompact style={{ marginTop: 24 }}>
    <CardTitle>Where this will be enforced {loading && <Spinner size="sm" aria-label="Updating preview" />}</CardTitle>
    <CardBody>
      {unavailable && (
        <Alert variant={AlertVariant.warning} isInline isPlain title="The preview is not available right now.">
          {unavailable} You can still save; the operator checks the policy again.
        </Alert>
      )}
      {!unavailable && !preview && (
        <HelperText>
          <HelperTextItem>Fill in the name and the groups this applies to to see where the rules will run.</HelperTextItem>
        </HelperText>
      )}
      {preview?.error && (
        <Alert variant={AlertVariant.danger} isInline title="This policy cannot be saved">
          {preview.error}
        </Alert>
      )}
      {(preview?.displaced || []).map((name) => (
        <Alert
          key={name}
          variant={AlertVariant.warning}
          isInline
          title={`Saving this takes policy ${name} out of enforcement: it holds the same category and sequence`}
        />
      ))}
      {preview && !preview.error && (
        <>
          {(preview.rules || []).map((r) => (
            <div key={r.rule} style={{ marginBottom: 12 }}>
              <strong>{r.rule}</strong>
              {(r.layers || []).length === 0 && <div>Not enforced on any layer yet.</div>}
              <ul>
                {(r.layers || []).map((l, i) => (
                  <li key={i}>
                    <strong>{l.layer}</strong> on {l.network}: {l.why}
                  </li>
                ))}
              </ul>
              {(r.waiting || []).length > 0 && (
                <div>
                  Waiting for an address (left out until they get one): {(r.waiting || []).join(', ')}
                </div>
              )}
            </div>
          ))}
          <div>
            About {preview.objects.added + preview.objects.changed} rule objects will be added or changed
            {preview.objects.removed > 0 ? `, and ${preview.objects.removed} removed` : ''}.
          </div>
        </>
      )}
    </CardBody>
  </Card>
);

const FirewallPolicyFormPage: React.FC = () => {
  const { name: editName } = useParams<{ name?: string }>();
  const isEdit = !!editName;
  const [form, setForm] = useState<FirewallFormState>(emptyFirewallForm());
  const [loaded, setLoaded] = useState(!isEdit);
  const [error, setError] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const [touched, setTouched] = useState(false);
  const originalRef = useRef<FirewallPolicy | undefined>(undefined);
  const navigate = useNavigate();
  const { groups } = useWorkloadGroups();
  const groupNames = (groups || []).map((g) => g.metadata.name);

  useEffect(() => {
    if (!isEdit) return;
    getFirewallPolicy(editName!)
      .then((p) => {
        originalRef.current = p;
        setForm(policyToFormState(p));
        setLoaded(true);
      })
      .catch((e) => setError(e instanceof Error ? e.message : String(e)));
  }, [isEdit, editName]);

  const set = (patch: Partial<FirewallFormState>) => {
    setTouched(true);
    setForm((f) => {
      const next = { ...f, ...patch };
      // The acknowledge tick belongs to one Default deny; leaving it clears the tick.
      if (!(next.category === 'Default' && next.defaultAction === 'deny')) next.acknowledge = false;
      return next;
    });
  };
  const problem = validateFirewallForm(form);

  // The preview should answer even before the acknowledge box is ticked, so
  // the admin sees every other problem. It is built as if acknowledged.
  const candidate = useMemo(() => {
    if (!loaded) return null;
    const previewable = validateFirewallForm({ ...form, acknowledge: true }) === null;
    return previewable ? buildFirewallPolicy(form, originalRef.current) : null;
  }, [form, loaded]);
  const candidateKey = candidate ? JSON.stringify(candidate) : '';

  const {
    result: preview,
    unavailable: previewUnavailable,
    loading: previewLoading,
    pending: previewPending,
  } = useDebouncedPreview<FirewallPolicy, FirewallPreview>(candidate, candidateKey, (c) => apiClient.previewFirewallPolicy(c));

  const setRule = (i: number, next: FwRuleForm) => set({ rules: form.rules.map((r, idx) => (idx === i ? next : r)) });

  const onSubmit = async () => {
    setError(null);
    if (problem) {
      setError(problem);
      return;
    }
    setSubmitting(true);
    try {
      const built = buildFirewallPolicy(form, originalRef.current);
      if (isEdit) await updateFirewallPolicy(built);
      else await createFirewallPolicy(built);
      navigate(LIST_PATH);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
      setSubmitting(false);
    }
  };

  if (!loaded && error) {
    return (
      <VPCNetworkingShell>
        <PageSection>
          <Alert variant={AlertVariant.danger} title="Cannot load policy" isInline>
            {error}
          </Alert>
        </PageSection>
      </VPCNetworkingShell>
    );
  }

  if (!loaded) {
    return (
      <VPCNetworkingShell>
        <PageSection>
          <Spinner size="xl" />
        </PageSection>
      </VPCNetworkingShell>
    );
  }

  const appliedOptions = [...groupNames, ...form.appliedTo.filter((g) => !groupNames.includes(g))];
  const isDefault = form.category === 'Default';
  const saveDisabled = submitting || !!problem || !!preview?.error || previewPending;
  const showProblem = !!problem && (touched || isEdit);

  return (
    <VPCNetworkingShell>
      <PageSection>
        <Title headingLevel="h2" style={{ marginBottom: 16 }}>
          {isEdit ? `Edit firewall policy ${editName}` : 'Create firewall policy'}
        </Title>
        {error && (
          <Alert variant={AlertVariant.danger} title="Cannot save policy" isInline style={{ marginBottom: 16 }}>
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
          <HelperText>
            <HelperTextItem>
              Reject, FQDN and layer 7 rules are not offered here. Rules allow or deny traffic by group, CIDR range or any
              address, on TCP, UDP or SCTP.
            </HelperTextItem>
          </HelperText>
          <FormGroup label="Name" isRequired fieldId="fw-name">
            <TextInput
              id="fw-name"
              aria-label="Name"
              value={form.name}
              readOnlyVariant={isEdit ? 'default' : undefined}
              onChange={(_e, v) => set({ name: v })}
            />
          </FormGroup>
          <FormGroup label="Category" isRequired fieldId="fw-category">
            <FormSelect
              id="fw-category"
              aria-label="Category"
              value={form.category}
              onChange={(_e, v) => set({ category: v as FirewallFormState['category'] })}
            >
              {FW_CATEGORIES.map((c) => (
                <FormSelectOption key={c} value={c} label={c} />
              ))}
            </FormSelect>
            <FormHelperText>
              <HelperText>
                <HelperTextItem>Categories run in this order: Emergency, Infrastructure, Environment, Application, Default.</HelperTextItem>
              </HelperText>
            </FormHelperText>
          </FormGroup>
          <FormGroup label="Sequence" isRequired fieldId="fw-sequence">
            <TextInput
              id="fw-sequence"
              aria-label="Sequence"
              value={form.sequence}
              onChange={(_e, v) => set({ sequence: v })}
            />
            <FormHelperText>
              <HelperText>
                <HelperTextItem>Orders policies inside a category. Lower runs first.</HelperTextItem>
              </HelperText>
            </FormHelperText>
          </FormGroup>
          <FormGroup label="Applies to" isRequired role="group" fieldId="fw-applied-to">
            {appliedOptions.map((g) => (
              <Checkbox
                key={g}
                id={`fw-applied-${g}`}
                label={g}
                aria-label={`Applies to ${g}`}
                isChecked={form.appliedTo.includes(g)}
                onChange={(_e, c) =>
                  set({ appliedTo: c ? [...form.appliedTo, g] : form.appliedTo.filter((x) => x !== g) })
                }
              />
            ))}
            <FormHelperText>
              <HelperText>
                <HelperTextItem>The VMs in these groups get the rules. There is no "everything" choice.</HelperTextItem>
              </HelperText>
            </FormHelperText>
          </FormGroup>

          {isDefault && (
            <>
              <FormGroup label="Default action" fieldId="fw-default-action">
                <FormSelect
                  id="fw-default-action"
                  aria-label="Default action"
                  value={form.defaultAction}
                  onChange={(_e, v) => set({ defaultAction: v })}
                >
                  <FormSelectOption value="allow" label="Allow traffic no rule matched" />
                  <FormSelectOption value="deny" label="Deny traffic no rule matched" />
                </FormSelect>
              </FormGroup>
              {form.defaultAction === 'deny' && (
                <Checkbox
                  id="fw-acknowledge"
                  label="I understand this blocks every VM it applies to that no rule allows"
                  aria-label="I understand this blocks traffic for every VM it applies to that no rule allows"
                  isChecked={form.acknowledge}
                  onChange={(_e, c) => set({ acknowledge: c })}
                />
              )}
            </>
          )}

          <Divider style={{ margin: '16px 0' }} />
          <Title headingLevel="h3" size="lg">
            Rules
          </Title>
          <HelperText>
            <HelperTextItem>Rules run from the top. The first match decides.</HelperTextItem>
          </HelperText>
          {form.rules.map((rule, i) => (
            <RuleEditor
              key={i}
              rule={rule}
              index={i}
              count={form.rules.length}
              groupNames={groupNames}
              onChange={(next) => setRule(i, next)}
              onRemove={() => set({ rules: form.rules.filter((_r, idx) => idx !== i) })}
              onMove={(delta) => set({ rules: moveRule(form.rules, i, delta) })}
            />
          ))}
          <div>
            <Button
              variant={ButtonVariant.link}
              icon={<PlusCircleIcon />}
              onClick={() => set({ rules: [...form.rules, emptyFwRule()] })}
            >
              Add rule
            </Button>
          </div>

          {showProblem && (
            <HelperText>
              <HelperTextItem variant="error" id="fw-form-problem">
                {problem}
              </HelperTextItem>
            </HelperText>
          )}
          <ActionGroup>
            <Button variant={ButtonVariant.primary} type="submit" isDisabled={saveDisabled}>
              {isEdit ? 'Save' : 'Create'}
            </Button>
            <Button variant={ButtonVariant.link} onClick={() => navigate(LIST_PATH)}>
              Cancel
            </Button>
          </ActionGroup>
        </Form>
        <PreviewPanel preview={preview} unavailable={previewUnavailable} loading={previewLoading} />
      </PageSection>
    </VPCNetworkingShell>
  );
};

export default FirewallPolicyFormPage;
