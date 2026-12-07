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
  Toolbar,
  ToolbarContent,
  ToolbarItem,
} from '@patternfly/react-core';
import { NetworkIcon } from '@patternfly/react-icons';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { useNavigate } from 'react-router-dom-v5-compat';
import { useAccessReview } from '@openshift-console/dynamic-plugin-sdk';
import { useLoadBalancers } from '../api/hooks';
import { useTenantScope } from '../tenant/scope';
import QuotaNote from '../tenant/QuotaNote';
import { VPCLoadBalancer } from '../api/types';
import VPCNetworkingShell from '../components/VPCNetworkingShell';
import { phaseColor } from './SiteVPNDetailPage';

export const LB_LIST_PATH = '/vpc-networking/load-balancers';

export const lbDetailPath = (lb: VPCLoadBalancer): string =>
  `${LB_LIST_PATH}/${encodeURIComponent(lb.metadata.name)}?namespace=${encodeURIComponent(lb.metadata.namespace)}`;

const EXPOSURE_LABEL: Record<string, string> = { public: 'Internet', vpc: 'VPC', segment: 'VMs on a network' };

export const exposureLabel = (exposure: string): string => EXPOSURE_LABEL[exposure] || exposure;

// lbAddress is a gateway load balancer's address, else the VPC load balancer's
// hostname, else its first public, else its first private address.
export function lbAddress(lb: VPCLoadBalancer): string {
  if (lb.status?.gateway?.address) return lb.status.gateway.address;
  const v = lb.status?.vpcLoadBalancer;
  return v?.hostname || v?.publicIPs?.[0] || v?.privateIPs?.[0] || '';
}

// memberCounts counts healthy and all members over every pool, from status.
export function memberCounts(lb: VPCLoadBalancer): { healthy: number; total: number } {
  const members = (lb.status?.pools || []).flatMap((p) => p.members || []);
  return { healthy: members.filter((m) => m.health === 'ok').length, total: members.length };
}

// The same right the BFF gate checks for a write (spec decision 37).
export const useCanWriteLoadBalancers = (): boolean =>
  useAccessReview({ group: 'vpc.rovs.ibm.com', resource: 'vpcnetworking', verb: 'update' })[0];

const LoadBalancersListPage: React.FC = () => {
  const { loadBalancers: allLBs, loading, error } = useLoadBalancers();
  const scope = useTenantScope();
  const loadBalancers = allLBs ? allLBs.filter((l) => scope.inScope(l.metadata.namespace)) : allLBs;
  const quota = scope.quotaFor('loadBalancers');
  const platformCanWrite = useCanWriteLoadBalancers();
  const canWrite = scope.isTenantUser ? scope.canWriteAnywhere : platformCanWrite;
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
          A load balancer spreads traffic over the VMs that carry a label. It is a VPC application load balancer, reached
          from the internet or from the VPC.
        </Text>
        {canWrite && (
          <Toolbar>
            <ToolbarContent>
              <ToolbarItem>
                <Button variant="primary" isDisabled={quota.left === 0} onClick={() => navigate(`${LB_LIST_PATH}/~new`)}>
                  Create load balancer
                </Button>
              </ToolbarItem>
              <ToolbarItem>{scope.isTenantUser && <QuotaNote quota={quota} noun="load balancer" />}</ToolbarItem>
            </ToolbarContent>
          </Toolbar>
        )}

        {error && (
          <Alert variant="danger" isInline title="Could not load load balancers" style={{ marginBottom: '16px' }}>
            {error.message}
          </Alert>
        )}

        {error ? null : !loadBalancers || loadBalancers.length === 0 ? (
          <EmptyState>
            <EmptyStateHeader titleText="No load balancers yet." icon={<EmptyStateIcon icon={NetworkIcon} />} />
            <EmptyStateBody>Create one to spread traffic over a set of VMs.</EmptyStateBody>
          </EmptyState>
        ) : (
          <Table aria-label="Load balancers table" variant="compact">
            <Thead>
              <Tr>
                <Th>Name</Th>
                <Th>Namespace</Th>
                <Th>Who connects</Th>
                <Th>Phase</Th>
                <Th>Address</Th>
                <Th>Healthy members</Th>
              </Tr>
            </Thead>
            <Tbody>
              {loadBalancers.map((lb) => {
                const { healthy, total } = memberCounts(lb);
                return (
                  <Tr key={`${lb.metadata.namespace}/${lb.metadata.name}`}>
                    <Td>
                      <Button variant="link" isInline onClick={() => navigate(lbDetailPath(lb))}>
                        {lb.metadata.name}
                      </Button>
                    </Td>
                    <Td>{lb.metadata.namespace}</Td>
                    <Td>{exposureLabel(lb.spec.exposure)}</Td>
                    <Td>
                      <Label color={phaseColor(lb.status?.phase)}>{lb.status?.phase || 'Pending'}</Label>
                    </Td>
                    <Td>{lbAddress(lb) || '-'}</Td>
                    <Td>{total > 0 ? `${healthy}/${total}` : '-'}</Td>
                  </Tr>
                );
              })}
            </Tbody>
          </Table>
        )}
      </PageSection>
    </VPCNetworkingShell>
  );
};

export default LoadBalancersListPage;
