import React, { useEffect, useRef, useState } from 'react';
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
} from '@patternfly/react-core';
import { PlusCircleIcon, MinusCircleIcon } from '@patternfly/react-icons';
import { useNavigate, useParams } from 'react-router-dom-v5-compat';
import { useNamespaces, useNetworkDefinitions } from '../api/hooks';
import { getMultiNetworkPolicy, createMultiNetworkPolicy, updateMultiNetworkPolicy } from '../api/k8s';
import {
  MultiNetworkPolicyResource,
  PolicyFormState,
  PolicyRuleForm,
  emptyPolicyForm,
  emptyRule,
  validatePolicyForm,
  buildMultiNetworkPolicy,
  policyToFormState,
  policyEditLossiness,
  mergePolicyForPreservingForeign,
  POLICY_FOR_ANNOTATION,
} from '../api/multiNetworkPolicy';
import VPCNetworkingShell from '../components/VPCNetworkingShell';

// RuleEditor renders one allow-rule row for a direction. `index` is the
// rule's position within its direction's list — folded into every field id
// so multiple rules in the same direction don't collide on DOM id.
const RuleEditor: React.FC<{
  rule: PolicyRuleForm;
  direction: 'Ingress' | 'Egress';
  index: number;
  onChange: (next: PolicyRuleForm) => void;
  onRemove: () => void;
}> = ({ rule, direction, index, onChange, onRemove }) => {
  const peerLabel = direction === 'Ingress' ? 'From' : 'To';
  const idPrefix = `${direction}-${index}`;
  const setPeer = (patch: Partial<PolicyRuleForm['peer']>) => onChange({ ...rule, peer: { ...rule.peer, ...patch } });
  return (
    <div style={{ border: '1px solid var(--pf-v5-global--BorderColor--100)', borderRadius: 4, padding: 12, marginBottom: 8 }}>
      <FormGroup label={`${peerLabel} peer`} fieldId={`${idPrefix}-peer-kind`}>
        <FormSelect
          id={`${idPrefix}-peer-kind`}
          value={rule.peer.kind}
          onChange={(_e, v) => setPeer({ kind: v as PolicyRuleForm['peer']['kind'] })}
        >
          <FormSelectOption value="any" label="Anywhere" />
          <FormSelectOption value="ipBlock" label="CIDR block" />
          <FormSelectOption value="selector" label="Namespace/pod selector" />
        </FormSelect>
      </FormGroup>
      {rule.peer.kind === 'ipBlock' && (
        <>
          <FormGroup label="CIDR" isRequired fieldId={`${idPrefix}-cidr`}>
            <TextInput id={`${idPrefix}-cidr`} value={rule.peer.cidr} placeholder="10.0.0.0/24" onChange={(_e, v) => setPeer({ cidr: v })} />
          </FormGroup>
          <FormGroup label="Exclude CIDRs (optional, comma-separated)" fieldId={`${idPrefix}-except`}>
            <TextInput id={`${idPrefix}-except`} value={rule.peer.except} placeholder="10.0.0.8/32, 10.0.1.0/24" onChange={(_e, v) => setPeer({ except: v })} />
          </FormGroup>
        </>
      )}
      {rule.peer.kind === 'selector' && (
        <>
          <FormGroup label="Namespace labels (comma-separated key=value)" fieldId={`${idPrefix}-ns-labels`}>
            <TextInput id={`${idPrefix}-ns-labels`} value={rule.peer.nsLabels} placeholder="team=a, env=prod" onChange={(_e, v) => setPeer({ nsLabels: v })} />
          </FormGroup>
          <FormGroup label="Pod labels (comma-separated key=value)" fieldId={`${idPrefix}-pod-labels`}>
            <TextInput id={`${idPrefix}-pod-labels`} value={rule.peer.podLabels} placeholder="app=web, tier=frontend" onChange={(_e, v) => setPeer({ podLabels: v })} />
          </FormGroup>
        </>
      )}
      <FormGroup label="Ports (comma-separated protocol/port; empty = all ports)" fieldId={`${idPrefix}-ports`}>
        <TextInput id={`${idPrefix}-ports`} value={rule.ports} placeholder="TCP/443, UDP/53" onChange={(_e, v) => onChange({ ...rule, ports: v })} />
      </FormGroup>
      <Button variant={ButtonVariant.link} icon={<MinusCircleIcon />} onClick={onRemove}>
        Remove rule
      </Button>
    </div>
  );
};

