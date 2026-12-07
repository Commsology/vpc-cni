import React from 'react';
import {
  PageSection,
  EmptyState,
  EmptyStateIcon,
  EmptyStateBody,
  EmptyStateHeader,
  Spinner,
  Text,
  TextVariants,
  Button,
} from '@patternfly/react-core';
import { CubesIcon } from '@patternfly/react-icons';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { useNavigate } from 'react-router-dom-v5-compat';
import { useVNIs } from '../api/hooks';
import { HealthBadge } from '../health/HealthBadge';
import { resolveStatusHealth } from '../health/resolve';
import { formatRelativeTime } from '../utils/formatters';
import VPCNetworkingShell from '../components/VPCNetworkingShell';

const VNIsListPage: React.FC = () => {
  const { vnis, loading, error } = useVNIs();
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
          Virtual Network Interfaces created for VMs on LocalNet networks. VNIs are provisioned automatically when a VM is created.
        </Text>

        {error && (
          <div style={{ color: 'var(--pf-v5-global--danger-color--100)', marginBottom: '16px' }}>
            Error loading VNIs: {error.message}
          </div>
        )}

        {(!vnis || vnis.length === 0) ? (
          <EmptyState>
            <EmptyStateHeader titleText="No VNIs found" icon={<EmptyStateIcon icon={CubesIcon} />} />
            <EmptyStateBody>
              VNIs are automatically provisioned when VirtualMachines are created.
            </EmptyStateBody>
          </EmptyState>
        ) : (
          <Table aria-label="Virtual Network Interfaces table" variant="compact">
            <Thead>
              <Tr>
                <Th>Name</Th>
                <Th>Subnet</Th>
                <Th>Primary IP</Th>
                <Th>Status</Th>
                <Th>Age</Th>
              </Tr>
            </Thead>
            <Tbody>
              {vnis.map((vni) => (
                <Tr key={vni.id || vni.name}>
                  <Td>
                    <Button variant="link" isInline onClick={() => navigate(`/vpc-networking/vnis/${vni.id}`)}>
                      {vni.name || '-'}
                    </Button>
                  </Td>
                  <Td>{vni.subnet?.name || '-'}</Td>
                  <Td>{vni.primaryIp?.address ? <code>{vni.primaryIp.address}</code> : '-'}</Td>
                  <Td><HealthBadge status={resolveStatusHealth(vni.status)} /></Td>
                  <Td>{formatRelativeTime(vni.createdAt)}</Td>
                </Tr>
              ))}
            </Tbody>
          </Table>
        )}
      </PageSection>
    </VPCNetworkingShell>
  );
};

export default VNIsListPage;
