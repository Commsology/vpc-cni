import React, { useState } from 'react';
import {
  PageSection,
  Spinner,
  Text,
  TextVariants,
  Button,
  ButtonVariant,
  Toolbar,
  ToolbarContent,
  ToolbarItem,
  Label,
  Modal,
  ModalVariant,
  Alert,
  EmptyState,
  EmptyStateBody,
  EmptyStateHeader,
  EmptyStateIcon,
} from '@patternfly/react-core';
import { CubesIcon } from '@patternfly/react-icons';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { useNavigate } from 'react-router-dom-v5-compat';
import { useNetworkGateways } from '../api/hooks';
import { useTenantScope } from '../tenant/scope';
import QuotaNote from '../tenant/QuotaNote';
import { HealthBadge } from '../health/HealthBadge';
import { resolveGatewayHealth } from '../health/resolve';
import { formatRelativeTime } from '../utils/formatters';
import VPCNetworkingShell from '../components/VPCNetworkingShell';
import NetworkGatewayCreateModal from '../components/NetworkGatewayCreateModal';
import apiClient from '../api/client';
import { NetworkGateway } from '../api/types';

const NetworkGatewaysListPage: React.FC = () => {
  const { networkGateways: allGateways, loading, error, refetch } = useNetworkGateways();
  const scope = useTenantScope();
  const networkGateways = allGateways ? allGateways.filter((g) => scope.inScope(g.namespace)) : allGateways;
  const quota = scope.quotaFor('gateways');
  const [isCreateOpen, setIsCreateOpen] = useState(false);
  const navigate = useNavigate();

  const [deleteTarget, setDeleteTarget] = useState<NetworkGateway | null>(null);
  const [deleteInProgress, setDeleteInProgress] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);

  const handleDelete = async () => {
    if (!deleteTarget) return;
    setDeleteInProgress(true);
    setDeleteError(null);
    const resp = await apiClient.deleteNetworkGateway(deleteTarget.name, deleteTarget.namespace);
    setDeleteInProgress(false);
    if (resp.error) {
      setDeleteError(resp.error.message);
    } else {
      setDeleteTarget(null);
      refetch();
    }
  };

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
          VPCNetworkGateway resources providing routed egress and network gateway functions.
        </Text>
        {scope.canWriteAnywhere && (
          <Toolbar>
            <ToolbarContent>
              <ToolbarItem>
                <Button variant="primary" isDisabled={quota.left === 0} onClick={() => setIsCreateOpen(true)}>
                  Create Network Gateway
                </Button>
              </ToolbarItem>
              <ToolbarItem>{scope.isTenantUser && <QuotaNote quota={quota} noun="gateway" />}</ToolbarItem>
            </ToolbarContent>
          </Toolbar>
        )}

        {error && (
          <div style={{ color: 'var(--pf-v5-global--danger-color--100)', marginBottom: '16px' }}>
            Error loading network gateways: {error.message}
          </div>
        )}

        {(!networkGateways || networkGateways.length === 0) ? (
          <EmptyState>
            <EmptyStateHeader titleText="No network gateways found" icon={<EmptyStateIcon icon={CubesIcon} />} />
            <EmptyStateBody>
              Create a VPCNetworkGateway to provide routed egress or inter-segment routing.
            </EmptyStateBody>
          </EmptyState>
        ) : (
          <Table aria-label="Network gateways table" variant="compact">
            <Thead>
              <Tr>
                <Th>Name</Th>
                <Th>Namespace</Th>
                <Th>Mode</Th>
                <Th>Phase</Th>
                <Th>Floating IP</Th>
                <Th>PAR CIDR</Th>
                <Th>Age</Th>
                <Th />
              </Tr>
            </Thead>
            <Tbody>
              {networkGateways.map((gw) => (
                <Tr key={`${gw.namespace}/${gw.name}`}>
                  <Td>
                    <Button variant="link" isInline onClick={() => navigate(`/vpc-networking/network-gateways/${gw.name}?namespace=${gw.namespace}`)}>
                      {gw.name}
                    </Button>
                  </Td>
                  <Td>{gw.namespace}</Td>
                  <Td>
                    <Label
                      isCompact
                      color={gw.mode === 'Gateway' ? 'green' : 'blue'}
                    >
                      {gw.mode || 'Router'}
                    </Label>
                  </Td>
                  <Td><HealthBadge status={resolveGatewayHealth(gw)} /></Td>
                  <Td>{gw.floatingIP ? <code>{gw.floatingIP}</code> : '\u2014'}</Td>
                  <Td>{gw.publicAddressRangeCIDR ? <code>{gw.publicAddressRangeCIDR}</code> : '\u2014'}</Td>
                  <Td>{formatRelativeTime(gw.creationTimestamp)}</Td>
                  <Td isActionCell>
                    <Button variant={ButtonVariant.link} isDanger onClick={() => setDeleteTarget(gw)}>
                      Delete
                    </Button>
                  </Td>
                </Tr>
              ))}
            </Tbody>
          </Table>
        )}
      </PageSection>

      {/* Delete Confirmation Modal */}
      <Modal
        variant={ModalVariant.small}
        title="Delete Network Gateway"
        isOpen={!!deleteTarget}
        onClose={() => { setDeleteTarget(null); setDeleteError(null); }}
        actions={[
          <Button
            key="cancel"
            variant={ButtonVariant.link}
            isDisabled={deleteInProgress}
            onClick={() => { setDeleteTarget(null); setDeleteError(null); }}
          >
            Cancel
          </Button>,
          <Button
            key="delete"
            variant={ButtonVariant.danger}
            isLoading={deleteInProgress}
            isDisabled={deleteInProgress}
            onClick={handleDelete}
          >
            Delete
          </Button>,
        ]}
      >
        {deleteError && (
          <Alert variant="danger" isInline title={deleteError} style={{ marginBottom: '16px' }} />
        )}
        Are you sure you want to delete <strong>{deleteTarget?.name}</strong> in namespace{' '}
        <strong>{deleteTarget?.namespace}</strong>? This action cannot be undone.
      </Modal>

      <NetworkGatewayCreateModal
        isOpen={isCreateOpen}
        onClose={() => setIsCreateOpen(false)}
        onCreated={() => { setIsCreateOpen(false); refetch(); }}
      />
    </VPCNetworkingShell>
  );
};

NetworkGatewaysListPage.displayName = 'NetworkGatewaysListPage';

export default NetworkGatewaysListPage;
