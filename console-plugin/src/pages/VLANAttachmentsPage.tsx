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
} from '@patternfly/react-core';
import { CubesIcon } from '@patternfly/react-icons';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { useK8sVLANAttachments, useClusterInfo, useNetworkDefinitions } from '../api/hooks';
import { mergeVLANAttachments } from '../utils/vlanAttachments';
import { VLANAttachmentResource } from '../api/types';
import { HealthBadge } from '../health/HealthBadge';
import { resolveStatusHealth } from '../health/resolve';
import { formatRelativeTime } from '../utils/formatters';
import VPCNetworkingShell from '../components/VPCNetworkingShell';

const VLANAttachmentsPage: React.FC = () => {
  const { loading: clusterInfoLoading } = useClusterInfo();

  const { attachments, loading: attachmentsLoading } = useK8sVLANAttachments();
  // LocalNet CUDNs record their VLAN attachments as annotations; the operator's
  // VLANAttachment CR can be absent (e.g. removed by another controller), so
  // merge in synthetic rows from the CUDN annotations to show them regardless.
  const { networks } = useNetworkDefinitions();
  const mergedAttachments = React.useMemo(
    () => mergeVLANAttachments(attachments || [], networks || []),
    [attachments, networks],
  );
  const loading = clusterInfoLoading || attachmentsLoading;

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
          VLAN attachments on bare metal worker nodes that connect VPC subnets to OVN LocalNet networks.
        </Text>

        {(!mergedAttachments || mergedAttachments.length === 0) ? (
          <EmptyState>
            <EmptyStateHeader titleText="No VLAN attachments found" icon={<EmptyStateIcon icon={CubesIcon} />} />
            <EmptyStateBody>
              VLAN attachments are automatically configured when bare metal workers join the cluster.
            </EmptyStateBody>
          </EmptyState>
        ) : (
          <Table aria-label="VLAN Attachments table" variant="compact">
            <Thead>
              <Tr>
                <Th>Name</Th>
                <Th>Node</Th>
                <Th>VLAN ID</Th>
                <Th>Network</Th>
                <Th>Status</Th>
                <Th>Sync</Th>
                <Th>Age</Th>
              </Tr>
            </Thead>
            <Tbody>
              {mergedAttachments.map((item: VLANAttachmentResource) => (
                <Tr key={item.metadata?.name || item.id || item.name}>
                  <Td>{item.metadata?.name || item.name || '-'}</Td>
                  <Td>{item.spec?.nodeName || '-'}</Td>
                  <Td>{item.spec?.vlanID ?? '-'}</Td>
                  <Td>{item.metadata?.labels?.['vpc.rovs.ibm.com/network'] || '-'}</Td>
                  <Td><HealthBadge status={resolveStatusHealth(item.status?.attachmentStatus)} /></Td>
                  <Td><HealthBadge status={resolveStatusHealth(item.status?.syncStatus)} /></Td>
                  <Td>{formatRelativeTime(item.metadata?.creationTimestamp || item.createdAt)}</Td>
                </Tr>
              ))}
            </Tbody>
          </Table>
        )}
      </PageSection>
    </VPCNetworkingShell>
  );
};

export default VLANAttachmentsPage;
