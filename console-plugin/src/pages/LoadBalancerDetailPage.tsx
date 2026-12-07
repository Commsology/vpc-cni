import React, { useEffect, useState } from 'react';
import { useParams, useLocation, useNavigate, Link } from 'react-router-dom-v5-compat';
import {
  PageSection,
  PageSectionVariants,
  Breadcrumb,
  BreadcrumbItem,
  Card,
  CardBody,
  CardTitle,
  Spinner,
  Alert,
  Button,
  ButtonVariant,
  Label,
  Modal,
  ModalVariant,
  DescriptionList,
  DescriptionListGroup,
  DescriptionListTerm,
  DescriptionListDescription,
  Title,
} from '@patternfly/react-core';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { useLoadBalancer, useLoadBalancerMembers } from '../api/hooks';
import { apiClient } from '../api/client';
import { VPCLoadBalancer } from '../api/types';
import VPCNetworkingShell from '../components/VPCNetworkingShell';
import { phaseColor } from './SiteVPNDetailPage';
import { LB_LIST_PATH, exposureLabel, lbAddress, useCanWriteLoadBalancers } from './LoadBalancersListPage';

const MEMBERS_REFRESH_MS = 30000;

const HEALTH: Record<string, { text: string; color: 'green' | 'red' | 'grey' }> = {
  ok: { text: 'Healthy', color: 'green' },
  faulted: { text: 'Failing', color: 'red' },
};

// placedIn says where the load balancer listens: in a gateway (and on which
// of its networks), in a network's subnet, or in a subnet.
const placedIn = (p: VPCLoadBalancer['spec']['placement']): string => {
  if (p.gateway) return p.network ? `gateway ${p.gateway}, network ${p.network}` : `gateway ${p.gateway}, floating IP`;
  return p.network ? `network ${p.network}` : `subnet ${p.subnetID || '-'}`;
};

const healthOf = (h: string) => HEALTH[h] || { text: 'Unknown', color: 'grey' as const };

