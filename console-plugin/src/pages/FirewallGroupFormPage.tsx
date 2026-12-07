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
  Button,
  ButtonVariant,
  Alert,
  AlertVariant,
  Spinner,
  ActionGroup,
  Card,
  CardTitle,
  CardBody,
  Label,
} from '@patternfly/react-core';
import { PlusCircleIcon, MinusCircleIcon } from '@patternfly/react-icons';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { useNavigate, useParams } from 'react-router-dom-v5-compat';
import { useWorkloadGroups } from '../api/hooks';
import { useDebouncedPreview } from '../api/useDebouncedPreview';
import { createWorkloadGroup, updateWorkloadGroup } from '../api/k8s';
import apiClient from '../api/client';
import { WorkloadGroup, WorkloadGroupPreview } from '../api/types';
import {
  GroupFormState,
  emptyGroupForm,
  groupToFormState,
  buildWorkloadGroup,
  validateGroupForm,
  describeExpressions,
} from '../api/workloadGroupForm';
import { memberNetworkLabel } from '../api/firewallNetwork';
import VPCNetworkingShell from '../components/VPCNetworkingShell';

const LIST_PATH = '/vpc-networking/firewall-groups';

const FirewallGroupFormPage: React.FC = () => {
  const { name: editName } = useParams<{ name?: string }>();
  const isEdit = !!editName;
  const { groups, loading: groupsLoading } = useWorkloadGroups();
  const original = useMemo(
    () => (isEdit ? (groups || []).find((g) => g.metadata.name === editName) : undefined),
    [isEdit, editName, groups],
  );
  const [form, setForm] = useState<GroupFormState>(emptyGroupForm());
  const [seeded, setSeeded] = useState(!isEdit);
  const [error, setError] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const [touched, setTouched] = useState(false);
  const navigate = useNavigate();

  useEffect(() => {
    if (isEdit && original && !seeded) {
      setForm(groupToFormState(original));
      setSeeded(true);
    }
  }, [isEdit, original, seeded]);

  const set = (patch: Partial<GroupFormState>) => {
    setTouched(true);
    setForm((f) => ({ ...f, ...patch }));
  };
  const setLabel = (i: number, patch: Partial<{ key: string; value: string }>) =>
    set({ labels: form.labels.map((l, idx) => (idx === i ? { ...l, ...patch } : l)) });

  const problem = validateGroupForm(form);
  const candidate = useMemo(() => (seeded && !problem ? buildWorkloadGroup(form, original) : null), [form, seeded, problem, original]);
  const candidateKey = candidate ? JSON.stringify(candidate.spec) + candidate.metadata.name : '';

  const {
    result,
    unavailable: previewUnavailable,
    loading: previewLoading,
    pending: previewPending,
  } = useDebouncedPreview<WorkloadGroup, WorkloadGroupPreview>(candidate, candidateKey, (c) => apiClient.previewWorkloadGroup(c));
  const members = result ? result.members || [] : null;

  const onSubmit = async () => {
    setError(null);
    if (problem) {
      setError(problem.message);
      return;
    }
    setSubmitting(true);
    try {
      const built = buildWorkloadGroup(form, original);
      if (isEdit) await updateWorkloadGroup(built);
      else await createWorkloadGroup(built);
      navigate(LIST_PATH);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
      setSubmitting(false);
    }
  };

  if (isEdit && !seeded) {
    if (groupsLoading || !groups) {
      return (
        <VPCNetworkingShell>
          <PageSection>
            <Spinner size="xl" />
          </PageSection>
        </VPCNetworkingShell>
      );
    }
    return (
      <VPCNetworkingShell>
        <PageSection>
          <Alert variant={AlertVariant.danger} title="Cannot load group" isInline>
            {`The group "${editName}" was not found.`}
          </Alert>
        </PageSection>
      </VPCNetworkingShell>
    );
  }

  const expressions = describeExpressions(original);
  const saveDisabled = submitting || !!problem || previewPending;
  const showProblem = !!problem && (touched || isEdit);

  return (
    <VPCNetworkingShell>
      <PageSection>
        <Title headingLevel="h2" style={{ marginBottom: 16 }}>
          {isEdit ? `Edit group ${editName}` : 'Create group'}
        </Title>
        {error && (
          <Alert variant={AlertVariant.danger} title="Cannot save group" isInline style={{ marginBottom: 16 }}>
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
          <FormGroup label="Name" isRequired fieldId="group-name">
            <TextInput
              id="group-name"
              aria-label="Name"
              value={form.name}
              isDisabled={isEdit}
              onChange={(_e, v) => set({ name: v })}
            />
          </FormGroup>

          <FormGroup label="VM labels" fieldId="group-labels">
            {form.labels.map((l, i) => (
              <div key={i} style={{ display: 'flex', gap: 8, marginBottom: 8 }}>
                <TextInput aria-label={`Label ${i + 1} key`} placeholder="key" value={l.key} onChange={(_e, v) => setLabel(i, { key: v })} />
                <TextInput aria-label={`Label ${i + 1} value`} placeholder="value" value={l.value} onChange={(_e, v) => setLabel(i, { value: v })} />
                <Button
                  variant="plain"
                  aria-label={`Remove label ${i + 1}`}
                  onClick={() => set({ labels: form.labels.filter((_x, idx) => idx !== i) })}
                >
                  <MinusCircleIcon />
                </Button>
              </div>
            ))}
            <Button variant="link" icon={<PlusCircleIcon />} onClick={() => set({ labels: [...form.labels, { key: '', value: '' }] })}>
              Add label
            </Button>
            <FormHelperText>
              <HelperText>
                <HelperTextItem>A VM is a member when it has every label. With no labels the group has no VM members.</HelperTextItem>
              </HelperText>
            </FormHelperText>
            {expressions.length > 0 && (
              <div style={{ marginTop: 8 }}>
                <div>These label rules cannot be edited here and are kept as they are:</div>
                {expressions.map((e) => (
                  <Label key={e} variant="outline" style={{ marginRight: 4 }}>
                    {e}
                  </Label>
                ))}
              </div>
            )}
          </FormGroup>

          <FormGroup label="Namespaces" fieldId="group-namespaces">
            <TextInput
              id="group-namespaces"
              aria-label="Namespaces"
              placeholder="team-a, team-b"
              value={form.namespaces}
              onChange={(_e, v) => set({ namespaces: v })}
            />
            <FormHelperText>
              <HelperText>
                <HelperTextItem>Optional. Only VMs in these namespaces. Separate with commas or spaces.</HelperTextItem>
              </HelperText>
            </FormHelperText>
          </FormGroup>

          <FormGroup label="Networks" fieldId="group-networks">
            <TextInput
              id="group-networks"
              aria-label="Networks"
              placeholder="vlan250"
              value={form.networks}
              onChange={(_e, v) => set({ networks: v })}
            />
            <FormHelperText>
              <HelperText>
                <HelperTextItem>Optional. Only addresses on these networks. Separate with commas or spaces.</HelperTextItem>
              </HelperText>
            </FormHelperText>
          </FormGroup>

          <FormGroup label="CIDR ranges" fieldId="group-cidrs">
            <TextInput
              id="group-cidrs"
              aria-label="CIDR ranges"
              placeholder="10.1.0.0/24"
              value={form.cidrs}
              validated={showProblem && problem?.field === 'cidrs' ? 'error' : 'default'}
              onChange={(_e, v) => set({ cidrs: v })}
            />
            <FormHelperText>
              <HelperText>
                <HelperTextItem>Optional. IPv4 ranges that belong to this group. Separate with commas or spaces.</HelperTextItem>
              </HelperText>
            </FormHelperText>
          </FormGroup>

          {showProblem && (
            <HelperText>
              <HelperTextItem variant="error">{problem.message}</HelperTextItem>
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

        <Card style={{ marginTop: 24 }}>
          <CardTitle>Members now {previewLoading && <Spinner size="sm" />}</CardTitle>
          <CardBody>
            {previewUnavailable && (
              <Alert variant={AlertVariant.warning} isInline title="Member preview is not available">
                {previewUnavailable}
              </Alert>
            )}
            {!previewUnavailable && !members && (
              <HelperText>
                <HelperTextItem>Fix the form to see which VMs match.</HelperTextItem>
              </HelperText>
            )}
            {members && members.length === 0 && <div>No VMs match this group yet.</div>}
            {members && members.length > 0 && (
              <Table aria-label="Matching members" variant="compact">
                <Thead>
                  <Tr>
                    <Th>VM</Th>
                    <Th>Namespace</Th>
                    <Th>Network</Th>
                    <Th>IP</Th>
                  </Tr>
                </Thead>
                <Tbody>
                  {members.map((m) => (
                    <Tr key={`${m.namespace}/${m.vm}/${m.network}/${m.primary ? 'primary' : 'secondary'}`}>
                      <Td>{m.vm}</Td>
                      <Td>{m.namespace}</Td>
                      <Td>{memberNetworkLabel(m)}</Td>
                      <Td>{m.ip ? m.ip : 'Pending'}</Td>
                    </Tr>
                  ))}
                </Tbody>
              </Table>
            )}
          </CardBody>
        </Card>
      </PageSection>
    </VPCNetworkingShell>
  );
};

export default FirewallGroupFormPage;
