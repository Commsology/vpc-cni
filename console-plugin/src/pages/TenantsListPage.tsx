import React from 'react';
import {
  PageSection,
  Spinner,
  Text,
  TextVariants,
  Alert,
  EmptyState,
  EmptyStateBody,
  EmptyStateHeader,
  EmptyStateIcon,
  Label,
  LabelGroup,
} from '@patternfly/react-core';
import { UsersIcon } from '@patternfly/react-icons';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { useNavigate } from 'react-router-dom-v5-compat';
import { useTenants, useUnassignedTenantResources } from '../api/hooks';
import { Tenant, TenantCounts } from '../api/types';
import VPCNetworkingShell from '../components/VPCNetworkingShell';

const kinds: { key: keyof TenantCounts; label: string }[] = [
  { key: 'vms', label: 'VMs' },
  { key: 'gateways', label: 'Gateways' },
  { key: 'vnis', label: 'VNIs' },
  { key: 'floatingIPs', label: 'FIPs' },
  { key: 'publicAddressRanges', label: 'Ranges' },
];

// usageLabel is "FIPs 3/5", or "FIPs 3 / no limit" when the tenant sets no quota.
export function usageLabel(label: string, used: number, quota?: number): string {
  return quota === undefined || quota === null ? `${label} ${used} / no limit` : `${label} ${used}/${quota}`;
}

function condition(t: Tenant, type: string) {
  return t.conditions?.find((c) => c.type === type && c.status === 'True');
}

const TenantStatus: React.FC<{ tenant: Tenant }> = ({ tenant }) => {
  const conflict = condition(tenant, 'Conflict');
  const over = condition(tenant, 'OverQuota');
  const overcommitted = condition(tenant, 'Overcommitted');
  if (!conflict && !over && !overcommitted) {
    return <Label color="green">{tenant.dryRun ? 'Dry run' : 'Ready'}</Label>;
  }
  return (
    <>
      {conflict && (
        <div>
          <Label color="red">Conflict</Label> {conflict.message}
        </div>
      )}
      {over && (
        <div>
          <Label color="gold">Over quota</Label> {over.message}
        </div>
      )}
      {overcommitted && (
        <div>
          <Label color="gold">Overcommitted</Label> {overcommitted.message}
        </div>
      )}
    </>
  );
};

const TenantsListPage: React.FC = () => {
  const { tenants, loading, error } = useTenants();
  const { items: unassigned } = useUnassignedTenantResources();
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

  const unassignedCount = unassigned?.length ?? 0;

  return (
    <VPCNetworkingShell>
      <PageSection>
        <Text component={TextVariants.p} style={{ marginBottom: '16px', color: 'var(--pf-v5-global--Color--200)' }}>
          Tenants group namespaces and limit what they may use and how much. A namespace in no tenant is not limited.
        </Text>

        {error && (
          <Alert variant="danger" isInline title="Could not load tenants" style={{ marginBottom: '16px' }}>
            {error.message}
          </Alert>
        )}

        {unassignedCount > 0 && (
          <Alert variant="info" isInline title={`Console-made addresses not assigned to a tenant: ${unassignedCount}`} style={{ marginBottom: '16px' }}>
            Open a tenant to assign them.
          </Alert>
        )}

        {!tenants || tenants.length === 0 ? (
          <EmptyState>
            <EmptyStateHeader titleText="No tenants" icon={<EmptyStateIcon icon={UsersIcon} />} />
            <EmptyStateBody>
              Create a Tenant to limit what a set of namespaces may use. Until then nothing is limited.
            </EmptyStateBody>
          </EmptyState>
        ) : (
          <Table aria-label="Tenants table" variant="compact">
            <Thead>
              <Tr>
                <Th>Name</Th>
                <Th>Namespaces</Th>
                <Th>Usage</Th>
                <Th>Account headroom</Th>
                <Th>Status</Th>
              </Tr>
            </Thead>
            <Tbody>
              {tenants.map((t) => (
                <Tr key={t.name}>
                  <Td>
                    <a
                      href={`/vpc-networking/tenants/${t.name}`}
                      onClick={(e) => {
                        e.preventDefault();
                        navigate(`/vpc-networking/tenants/${t.name}`);
                      }}
                    >
                      {t.name}
                    </a>
                  </Td>
                  <Td>{t.namespaces?.length ?? 0}</Td>
                  <Td>
                    <LabelGroup numLabels={5}>
                      {kinds.map((k) => (
                        <Label key={k.key} isCompact>
                          {usageLabel(k.label, t.used?.[k.key] ?? 0, t.quota?.[k.key])}
                        </Label>
                      ))}
                    </LabelGroup>
                  </Td>
                  <Td>
                    {t.headroom?.floatingIPs !== undefined ? `${t.headroom.floatingIPs} floating IPs` : '-'}
                    {t.headroom?.publicAddressRanges !== undefined ? `, ${t.headroom.publicAddressRanges} ranges` : ''}
                  </Td>
                  <Td>
                    <TenantStatus tenant={t} />
                  </Td>
                </Tr>
              ))}
            </Tbody>
          </Table>
        )}
      </PageSection>
    </VPCNetworkingShell>
  );
};

export default TenantsListPage;