const LoadBalancerDetailPage: React.FC = () => {
  const { name = '' } = useParams<{ name: string }>();
  const location = useLocation();
  const navigate = useNavigate();
  const namespace = new URLSearchParams(location.search).get('namespace') || '';
  const { loadBalancer: lb, loading, error } = useLoadBalancer(name, namespace);
  const { members, refetch: refetchMembers } = useLoadBalancerMembers(name, namespace);
  const canWrite = useCanWriteLoadBalancers();

  const [confirmDelete, setConfirmDelete] = useState(false);
  const [busy, setBusy] = useState(false);
  const [deleteError, setDeleteError] = useState('');

  useEffect(() => {
    const t = setInterval(refetchMembers, MEMBERS_REFRESH_MS);
    return () => clearInterval(t);
  }, [refetchMembers]);

  const onDelete = async () => {
    setBusy(true);
    setDeleteError('');
    const resp = await apiClient.deleteLoadBalancer(name, namespace);
    setBusy(false);
    if (resp.error) {
      setDeleteError(resp.error.message);
      return;
    }
    navigate(LB_LIST_PATH);
  };

  if (namespace === '') {
    return (
      <VPCNetworkingShell>
        <PageSection>
          <Alert variant="warning" isInline title="No namespace">
            This link does not name a namespace. Open the load balancer from the list.
          </Alert>
        </PageSection>
      </VPCNetworkingShell>
    );
  }
  if (loading) {
    return (
      <VPCNetworkingShell>
        <PageSection>
          <Spinner size="xl" />
        </PageSection>
      </VPCNetworkingShell>
    );
  }
  if (error || !lb) {
    return (
      <VPCNetworkingShell>
        <PageSection>
          <Alert variant="danger" isInline title="Could not load the load balancer">
            {error?.message || `Load balancer ${name} was not found.`}
          </Alert>
        </PageSection>
      </VPCNetworkingShell>
    );
  }

  const phase = lb.status?.phase || 'Pending';
  const pools = members?.pools || lb.status?.pools || [];

  return (
    <VPCNetworkingShell>
      <PageSection variant={PageSectionVariants.light}>
        <Breadcrumb>
          <BreadcrumbItem>
            <Link to={LB_LIST_PATH}>Load balancers</Link>
          </BreadcrumbItem>
          <BreadcrumbItem isActive>{name}</BreadcrumbItem>
        </Breadcrumb>
        <div style={{ display: 'flex', alignItems: 'center', gap: 12, marginTop: 8 }}>
          <Title headingLevel="h1">{name}</Title>
          <Label color={phaseColor(phase)}>{phase}</Label>
          {canWrite && (
            <div style={{ marginLeft: 'auto', display: 'flex', gap: 8 }}>
              <Button
                variant={ButtonVariant.secondary}
                onClick={() => navigate(`${LB_LIST_PATH}/${encodeURIComponent(name)}/edit?namespace=${encodeURIComponent(namespace)}`)}
              >
                Edit
              </Button>
              <Button variant={ButtonVariant.danger} onClick={() => setConfirmDelete(true)}>
                Delete
              </Button>
            </div>
          )}
        </div>
      </PageSection>

      <PageSection>
        {lb.status?.message && (
          <Alert variant={phase === 'Failed' ? 'danger' : 'warning'} isInline title={lb.status.message} style={{ marginBottom: 16 }} />
        )}

        {(lb.status?.conditions || [])
          .filter((c) => c.status === 'False')
          .map((c) => (
            <Alert key={c.type} variant="warning" isInline title={`${c.type}: ${c.message || c.reason || 'not met'}`} style={{ marginBottom: 16 }} />
          ))}

        <Card style={{ marginBottom: 16 }}>
          <CardTitle>Details</CardTitle>
          <CardBody>
            <DescriptionList isHorizontal>
              <DescriptionListGroup>
                <DescriptionListTerm>Namespace</DescriptionListTerm>
                <DescriptionListDescription>{namespace}</DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>Who connects</DescriptionListTerm>
                <DescriptionListDescription>{exposureLabel(lb.spec.exposure)}</DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>Address</DescriptionListTerm>
                <DescriptionListDescription>{lbAddress(lb) || '-'}</DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>Placed in</DescriptionListTerm>
                <DescriptionListDescription>
                  {placedIn(lb.spec.placement)}
                </DescriptionListDescription>
              </DescriptionListGroup>
            </DescriptionList>
          </CardBody>
        </Card>

        <Card style={{ marginBottom: 16 }}>
          <CardTitle>Listeners</CardTitle>
          <CardBody>
            <Table aria-label="Listeners" variant="compact">
              <Thead>
                <Tr>
                  <Th>Name</Th>
                  <Th>Protocol</Th>
                  <Th>Port</Th>
                  <Th>Pool</Th>
                  <Th>Rules</Th>
                </Tr>
              </Thead>
              <Tbody>
                {lb.spec.listeners.map((l) => (
                  <Tr key={l.name}>
                    <Td>{l.name}</Td>
                    <Td>{l.protocol}</Td>
                    <Td>{l.port}</Td>
                    <Td>{l.pool}</Td>
                    <Td>{l.rules?.length || 0}</Td>
                  </Tr>
                ))}
              </Tbody>
            </Table>
          </CardBody>
        </Card>

        <Card>
          <CardTitle>Members</CardTitle>
          <CardBody>
            {members?.stale && (
              <Alert variant="warning" isInline title="Health is from the last check, the VPC could not be read now." style={{ marginBottom: 8 }} />
            )}
            {members?.message && !members.stale && <div style={{ marginBottom: 8 }}>{members.message}</div>}
            {pools.length === 0 && <div>No members yet.</div>}
            {pools.map((p) => (
              <div key={p.name} style={{ marginBottom: 16 }}>
                <Title headingLevel="h3" size="md">
                  Pool {p.name}
                </Title>
                <Table aria-label={`Members of pool ${p.name}`} variant="compact">
                  <Thead>
                    <Tr>
                      <Th>VM</Th>
                      <Th>Address</Th>
                      <Th>Port</Th>
                      <Th>Health</Th>
                    </Tr>
                  </Thead>
                  <Tbody>
                    {(p.members || []).map((m) => {
                      const h = healthOf(m.health);
                      return (
                        <Tr key={`${m.address}:${m.port}`}>
                          <Td>{m.vm || 'static'}</Td>
                          <Td>{m.address}</Td>
                          <Td>{m.port}</Td>
                          <Td>
                            <Label color={h.color}>{h.text}</Label>
                          </Td>
                        </Tr>
                      );
                    })}
                  </Tbody>
                </Table>
              </div>
            ))}
          </CardBody>
        </Card>
      </PageSection>

      <Modal
        variant={ModalVariant.small}
        title="Delete load balancer?"
        isOpen={confirmDelete}
        onClose={() => setConfirmDelete(false)}
        actions={[
          <Button key="delete" variant={ButtonVariant.danger} onClick={onDelete} isDisabled={busy} isLoading={busy}>
            Delete
          </Button>,
          <Button key="cancel" variant={ButtonVariant.link} onClick={() => setConfirmDelete(false)}>
            Cancel
          </Button>,
        ]}
      >
        {`Load balancer ${name} and its VPC load balancer will be deleted. Clients can no longer reach the VMs through it.`}
        {deleteError && (
          <Alert variant="danger" isInline title={deleteError} style={{ marginTop: 8 }} />
        )}
      </Modal>
    </VPCNetworkingShell>
  );
};

export default LoadBalancerDetailPage;
