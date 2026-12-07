import React from 'react';
import {
  PageSection,
  Spinner,
  Text,
  TextVariants,
  Label,
  EmptyState,
  EmptyStateBody,
  EmptyStateHeader,
  EmptyStateIcon,
  Button,
  Toolbar,
  ToolbarContent,
  ToolbarItem,
} from '@patternfly/react-core';
import { CubesIcon } from '@patternfly/react-icons';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { Link, useNavigate } from 'react-router-dom-v5-compat';
import { useVPCVMs } from '../api/hooks';
import VPCNetworkingShell from '../components/VPCNetworkingShell';
import { useTenantScope } from '../tenant/scope';
import QuotaNote from '../tenant/QuotaNote';
import { HealthBadge } from '../health/HealthBadge';
import { resolveVMHealth } from '../health/resolve';

const NetworkedVMsListPage: React.FC = () => {
  const { vpcVMs: allVMs, loading, error } = useVPCVMs();
  const scope = useTenantScope();
  const vpcVMs = allVMs ? allVMs.filter((v) => scope.inScope(v.metadata.namespace)) : allVMs;
  const quota = scope.quotaFor('vms');
  const noQuota = quota.left === 0;
  const navigate = useNavigate();

  if (loading) {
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
        <Text component={TextVariants.p} style={{ marginBottom: '16px', color: 'var(--pf-v5-global--Color--200)' }}>
          VPCVirtualMachine resources tracking networked VMs with VNI MAC/IP assignments.
        </Text>
        {scope.canWriteAnywhere && (
          <Toolbar>
            <ToolbarContent>
              <ToolbarItem>
                <Button variant="primary" isDisabled={noQuota} onClick={() => navigate('/vpc-networking/networked-vms/~new')}>
                  Create Networked VM
                </Button>
              </ToolbarItem>
              <ToolbarItem>{scope.isTenantUser && <QuotaNote quota={quota} noun="VM" />}</ToolbarItem>
            </ToolbarContent>
          </Toolbar>
        )}

        {error && (
          <div style={{ color: 'var(--pf-v5-global--danger-color--100)', marginBottom: '16px' }}>
            Error loading networked VMs: {error.message}
          </div>
        )}

        {(!vpcVMs || vpcVMs.length === 0) ? (
          <EmptyState>
            <EmptyStateHeader titleText="No networked VMs found" icon={<EmptyStateIcon icon={CubesIcon} />} />
            <EmptyStateBody>
              No Networked VMs yet. Create one to provision VPC networking and a VM together.
            </EmptyStateBody>
          </EmptyState>
        ) : (
          <Table aria-label="Networked VMs table" variant="compact">
            <Thead>
              <Tr>
                <Th>Name</Th>
                <Th>Namespace</Th>
                <Th>Phase</Th>
                <Th>Networks</Th>
                <Th>VM</Th>
              </Tr>
            </Thead>
            <Tbody>
              {vpcVMs.map((vm) => (
                <Tr key={`${vm.metadata.namespace}/${vm.metadata.name}`}>
                  <Td>
                    <Link to={`/vpc-networking/networked-vms/${vm.metadata.namespace}/${vm.metadata.name}`}>
                      {vm.metadata.name}
                    </Link>
                  </Td>
                  <Td>{vm.metadata.namespace}</Td>
                  <Td>
                    <HealthBadge status={resolveVMHealth(vm)} />
                  </Td>
                  <Td>
                    {vm.status?.networks && vm.status.networks.length > 0 ? (
                      <div style={{ display: 'flex', flexWrap: 'wrap', gap: '4px' }}>
                        {vm.status.networks.map((net, idx) => (
                          <Label key={idx} isCompact color="blue" title={net.name}>
                            {net.ip && <span>{net.ip}</span>}
                            {net.ip && net.mac && <span style={{ margin: '0 2px' }}>/</span>}
                            {net.mac && <code style={{ fontSize: '0.85em' }}>{net.mac}</code>}
                            {!net.ip && !net.mac && net.name}
                          </Label>
                        ))}
                      </div>
                    ) : (
                      <span style={{ color: '#6a6e73' }}>{'—'}</span>
                    )}
                  </Td>
                  <Td>{vm.status?.virtualMachineName ?? <span style={{ color: '#6a6e73' }}>{'—'}</span>}</Td>
                </Tr>
              ))}
            </Tbody>
          </Table>
        )}
      </PageSection>
    </VPCNetworkingShell>
  );
};

NetworkedVMsListPage.displayName = 'NetworkedVMsListPage';

export default NetworkedVMsListPage;
