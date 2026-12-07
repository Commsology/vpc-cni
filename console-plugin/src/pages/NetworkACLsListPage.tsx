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
import { useNetworkACLs } from '../api/hooks';
import { HealthBadge } from '../health/HealthBadge';
import { resolveStatusHealth } from '../health/resolve';
import VPCNetworkingShell from '../components/VPCNetworkingShell';

const NetworkACLsListPage: React.FC = () => {
  const { networkAcls, loading, error } = useNetworkACLs();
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
          VPC network access control lists that provide subnet-level traffic filtering rules.
        </Text>

        {error && (
          <div style={{ color: 'var(--pf-v5-global--danger-color--100)', marginBottom: '16px' }}>
            Error loading network ACLs: {error.message}
          </div>
        )}

        {(!networkAcls || networkAcls.length === 0) ? (
          <EmptyState>
            <EmptyStateHeader titleText="No network ACLs found" icon={<EmptyStateIcon icon={CubesIcon} />} />
            <EmptyStateBody>
              Network ACLs will appear here once VPC subnets are provisioned.
            </EmptyStateBody>
          </EmptyState>
        ) : (
          <Table aria-label="Network ACLs table" variant="compact">
            <Thead>
              <Tr>
                <Th>Name</Th>
                <Th>VPC</Th>
                <Th>Rules</Th>
                <Th>Status</Th>
              </Tr>
            </Thead>
            <Tbody>
              {networkAcls.map((acl) => (
                <Tr key={acl.id || acl.name}>
                  <Td>
                    <Button variant="link" isInline onClick={() => navigate(`/vpc-networking/network-acls/${acl.id}`)}>
                      {acl.name || '-'}
                    </Button>
                  </Td>
                  <Td>{acl.vpc?.name || acl.vpc?.id || '-'}</Td>
                  <Td>{acl.rules?.length || 0}</Td>
                  <Td><HealthBadge status={resolveStatusHealth(acl.status)} /></Td>
                </Tr>
              ))}
            </Tbody>
          </Table>
        )}
      </PageSection>
    </VPCNetworkingShell>
  );
};

export default NetworkACLsListPage;
