import React, { useState } from 'react';
import {
  PageSection,
  Button,
  ButtonVariant,
  Toolbar,
  ToolbarContent,
  ToolbarItem,
  Spinner,
  Text,
  TextVariants,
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
import { useFloatingIPs } from '../api/hooks';
import { FloatingIP } from '../api/types';
import { apiClient } from '../api/client';
import { HealthBadge } from '../health/HealthBadge';
import { resolveStatusHealth } from '../health/resolve';
import VPCNetworkingShell from '../components/VPCNetworkingShell';
import CreateFloatingIPModal from '../components/CreateFloatingIPModal';

const FloatingIPsPage: React.FC = () => {
  const { floatingIps, loading, error, refetch } = useFloatingIPs();
  const [isCreateOpen, setIsCreateOpen] = useState(false);
  const navigate = useNavigate();

  const [deleteTarget, setDeleteTarget] = useState<FloatingIP | null>(null);
  const [isDeleting, setIsDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState('');

  const handleDelete = async () => {
    if (!deleteTarget) return;
    setIsDeleting(true);
    setDeleteError('');
    try {
      const resp = await apiClient.deleteFloatingIP(deleteTarget.id);
      if (resp.error) {
        const msg = resp.error.message || 'Delete failed';
        setDeleteError(typeof msg === 'string' ? msg : JSON.stringify(msg));
        setIsDeleting(false);
        return;
      }
      setDeleteTarget(null);
      setIsDeleting(false);
      refetch();
    } catch (e) {
      setIsDeleting(false);
      setDeleteError(e instanceof Error ? e.message : JSON.stringify(e));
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
          Public floating IPs that can be attached to VNIs to give VMs internet-reachable addresses.
        </Text>
        <Toolbar>
          <ToolbarContent>
            <ToolbarItem>
              <Button variant={ButtonVariant.primary} onClick={() => setIsCreateOpen(true)}>
                Reserve Floating IP
              </Button>
            </ToolbarItem>
          </ToolbarContent>
        </Toolbar>

        {error && (
          <div style={{ color: 'var(--pf-v5-global--danger-color--100)', marginBottom: '16px' }}>
            Error loading floating IPs: {error.message}
          </div>
        )}

        {(!floatingIps || floatingIps.length === 0) ? (
          <EmptyState>
            <EmptyStateHeader titleText="No floating IPs found" icon={<EmptyStateIcon icon={CubesIcon} />} />
            <EmptyStateBody>
              Reserve a floating IP to give a VM an internet-reachable address.
            </EmptyStateBody>
          </EmptyState>
        ) : (
          <Table aria-label="Floating IPs table" variant="compact">
            <Thead>
              <Tr>
                <Th>Name</Th>
                <Th>Address</Th>
                <Th>Target</Th>
                <Th>Zone</Th>
                <Th>Status</Th>
                <Th />
              </Tr>
            </Thead>
            <Tbody>
              {floatingIps.map((fip) => (
                <Tr key={fip.id || fip.name}>
                  <Td>
                    <Button variant="link" isInline onClick={() => navigate(`/vpc-networking/floating-ips/${fip.id}`)}>
                      {fip.name || '-'}
                    </Button>
                  </Td>
                  <Td>{fip.address || '-'}</Td>
                  <Td>{fip.target?.name || '-'}</Td>
                  <Td>{fip.zone?.name || '-'}</Td>
                  <Td><HealthBadge status={resolveStatusHealth(fip.status)} /></Td>
                  <Td isActionCell>
                    <Button variant={ButtonVariant.link} isDanger onClick={() => { setDeleteTarget(fip); setDeleteError(''); }}>
                      Delete
                    </Button>
                  </Td>
                </Tr>
              ))}
            </Tbody>
          </Table>
        )}
      </PageSection>

      <CreateFloatingIPModal
        isOpen={isCreateOpen}
        onClose={() => setIsCreateOpen(false)}
        onCreated={() => {
          setIsCreateOpen(false);
          refetch();
        }}
      />

      <Modal
        variant={ModalVariant.small}
        title={`Delete ${deleteTarget?.name || 'floating IP'}?`}
        isOpen={!!deleteTarget}
        onClose={() => setDeleteTarget(null)}
        actions={[
          <Button key="cancel" variant={ButtonVariant.link} onClick={() => setDeleteTarget(null)} isDisabled={isDeleting}>
            Cancel
          </Button>,
          <Button key="delete" variant={ButtonVariant.danger} onClick={handleDelete} isLoading={isDeleting} isDisabled={isDeleting}>
            Delete
          </Button>,
        ]}
      >
        {deleteError && (
          <Alert variant="danger" isInline title={deleteError} style={{ marginBottom: '16px' }} />
        )}
        Are you sure you want to delete <strong>{deleteTarget?.name || deleteTarget?.id}</strong>?
        {deleteTarget?.target && (
          <> This floating IP is currently attached to <strong>{deleteTarget.target.name}</strong>.</>
        )}
      </Modal>
    </VPCNetworkingShell>
  );
};

export default FloatingIPsPage;
