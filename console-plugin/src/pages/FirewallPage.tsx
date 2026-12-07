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
  Toolbar,
  ToolbarContent,
  ToolbarItem,
  EmptyState,
  EmptyStateBody,
  EmptyStateHeader,
  EmptyStateIcon,
  Drawer,
  DrawerContent,
  DrawerContentBody,
} from '@patternfly/react-core';
import { ShieldAltIcon } from '@patternfly/react-icons';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { Link, useNavigate } from 'react-router-dom-v5-compat';
import { useAccessReview } from '@openshift-console/dynamic-plugin-sdk';
import { useFirewallRules } from '../api/hooks';
import { setFirewallPolicySuspended, deleteFirewallPolicy } from '../api/k8s';
import { FirewallRuleRow, GatewayRuleRow } from '../api/types';
import VPCNetworkingShell from '../components/VPCNetworkingShell';
import { DeleteConfirmModal } from '../components/DeleteConfirmModal';
import FirewallLayerChips, {
  enforcedNowhere,
  isEnforcedNowhere,
  isPartlyEnforced,
  notRunning,
  ruleOff,
  shownLayers,
} from '../components/FirewallLayerChips';
import FirewallLayerPanel, { PanelState } from '../components/FirewallLayerPanel';

// A split row: one direction of one rule.
interface DisplayRow {
  key: string;
  row: FirewallRuleRow;
  source: string[];
  destination: string[];
  showActions: boolean;
}

const list = (items: string[]) => (items.length > 0 ? items.join(', ') : 'any');

// Rows that are enforced nowhere come first; every other row keeps the order
// the BFF gave.
const nowhere = enforcedNowhere;

export const buildDisplayRows = (rows: FirewallRuleRow[]): DisplayRow[] => {
  const ordered = [...rows.filter(nowhere), ...rows.filter((r) => !nowhere(r))];
  const seenPolicy = new Set<string>();
  const out: DisplayRow[] = [];
  ordered.forEach((r) => {
    const first = !seenPolicy.has(r.policy);
    seenPolicy.add(r.policy);
    const key = `${r.policy}/${r.rule}/${r.position}`;
    // "in": peers are the source. "out": the applied-to group is the source.
    const inbound = { source: r.peers, destination: r.appliedTo };
    const outbound = { source: r.appliedTo, destination: r.peers };
    if (r.direction === 'both') {
      out.push({ key: `${key}/in`, row: r, ...inbound, showActions: first });
      out.push({ key: `${key}/out`, row: r, ...outbound, showActions: false });
    } else {
      out.push({ key, row: r, ...(r.direction === 'out' ? outbound : inbound), showActions: first });
    }
  });
  return out;
};

const stateOf = (r: FirewallRuleRow): string => {
  if (r.suspended) return 'Policy suspended';
  if (r.disabled) return 'Rule off';
  if (notRunning(r)) return 'Not enforced';
  if (r.rule === '') return 'Default action';
  if (ruleOff(r) === 'pending') return 'Pending';
  if (isEnforcedNowhere(r.layers)) return 'Not enforced';
  if (isPartlyEnforced(r.layers)) return 'Partly enforced';
  return 'Enforced';
};

// The gateway controller sets this phase once the router pod runs its rules.
const GATEWAY_READY = 'Ready';

const gatewayChip = (g: GatewayRuleRow) => {
  if (!g.enabled) return 'Off';
  return g.phase === GATEWAY_READY ? 'Gateway' : 'Not ready';
};

const gatewayState = (g: GatewayRuleRow) => {
  if (!g.enabled) return 'Gateway firewall off';
  return g.phase === GATEWAY_READY ? `Enforced (${g.direction})` : 'Configured, gateway not ready';
};

const gatewayService = (g: GatewayRuleRow) =>
  g.protocol === 'any' || !g.protocol ? 'any' : g.port ? `${g.protocol.toUpperCase()} ${g.port}` : g.protocol.toUpperCase();