const OVNPolicyFormPage: React.FC = () => {
  const { namespace: editNs, name: editName } = useParams<{ namespace?: string; name?: string }>();
  const isEdit = !!editNs && !!editName;
  const [form, setForm] = useState<PolicyFormState>(emptyPolicyForm());
  const [loaded, setLoaded] = useState(!isEdit);
  const [error, setError] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const [lossReasons, setLossReasons] = useState<string[]>([]);
  const originalRef = useRef<MultiNetworkPolicyResource | null>(null);
  const navigate = useNavigate();
  const { namespaces } = useNamespaces();
  const { networks } = useNetworkDefinitions();

  useEffect(() => {
    if (!isEdit) return;
    getMultiNetworkPolicy(editNs!, editName!)
      .then((p) => {
        originalRef.current = p;
        setForm(policyToFormState(p));
        setLossReasons(policyEditLossiness(p));
        setLoaded(true);
      })
      .catch((e) => setError(e instanceof Error ? e.message : String(e)));
  }, [isEdit, editNs, editName]);

  const set = (patch: Partial<PolicyFormState>) => setForm((f) => ({ ...f, ...patch }));

  const toggleNetwork = (name: string, checked: boolean) =>
    set({
      targetNetworks: checked
        ? [...form.targetNetworks, name]
        : form.targetNetworks.filter((n) => n !== name),
    });

  const setRule = (dir: 'ingress' | 'egress', i: number, next: PolicyRuleForm) =>
    set({ [dir]: form[dir].map((r, idx) => (idx === i ? next : r)) } as Partial<PolicyFormState>);
  const removeRule = (dir: 'ingress' | 'egress', i: number) =>
    set({ [dir]: form[dir].filter((_r, idx) => idx !== i) } as Partial<PolicyFormState>);
  const addRule = (dir: 'ingress' | 'egress') => set({ [dir]: [...form[dir], emptyRule()] } as Partial<PolicyFormState>);

  const onSubmit = async () => {
    setError(null);
    const invalid = validatePolicyForm(form);
    if (invalid) {
      setError(invalid);
      return;
    }
    setSubmitting(true);
    try {
      const built = buildMultiNetworkPolicy(form);
      if (isEdit && originalRef.current) {
        const orig = originalRef.current;
        await updateMultiNetworkPolicy({
          ...built,
          metadata: {
            ...built.metadata,
            resourceVersion: orig.metadata.resourceVersion,
            // preserve annotations other than policy-for (which built owns)
            // merge policy-for to preserve cross-namespace entries
            annotations: {
              ...orig.metadata.annotations,
              ...built.metadata.annotations,
              [POLICY_FOR_ANNOTATION]: mergePolicyForPreservingForeign(
                orig.metadata.annotations?.[POLICY_FOR_ANNOTATION],
                built.metadata.annotations![POLICY_FOR_ANNOTATION],
                built.metadata.namespace,
              ),
            },
          },
        });
      } else {
        await createMultiNetworkPolicy(built);
      }
      navigate('/vpc-networking/ovn-policies');
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
      setSubmitting(false);
    }
  };

  if (!loaded && !error) {
    return (
      <VPCNetworkingShell>
        <PageSection><Spinner size="xl" /></PageSection>
      </VPCNetworkingShell>
    );
  }

  const ruleSection = (dir: 'ingress' | 'egress') => {
    const direction = dir === 'ingress' ? 'Ingress' : 'Egress';
    const enabled = dir === 'ingress' ? form.ingressEnabled : form.egressEnabled;
    return (
      <>
        <Divider style={{ margin: '16px 0' }} />
        <Checkbox
          id={`${dir}-enabled`}
          label={`${direction} rules`}
          aria-label={`${direction} rules`}
          isChecked={enabled}
          onChange={(_e, checked) =>
            set(dir === 'ingress' ? { ingressEnabled: checked } : { egressEnabled: checked })
          }
        />
        {enabled && (
          <div style={{ marginTop: 8 }}>
            {form[dir].length === 0 && (
              <Alert
                variant={AlertVariant.warning}
                isInline
                isPlain
                title={`No allow rules: this will deny all ${dir} traffic on the selected networks for the matched pods.`}
              />
            )}
            {form[dir].map((rule, i) => (
              <RuleEditor
                key={i}
                rule={rule}
                direction={direction}
                index={i}
                onChange={(next) => setRule(dir, i, next)}
                onRemove={() => removeRule(dir, i)}
              />
            ))}
            <Button variant={ButtonVariant.link} icon={<PlusCircleIcon />} onClick={() => addRule(dir)}>
              Add {dir} rule
            </Button>
          </div>
        )}
      </>
    );
  };

  return (
    <VPCNetworkingShell>
      <PageSection>
        <Title headingLevel="h2" style={{ marginBottom: 16 }}>
          {isEdit ? `Edit policy ${editName}` : 'Create OVN policy'}
        </Title>
        {error && (
          <Alert variant={AlertVariant.danger} title="Cannot save policy" isInline style={{ marginBottom: 16 }}>
            {error}
          </Alert>
        )}
        {lossReasons.length > 0 && (
          <Alert
            variant={AlertVariant.warning}
            title="This policy uses features the guided form cannot edit"
            isInline
            style={{ marginBottom: 16 }}
          >
            <ul>
              {lossReasons.map((reason) => (
                <li key={reason}>{reason}</li>
              ))}
            </ul>
            Saving will rewrite the policy without them.
          </Alert>
        )}
        <Form isWidthLimited onSubmit={(e) => { e.preventDefault(); onSubmit(); }}>
          {/* Name/namespace are immutable on edit. Render them read-only, not
              disabled — disabled PatternFly controls keep a light-gray fill
              that clashes with the console's dark theme. */}
          <FormGroup label="Name" isRequired fieldId="policy-name">
            <TextInput
              id="policy-name"
              aria-label="Name"
              value={form.name}
              readOnlyVariant={isEdit ? 'default' : undefined}
              onChange={(_e, v) => set({ name: v })}
            />
          </FormGroup>
          <FormGroup label="Namespace" isRequired fieldId="policy-namespace">
            {isEdit ? (
              <TextInput id="policy-namespace" aria-label="Namespace" value={form.namespace} readOnlyVariant="default" />
            ) : (
              <FormSelect
                id="policy-namespace"
                aria-label="Namespace"
                value={form.namespace}
                onChange={(_e, v) => set({ namespace: v })}
              >
                <FormSelectOption value="" label="Select a namespace" isDisabled />
                {(namespaces || []).map((ns) => (
                  <FormSelectOption key={ns.name} value={ns.name} label={ns.name} />
                ))}
              </FormSelect>
            )}
          </FormGroup>
          <FormGroup label="Target networks" isRequired fieldId="policy-networks">
            {(networks || []).map((net) => (
              <Checkbox
                key={net.name}
                id={`net-${net.name}`}
                label={net.name}
                aria-label={net.name}
                isChecked={form.targetNetworks.includes(net.name)}
                onChange={(_e, checked) => toggleNetwork(net.name, checked)}
              />
            ))}
            <FormHelperText>
              <HelperText>
                <HelperTextItem>
                  The policy takes effect only where this network exists in the selected namespace.
                </HelperTextItem>
              </HelperText>
            </FormHelperText>
          </FormGroup>
          <FormGroup label="Pod selector (comma-separated key=value labels; empty = all pods on the networks)" fieldId="policy-pod-labels">
            <TextInput id="policy-pod-labels" value={form.podLabels} placeholder="app=web, tier=frontend" onChange={(_e, v) => set({ podLabels: v })} />
          </FormGroup>

          {ruleSection('ingress')}
          {ruleSection('egress')}

          <ActionGroup>
            <Button variant={ButtonVariant.primary} type="submit" isDisabled={submitting}>
              {isEdit ? 'Save' : 'Create'}
            </Button>
            <Button variant={ButtonVariant.link} onClick={() => navigate('/vpc-networking/ovn-policies')}>
              Cancel
            </Button>
          </ActionGroup>
        </Form>
      </PageSection>
    </VPCNetworkingShell>
  );
};

export default OVNPolicyFormPage;
