import React, { useState } from 'react';
import {
  PageSection,
  Alert,
  AlertGroup,
  Button,
  Spinner,
  Text,
  TextVariants,
  Label,
  LabelGroup,
  Toolbar,
  ToolbarContent,
  ToolbarItem,
  EmptyState,
  EmptyStateBody,
  EmptyStateHeader,
  EmptyStateIcon,
} from '@patternfly/react-core';
import { CubesIcon } from '@patternfly/react-icons';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { Link, useNavigate } from 'react-router-dom-v5-compat';
import { useAccessReview } from '@openshift-console/dynamic-plugin-sdk';
import { useWorkloadGroups, useFirewallPolicies } from '../api/hooks';
import { deleteWorkloadGroup } from '../api/k8s';
import { WorkloadGroup, FirewallPolicy } from '../api/types';
import { describeExpressions } from '../api/workloadGroupForm';
import { memberNetworkLabel } from '../api/firewallNetwork';
import VPCNetworkingShell from '../components/VPCNetworkingShell';
import { DeleteConfirmModal } from '../components/DeleteConfirmModal';

const FORM_PATH = '/vpc-networking/firewall-groups';

// Policies that name the group: as a group it applies to, or as a rule peer.
// Read from the policy objects, so a policy with no rules still counts.
export const policiesUsing = (name: string, policies: FirewallPolicy[]): string[] =>
  policies
    .filter(
      (p) =>
        (p.spec.appliedTo || []).includes(name) ||
        (p.spec.rules || []).some((r) => (r.peers || []).some((peer) => peer.group === name)),
    )
    .map((p) => p.metadata.name);

const limits = (g: WorkloadGroup): string => {
  const parts: string[] = [];
  if (g.spec.namespaces?.length) parts.push(`Namespaces: ${g.spec.namespaces.join(', ')}`);
  if (g.spec.networks?.length) parts.push(`Networks: ${g.spec.networks.join(', ')}`);
  if (g.spec.cidrs?.length) parts.push(`CIDRs: ${g.spec.cidrs.join(', ')}`);
  return parts.length > 0 ? parts.join('; ') : 'None';
};