const FirewallPage: React.FC = () => {
  const { view, loading, error, refetch } = useFirewallRules();
  const navigate = useNavigate();
  const [canWrite] = useAccessReview({ group: 'vpc.rovs.ibm.com', resource: 'firewallpolicies', verb: 'update' });
  const [canCreate] = useAccessReview({ group: 'vpc.rovs.ibm.com', resource: 'firewallpolicies', verb: 'create' });
  const [panel, setPanel] = useState<PanelState | null>(null);
  const [pendingDelete, setPendingDelete] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);

  const run = async (fn: () => Promise<unknown>) => {
    setActionError(null);
    try {
      await fn();
      refetch();
    } catch (e) {
      setActionError(e instanceof Error ? e.message : String(e));
    }
  };

  if (loading && !view) {
    return (
      <VPCNetworkingShell>
        <PageSection>
          <Spinner size="xl" />
        </PageSection>
      </VPCNetworkingShell>
    );
  }

  const rows = view?.rows || [];
  const gateway = view?.gateway || [];
  const problems = view?.problems || [];
  const display = buildDisplayRows(rows);
  const empty = rows.length === 0 && gateway.length === 0;

  const createButton = (
    <Button variant="primary" isDisabled={!canCreate} onClick={() => navigate('/vpc-networking/firewall/policies/~new')}>
      Create policy
    </Button>
  );

  const panelContent = <FirewallLayerPanel panel={panel} onClose={() => setPanel(null)} />;

  return (
    <VPCNetworkingShell>
      <Drawer isExpanded={panel !== null}>
        <DrawerContent panelContent={panelContent}>
          <DrawerContentBody>
            <PageSection>
              <Text component={TextVariants.p} style={{ marginBottom: '16px', color: 'var(--pf-v5-global--Color--200)' }}>
                Firewall policies run in one global order. Each rule is enforced by the layers shown in its Enforced by
                column. A rule enforced nowhere is shown in red at the top.
              </Text>

              <AlertGroup>
                {problems.map((p) => (
                  <Alert
                    key={p.policy}
                    variant="danger"
                    isInline
                    title={`Policy "${p.policy}" is not enforced as written`}
                    style={{ marginBottom: '8px' }}
                  >
                    {p.reason}
                  </Alert>
                ))}
                {error && (
                  <Alert variant="danger" isInline title="Could not load firewall rules">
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
                  <ToolbarItem>{createButton}</ToolbarItem>
                  <ToolbarItem>
                    <Link to="/vpc-networking/ovn-policies">Raw OVN policies</Link>
                  </ToolbarItem>
                </ToolbarContent>
              </Toolbar>

              {error ? null : empty ? (
                <EmptyState>
                  <EmptyStateHeader titleText="No firewall policies" icon={<EmptyStateIcon icon={ShieldAltIcon} />} />
                  <EmptyStateBody>Create a policy to allow or block traffic between groups of VMs.</EmptyStateBody>
                </EmptyState>
              ) : (
                <Table aria-label="Firewall rules table" variant="compact">
                  <Thead>
                    <Tr>
                      <Th>#</Th>
                      <Th>Category</Th>
                      <Th>Name</Th>
                      <Th>Applied to</Th>
                      <Th>Source</Th>
                      <Th>Destination</Th>
                      <Th>Service</Th>
                      <Th>Action</Th>
                      <Th>Enforced by</Th>
                      <Th>State</Th>
                      <Th>Actions</Th>
                    </Tr>
                  </Thead>
                  <Tbody>
                    {display.map((d) => {
                      const r = d.row;
                      const red = nowhere(r);
                      return (
                        <Tr key={d.key} style={red ? { background: 'var(--pf-v5-global--palette--red-50)' } : undefined}>
                          <Td>{r.position}</Td>
                          <Td>{r.category}</Td>
                          <Td>
                            <div>{r.rule || 'Default action'}</div>
                            <div style={{ color: 'var(--pf-v5-global--Color--200)', fontSize: 'var(--pf-v5-global--FontSize--sm)' }}>
                              {r.policy}
                            </div>
                          </Td>
                          <Td>{list(r.appliedTo)}</Td>
                          <Td data-testid="source">{list(d.source)}</Td>
                          <Td data-testid="destination">{list(d.destination)}</Td>
                          <Td>{r.services.length > 0 ? r.services.join(', ') : 'all'}</Td>
                          <Td>{r.action}</Td>
                          <Td>
                            {r.rule === '' && !notRunning(r) ? (
                              '—'
                            ) : (
                              <FirewallLayerChips
                                layers={shownLayers(r)}
                                problem={r.problem}
                                off={ruleOff(r)}
                                onSelect={() =>
                                  setPanel({
                                    title: `${r.policy} / ${r.rule || 'Default action'}`,
                                    layers: shownLayers(r),
                                    problem: r.problem,
                                    objectKinds: r.objectKinds,
                                  })
                                }
                              />
                            )}
                          </Td>
                          <Td>{stateOf(r)}</Td>
                          <Td>
                            {d.showActions && (
                              <>
                                <Button
                                  variant="link"
                                  isInline
                                  isDisabled={!canWrite}
                                  onClick={() => navigate(`/vpc-networking/firewall/policies/${r.policy}/edit`)}
                                  style={{ marginRight: 8 }}
                                >
                                  Edit
                                </Button>
                                <Button
                                  variant="link"
                                  isInline
                                  isDisabled={!canWrite}
                                  onClick={() => run(() => setFirewallPolicySuspended(r.policy, !r.suspended))}
                                  style={{ marginRight: 8 }}
                                >
                                  {r.suspended ? 'Resume' : 'Suspend'}
                                </Button>
                                <Button
                                  variant="link"
                                  isInline
                                  isDanger
                                  isDisabled={!canWrite}
                                  onClick={() => setPendingDelete(r.policy)}
                                >
                                  Delete
                                </Button>
                              </>
                            )}
                          </Td>
                        </Tr>
                      );
                    })}
                    {gateway.map((g) => (
                      <Tr key={`${g.namespace}/${g.gateway}/${g.name}`} style={{ opacity: 0.65 }}>
                        <Td>—</Td>
                        <Td>Gateway rules</Td>
                        <Td>
                          <div>{g.name}</div>
                        </Td>
                        <Td>{g.gateway}</Td>
                        <Td>{g.source || 'any'}</Td>
                        <Td>{g.destination || 'any'}</Td>
                        <Td>{gatewayService(g)}</Td>
                        <Td>{g.action}</Td>
                        <Td>
                          <Link to={`/vpc-networking/network-gateways/${g.gateway}?namespace=${g.namespace}`}>
                            <Label color="grey" style={{ cursor: 'pointer' }}>
                              {gatewayChip(g)}
                            </Label>
                          </Link>
                        </Td>
                        <Td>{gatewayState(g)}</Td>
                        <Td />
                      </Tr>
                    ))}
                  </Tbody>
                </Table>
              )}
            </PageSection>
          </DrawerContentBody>
        </DrawerContent>
      </Drawer>

      <DeleteConfirmModal
        isOpen={pendingDelete !== null}
        title="Delete firewall policy"
        message={`This deletes the policy "${pendingDelete}" and the objects the operator generated for it.`}
        resourceName={pendingDelete || undefined}
        onCancel={() => setPendingDelete(null)}
        onConfirm={async () => {
          const name = pendingDelete as string;
          setPendingDelete(null);
          await run(() => deleteFirewallPolicy(name));
        }}
      />
    </VPCNetworkingShell>
  );
};

export default FirewallPage;
