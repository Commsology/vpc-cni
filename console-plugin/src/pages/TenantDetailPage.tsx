import React, { useState } from 'react';
import { useParams } from 'react-router-dom-v5-compat';
import {
  PageSection,
  Card,
  CardBody,
  CardTitle,
  Spinner,
  Alert,
  Button,
  DescriptionList,
  DescriptionListGroup,
  DescriptionListTerm,
  DescriptionListDescription,
  List,
  ListItem,
} from '@patternfly/react-core';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { useTenant, useUnassignedTenantResources, assignTenantResource } from '../api/hooks';
import VPCNetworkingShell from '../components/VPCNetworkingShell';
import { usageLabel } from './TenantsListPage';

const listOrDash = (items?: string[]) =>
  items && items.length > 0 ? (
    <List isPlain>
      {items.map((i) => (
        <ListItem key={i}>{i}</ListItem>
      ))}
    </List>
  ) : (
    '-'
  );

const TenantDetailPage: React.FC = () => {
  const { name = '' } = useParams<{ name: string }>();
  const { tenant, loading, error } = useTenant(name);
  const { items: unassigned, refetch } = useUnassignedTenantResources();
  const [assignError, setAssignError] = useState('');
  const [busy, setBusy] = useState('');

  const assign = async (kind: string, id: string) => {
    setBusy(id);
    setAssignError('');
    const resp = await assignTenantResource(name, kind, id);
    setBusy('');
    if (resp && resp.error) {
      setAssignError(typeof resp.error.message === 'string' ? resp.error.message : 'Assign failed');
      return;
    }
    refetch();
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
  if (error || !tenant) {
    return (
      <VPCNetworkingShell>
        <PageSection>
          <Alert variant="danger" isInline title="Could not load this tenant">
            {error?.message || 'Tenant not found.'}
          </Alert>
        </PageSection>
      </VPCNetworkingShell>
    );
  }

  const quotaRows: { label: string; key: 'vms' | 'gateways' | 'vnis' | 'floatingIPs' | 'publicAddressRanges' }[] = [
    { label: 'VMs', key: 'vms' },
    { label: 'Gateways', key: 'gateways' },
    { label: 'VNIs', key: 'vnis' },
    { label: 'FIPs', key: 'floatingIPs' },
    { label: 'Ranges', key: 'publicAddressRanges' },
  ];

  return (
    <VPCNetworkingShell>
      <PageSection>
        <Card style={{ marginBottom: '16px' }}>
          <CardTitle>{tenant.name}{tenant.dryRun ? ' (dry run: nothing is enforced)' : ''}</CardTitle>
          <CardBody>
            <DescriptionList isHorizontal>
              <DescriptionListGroup>
                <DescriptionListTerm>Namespaces</DescriptionListTerm>
                <DescriptionListDescription>{listOrDash(tenant.namespaces)}</DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>Networks</DescriptionListTerm>
                <DescriptionListDescription>{listOrDash([...(tenant.allow.networks || []), ...(tenant.allow.sharedNetworks || [])])}</DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>Security groups</DescriptionListTerm>
                <DescriptionListDescription>{listOrDash(tenant.allow.securityGroupIDs)}</DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>Floating IPs it may re-use</DescriptionListTerm>
                <DescriptionListDescription>{listOrDash(tenant.allow.floatingIPIDs)}</DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>Ranges it may re-use</DescriptionListTerm>
                <DescriptionListDescription>{listOrDash(tenant.allow.publicAddressRangeIDs)}</DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>Usage</DescriptionListTerm>
                <DescriptionListDescription>
                  {quotaRows.map((r) => (
                    <div key={r.key}>{usageLabel(r.label, tenant.used?.[r.key] ?? 0, tenant.quota?.[r.key])}</div>
                  ))}
                </DescriptionListDescription>
              </DescriptionListGroup>
            </DescriptionList>
          </CardBody>
        </Card>

        {tenant.conditions?.some((c) => c.status === 'True' && c.type !== 'Ready') && (
          <Card style={{ marginBottom: '16px' }}>
            <CardTitle>Conditions</CardTitle>
            <CardBody>
              {tenant.conditions
                .filter((c) => c.status === 'True' && c.type !== 'Ready')
                .map((c) => (
                  <Alert key={c.type} variant={c.type === 'Conflict' ? 'danger' : 'warning'} isInline title={c.type}>
                    {c.message}
                  </Alert>
                ))}
            </CardBody>
          </Card>
        )}

        {tenant.dryRun && (
          <Card style={{ marginBottom: '16px' }}>
            <CardTitle>Would be refused</CardTitle>
            <CardBody>{tenant.wouldRefuse.length === 0 ? 'Nothing would be refused.' : listOrDash(tenant.wouldRefuse)}</CardBody>
          </Card>
        )}

        {tenant.untagged.length > 0 && (
          <Card style={{ marginBottom: '16px' }}>
            <CardTitle>Resources that could not be tagged</CardTitle>
            <CardBody>{listOrDash(tenant.untagged)}</CardBody>
          </Card>
        )}

        <Card>
          <CardTitle>Console-made addresses with no tenant</CardTitle>
          <CardBody>
            {assignError && (
              <Alert variant="danger" isInline title="Assign failed" style={{ marginBottom: '16px' }}>
                {assignError}
              </Alert>
            )}
            {!unassigned || unassigned.length === 0 ? (
              'None.'
            ) : (
              <Table aria-label="Unassigned addresses" variant="compact">
                <Thead>
                  <Tr>
                    <Th>Name</Th>
                    <Th>Kind</Th>
                    <Th>Address</Th>
                    <Th />
                  </Tr>
                </Thead>
                <Tbody>
                  {unassigned.map((u) => (
                    <Tr key={u.id}>
                      <Td>{u.name}</Td>
                      <Td>{u.kind === 'floatingIP' ? 'Floating IP' : 'Public address range'}</Td>
                      <Td>{u.address || '-'}</Td>
                      <Td>
                        {u.orphaned ? (
                          <span>was tenant "{u.formerTenant}", which no longer exists</span>
                        ) : (
                          <Button
                            variant="secondary"
                            isDisabled={busy === u.id}
                            aria-label={`Assign ${u.name}`}
                            onClick={() => assign(u.kind, u.id)}
                          >
                            Assign
                          </Button>
                        )}
                      </Td>
                    </Tr>
                  ))}
                </Tbody>
              </Table>
            )}
          </CardBody>
        </Card>
      </PageSection>
    </VPCNetworkingShell>
  );
};

export default TenantDetailPage;