const FirewallGroupsPage: React.FC = () => {
  const { groups, loading, error, refetch } = useWorkloadGroups();
  const { policies, loading: policiesLoading } = useFirewallPolicies();
  const navigate = useNavigate();
  const [canCreate] = useAccessReview({ group: 'vpc.rovs.ibm.com', resource: 'workloadgroups', verb: 'create' });
  const [canUpdate] = useAccessReview({ group: 'vpc.rovs.ibm.com', resource: 'workloadgroups', verb: 'update' });
  const [canDelete] = useAccessReview({ group: 'vpc.rovs.ibm.com', resource: 'workloadgroups', verb: 'delete' });
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const [pendingDelete, setPendingDelete] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);

  if (loading && !groups) {
    return (
      <VPCNetworkingShell>
        <PageSection>
          <Spinner size="xl" />
        </PageSection>
      </VPCNetworkingShell>
    );
  }

  const list = groups || [];

  return (
    <VPCNetworkingShell>
      <PageSection>
        <Text component={TextVariants.p} style={{ marginBottom: '16px', color: 'var(--pf-v5-global--Color--200)' }}>
          A group is a set of VMs picked by label, or a set of address ranges. Firewall policies refer to groups by name.
          A group with no labels has no VM members.
        </Text>

        <AlertGroup>
          {error && (
            <Alert variant="danger" isInline title="Could not load groups">
              {error.message}
            </Alert>
          )}
          {actionError && (
            <Alert variant="danger" isInline title="Action failed">
              {actionError}
            </Alert>
          )}
        </AlertGroup>

        <Toolbar>
          <ToolbarContent>
            <ToolbarItem>
              <Button variant="primary" isDisabled={!canCreate} onClick={() => navigate(`${FORM_PATH}/~new`)}>
                Create group
              </Button>
            </ToolbarItem>
          </ToolbarContent>
        </Toolbar>

        {error ? null : list.length === 0 ? (
          <EmptyState>
            <EmptyStateHeader titleText="No groups" icon={<EmptyStateIcon icon={CubesIcon} />} />
            <EmptyStateBody>Create a group to name a set of VMs or address ranges for firewall policies.</EmptyStateBody>
          </EmptyState>
        ) : (
          <Table aria-label="Firewall groups table" variant="compact">
            <Thead>
              <Tr>
                <Th screenReaderText="Row details" />
                <Th>Name</Th>
                <Th>Selector</Th>
                <Th>Limits</Th>
                <Th>Members</Th>
                <Th>Used by</Th>
                <Th>Actions</Th>
              </Tr>
            </Thead>
            {list.map((g, i) => {
              const name = g.metadata.name;
              const members = g.status?.members || [];
              const used = policies ? policiesUsing(name, policies) : [];
              const unknownUse = policies === null;
              const labels = Object.entries(g.spec.selector?.matchLabels || {});
              const expressions = describeExpressions(g);
              const isOpen = !!expanded[name];
              return (
                <Tbody key={name} isExpanded={isOpen}>
                  <Tr>
                    <Td expand={{ rowIndex: i, isExpanded: isOpen, onToggle: () => setExpanded({ ...expanded, [name]: !isOpen }) }} />
                    <Td dataLabel="Name">{name}</Td>
                    <Td dataLabel="Selector">
                      {labels.length + expressions.length === 0 ? (
                        'None'
                      ) : (
                        <LabelGroup>
                          {labels.map(([k, v]) => (
                            <Label key={k} isCompact>{`${k}=${v}`}</Label>
                          ))}
                          {expressions.map((e) => (
                            <Label key={e} isCompact variant="outline">
                              {e}
                            </Label>
                          ))}
                        </LabelGroup>
                      )}
                    </Td>
                    <Td dataLabel="Limits">{limits(g)}</Td>
                    <Td dataLabel="Members">{members.length}</Td>
                    <Td dataLabel="Used by">{unknownUse ? '…' : used.length > 0 ? used.join(', ') : 'No policy'}</Td>
                    <Td dataLabel="Actions">
                      <Button
                        variant="link"
                        isInline
                        isDisabled={!canUpdate}
                        onClick={() => navigate(`${FORM_PATH}/${name}/edit`)}
                        style={{ marginRight: 8 }}
                      >
                        Edit
                      </Button>
                      <Button variant="link" isInline isDanger isDisabled={!canDelete || unknownUse || used.length > 0} onClick={() => setPendingDelete(name)}>
                        Delete
                      </Button>
                      {(unknownUse || used.length > 0) && (
                        <div style={{ color: 'var(--pf-v5-global--Color--200)', fontSize: 'var(--pf-v5-global--FontSize--sm)' }}>
                          {unknownUse
                            ? policiesLoading
                              ? 'Checking which policies use this group'
                              : 'Could not check which policies use this group'
                            : `Used by ${used.length > 1 ? 'policies' : 'policy'} ${used.join(', ')}`}
                        </div>
                      )}
                    </Td>
                  </Tr>
                  <Tr isExpanded={isOpen}>
                    <Td colSpan={7}>
                      {isOpen &&
                        (members.length === 0 ? (
                          <Text>No VMs match this group yet.</Text>
                        ) : (
                          <Table aria-label={`Members of ${name}`} variant="compact" borders={false}>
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
                        ))}
                    </Td>
                  </Tr>
                </Tbody>
              );
            })}
          </Table>
        )}
        <div style={{ marginTop: 16 }}>
          <Link to="/vpc-networking/firewall">Back to the Firewall rules</Link>
        </div>
      </PageSection>

      <DeleteConfirmModal
        isOpen={pendingDelete !== null}
        title="Delete group"
        message={`This deletes the group "${pendingDelete}". No policy uses it.`}
        resourceName={pendingDelete || undefined}
        onCancel={() => setPendingDelete(null)}
        onConfirm={async () => {
          const name = pendingDelete as string;
          setPendingDelete(null);
          setActionError(null);
          try {
            await deleteWorkloadGroup(name);
            refetch();
          } catch (e) {
            setActionError(e instanceof Error ? e.message : String(e));
          }
        }}
      />
    </VPCNetworkingShell>
  );
};

export default FirewallGroupsPage;
