import React, { useState } from 'react';
import { Link } from 'react-router-dom-v5-compat';
import { Alert, Card, CardBody, CardTitle, Drawer, DrawerContent, DrawerContentBody, Label, Spinner } from '@patternfly/react-core';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { useFirewallEffective } from '../api/hooks';
import { FirewallRuleRow } from '../api/types';
import FirewallLayerChips, { notRunning, ruleOff, shownLayers } from './FirewallLayerChips';
import FirewallLayerPanel, { PanelState } from './FirewallLayerPanel';

const GROUPS_PATH = '/vpc-networking/firewall-groups';

const RuleTable: React.FC<{ title: string; rows: FirewallRuleRow[]; onSelect: (p: PanelState) => void }> = ({
  title,
  rows,
  onSelect,
}) => (
  <div style={{ marginTop: 16 }}>
    <h3 style={{ fontWeight: 600, marginBottom: 8 }}>{title}</h3>
    {rows.length === 0 ? (
      <span style={{ color: 'var(--pf-v5-global--Color--200)' }}>No rules.</span>
    ) : (
      <Table aria-label={`${title} firewall rules`} variant="compact" borders>
        <Thead>
          <Tr>
            <Th>#</Th>
            <Th>Policy / rule</Th>
            <Th>Peers</Th>
            <Th>Service</Th>
            <Th>Action</Th>
            <Th>Enforced by</Th>
          </Tr>
        </Thead>
        <Tbody>
          {rows.map((r) => (
            <Tr key={`${r.policy}/${r.rule}/${r.position}`}>
              <Td>{r.position}</Td>
              <Td>
                <div data-testid="rule-name">{r.rule || 'Default action'}</div>
                <div style={{ color: 'var(--pf-v5-global--Color--200)', fontSize: 'var(--pf-v5-global--FontSize--sm)' }}>
                  {r.policy}
                </div>
              </Td>
              <Td>{r.peers.length > 0 ? r.peers.join(', ') : 'any'}</Td>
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
                      onSelect({
                        title: `${r.policy} / ${r.rule || 'Default action'}`,
                        layers: shownLayers(r),
                        problem: r.problem,
                        objectKinds: r.objectKinds,
                      })
                    }
                  />
                )}
              </Td>
            </Tr>
          ))}
        </Tbody>
      </Table>
    )}
  </div>
);

const VMFirewallCard: React.FC<{ namespace: string; vm: string }> = ({ namespace, vm }) => {
  const { effective, loading, error } = useFirewallEffective(namespace, vm);
  const [panel, setPanel] = useState<PanelState | null>(null);
  return (
    <Card style={{ marginTop: 16 }}>
      <CardTitle>Firewall</CardTitle>
      <CardBody>
        <Drawer isExpanded={panel !== null} isInline>
          <DrawerContent panelContent={<FirewallLayerPanel panel={panel} onClose={() => setPanel(null)} />}>
            <DrawerContentBody>
        {loading ? (
          <Spinner size="md" />
        ) : error ? (
          <Alert variant="warning" isInline title="Could not load firewall rules">
            {error.message}
          </Alert>
        ) : !effective || (effective.groups.length === 0 && effective.in.length === 0 && effective.out.length === 0) ? (
          <span style={{ color: 'var(--pf-v5-global--Color--200)' }}>No firewall rules apply to this VM</span>
        ) : (
          <>
            <div>
              <span style={{ marginRight: 8 }}>Groups:</span>
              {effective.groups.map((g) => (
                <Label key={g} color="blue" style={{ marginRight: 4 }}>
                  <Link to={GROUPS_PATH}>{g}</Link>
                </Label>
              ))}
            </div>
            <RuleTable title="Inbound" rows={effective.in} onSelect={setPanel} />
            <RuleTable title="Outbound" rows={effective.out} onSelect={setPanel} />
          </>
        )}
            </DrawerContentBody>
          </DrawerContent>
        </Drawer>
      </CardBody>
    </Card>
  );
};

export default VMFirewallCard;
