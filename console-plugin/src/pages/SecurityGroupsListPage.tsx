import React from 'react';
import {
  PageSection,
  Spinner,
  Text,
  TextVariants,
  Button,
  EmptyState,
  EmptyStateBody,
  EmptyStateHeader,
  EmptyStateIcon,
} from '@patternfly/react-core';
import { CubesIcon } from '@patternfly/react-icons';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { useNavigate } from 'react-router-dom-v5-compat';
import { useSecurityGroups } from '../api/hooks';
import { HealthBadge } from '../health/HealthBadge';
import { resolveStatusHealth } from '../health/resolve';
import VPCNetworkingShell from '../components/VPCNetworkingShell';

const SecurityGroupsListPage: React.FC = () => {
  const { securityGroups, loading, error } = useSecurityGroups();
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
          VPC security groups that control inbound and outbound traffic to VNIs on LocalNet networks.
        </Text>

        {error && (
          <div style={{ color: 'var(--pf-v5-global--danger-color--100)', marginBottom: '16px' }}>
            Error loading security groups: {error.message}
          </div>
        )}

        {(!securityGroups || securityGroups.length === 0) ? (
          <EmptyState>
            <EmptyStateHeader titleText="No security groups found" icon={<EmptyStateIcon icon={CubesIcon} />} />
            <EmptyStateBody>
              Security groups will appear here once VNIs are provisioned on LocalNet networks.
            </EmptyStateBody>
          </EmptyState>
        ) : (
          <Table aria-label="Security Groups table" variant="compact">
            <Thead>
              <Tr>
                <Th>Name</Th>
                <Th>VPC</Th>
                <Th>Rules</Th>
                <Th>Status</Th>
              </Tr>
            </Thead>
            <Tbody>
              {securityGroups.map((sg) => (
                <Tr key={sg.id || sg.name}>
                  <Td>
                    <Button variant="link" isInline onClick={() => navigate(`/vpc-networking/security-groups/${sg.id}`)}>
                      {sg.name || '-'}
                    </Button>
                  </Td>
                  <Td>{sg.vpc?.name || sg.vpc?.id || '-'}</Td>
                  <Td>{sg.rules?.length || 0}</Td>
                  <Td><HealthBadge status={resolveStatusHealth(sg.status)} /></Td>
                </Tr>
              ))}
            </Tbody>
          </Table>
        )}
      </PageSection>
    </VPCNetworkingShell>
  );
};

export default SecurityGroupsListPage;
