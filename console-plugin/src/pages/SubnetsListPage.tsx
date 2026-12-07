import React from 'react';
import {
  PageSection,
  Spinner,
  Text,
  TextVariants,
  Button,
  Label,
  EmptyState,
  EmptyStateBody,
  EmptyStateHeader,
  EmptyStateIcon,
} from '@patternfly/react-core';
import { CubesIcon } from '@patternfly/react-icons';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { useNavigate } from 'react-router-dom-v5-compat';
import { useSubnets, useAddressPrefixes } from '../api/hooks';
import { HealthBadge } from '../health/HealthBadge';
import { resolveStatusHealth } from '../health/resolve';
import { formatRelativeTime } from '../utils/formatters';
import VPCNetworkingShell from '../components/VPCNetworkingShell';

const SubnetsListPage: React.FC = () => {
  const { subnets, loading, error } = useSubnets();
  const { addressPrefixes, loading: prefixesLoading, error: prefixesError } = useAddressPrefixes();
  const navigate = useNavigate();

  if (loading || prefixesLoading) {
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
          VPC subnets provisioned by the operator for LocalNet networks. Each subnet maps to a CUDN in a specific availability zone.
        </Text>

        {(error || prefixesError) && (
          <div style={{ color: 'var(--pf-v5-global--danger-color--100)', marginBottom: '16px' }}>
            Error loading subnets: {error?.message || prefixesError?.message}
          </div>
        )}

        {/* Address Prefixes Section */}
        <Text component={TextVariants.h3} style={{ marginBottom: '8px' }}>
          VPC Address Prefixes ({addressPrefixes?.length || 0})
        </Text>
        {(!addressPrefixes || addressPrefixes.length === 0) ? (
          <EmptyState>
            <EmptyStateHeader titleText="No address prefixes found" icon={<EmptyStateIcon icon={CubesIcon} />} />
            <EmptyStateBody>
              Subnets must be created within a VPC address prefix range.
            </EmptyStateBody>
          </EmptyState>
        ) : (
          <Table aria-label="Address prefixes table" variant="compact">
            <Thead>
              <Tr>
                <Th>Name</Th>
                <Th>CIDR</Th>
                <Th>Zone</Th>
                <Th>Default</Th>
              </Tr>
            </Thead>
            <Tbody>
              {addressPrefixes.map((prefix) => (
                <Tr key={prefix.name + prefix.cidr}>
                  <Td>{prefix.name || '-'}</Td>
                  <Td><code>{prefix.cidr}</code></Td>
                  <Td>{prefix.zone || '-'}</Td>
                  <Td>{prefix.isDefault ? <Label isCompact color="blue">Default</Label> : '-'}</Td>
                </Tr>
              ))}
            </Tbody>
          </Table>
        )}

        {/* Subnets Section */}
        <Text component={TextVariants.h3} style={{ marginTop: '24px', marginBottom: '8px' }}>
          Subnets ({subnets?.length || 0})
        </Text>
        {(!subnets || subnets.length === 0) ? (
          <EmptyState>
            <EmptyStateHeader titleText="No subnets found" icon={<EmptyStateIcon icon={CubesIcon} />} />
            <EmptyStateBody>
              Subnets are provisioned automatically when LocalNet networks are created.
            </EmptyStateBody>
          </EmptyState>
        ) : (
          <Table aria-label="Subnets table" variant="compact">
            <Thead>
              <Tr>
                <Th>Name</Th>
                <Th>VPC</Th>
                <Th>Zone</Th>
                <Th>CIDR</Th>
                <Th>Status</Th>
                <Th>Flow Logs</Th>
                <Th>Age</Th>
              </Tr>
            </Thead>
            <Tbody>
              {subnets.map((subnet) => (
                <Tr key={subnet.id || subnet.name}>
                  <Td>
                    <Button variant="link" isInline onClick={() => navigate(`/vpc-networking/subnets/${subnet.id}`)}>
                      {subnet.name || '-'}
                    </Button>
                  </Td>
                  <Td>{subnet.vpc?.name || subnet.vpc?.id || '-'}</Td>
                  <Td>{subnet.zone?.name || '-'}</Td>
                  <Td>{subnet.ipv4CidrBlock || '-'}</Td>
                  <Td><HealthBadge status={resolveStatusHealth(subnet.status)} /></Td>
                  <Td>
                    <Label color={subnet.flowLogActive ? 'green' : 'grey'} isCompact>
                      {subnet.flowLogActive ? 'Active' : '\u2014'}
                    </Label>
                  </Td>
                  <Td>{formatRelativeTime(subnet.createdAt)}</Td>
                </Tr>
              ))}
            </Tbody>
          </Table>
        )}
      </PageSection>
    </VPCNetworkingShell>
  );
};

SubnetsListPage.displayName = 'SubnetsListPage';

export default SubnetsListPage;
