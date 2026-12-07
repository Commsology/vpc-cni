import React from 'react';
import {
  PageSection,
  Alert,
  Button,
  Spinner,
  Text,
  TextVariants,
  Label,
  EmptyState,
  EmptyStateBody,
  EmptyStateHeader,
  EmptyStateIcon,
} from '@patternfly/react-core';
import { LockIcon } from '@patternfly/react-icons';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { useNavigate, Link } from 'react-router-dom-v5-compat';
import { useSiteVPNs } from '../api/hooks';
import { useTenantScope } from '../tenant/scope';
import VPCNetworkingShell from '../components/VPCNetworkingShell';
import { phaseColor, gatewayPath } from './SiteVPNDetailPage';

const SiteVPNListPage: React.FC = () => {
  const { siteVPNs: allVPNs, loading, error } = useSiteVPNs();
  const scope = useTenantScope();
  const siteVPNs = allVPNs ? allVPNs.filter((v) => scope.inScope(v.metadata.namespace)) : allVPNs;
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
          Site VPNs join a VPC subnet to another site with an encrypted IBM VPN for VPC link. Create one with a
          VPCSiteVPN resource; pre-shared keys live in a labelled Secret and are never shown here.
        </Text>

        {error && (
          <Alert variant="danger" isInline title="Could not load site VPNs" style={{ marginBottom: '16px' }}>
            {error.message}
          </Alert>
        )}

        {error ? null : !siteVPNs || siteVPNs.length === 0 ? (
          <EmptyState>
            <EmptyStateHeader titleText="No site VPNs found" icon={<EmptyStateIcon icon={LockIcon} />} />
            <EmptyStateBody>Create a VPCSiteVPN resource to build an encrypted link to another site.</EmptyStateBody>
          </EmptyState>
        ) : (
          <Table aria-label="Site VPNs table" variant="compact">
            <Thead>
              <Tr>
                <Th>Name</Th>
                <Th>Namespace</Th>
                <Th>Provider</Th>
                <Th>Mode</Th>
                <Th>Zone</Th>
                <Th>Connections</Th>
                <Th>Phase</Th>
                <Th>Public IPs</Th>
              </Tr>
            </Thead>
            <Tbody>
              {siteVPNs.map((v) => (
                <Tr key={`${v.metadata.namespace}/${v.metadata.name}`}>
                  <Td>
                    <Button
                      variant="link"
                      isInline
                      onClick={() => navigate(`/vpc-networking/site-vpns/${v.metadata.name}?namespace=${v.metadata.namespace}`)}
                    >
                      {v.metadata.name}
                    </Button>
                  </Td>
                  <Td>{v.metadata.namespace}</Td>
                  <Td>{v.spec.provider === 'gateway' ? 'Gateway' : 'IBM VPN'}</Td>
                  <Td>{v.spec.mode}</Td>
                  <Td>
                    {v.spec.provider === 'gateway' && v.spec.gatewayRef ? (
                      <Link to={gatewayPath(v.spec.gatewayRef, v.metadata.namespace)}>{v.spec.gatewayRef}</Link>
                    ) : (
                      v.status?.zone || '-'
                    )}
                  </Td>
                  <Td>{v.spec.connections?.length ?? 0}</Td>
                  <Td>
                    <Label color={phaseColor(v.status?.phase)}>{v.status?.phase || 'Pending'}</Label>
                  </Td>
                  <Td>{v.status?.publicIPs?.join(', ') || '-'}</Td>
                </Tr>
              ))}
            </Tbody>
          </Table>
        )}
      </PageSection>
    </VPCNetworkingShell>
  );
};

export default SiteVPNListPage;
