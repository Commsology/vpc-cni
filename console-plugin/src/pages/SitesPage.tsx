import React, { useState } from 'react';
import {
  Alert,
  Button,
  Card,
  CardBody,
  CardTitle,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  EmptyState,
  EmptyStateBody,
  EmptyStateHeader,
  Label,
  List,
  ListItem,
  PageSection,
  Spinner,
  Text,
  TextVariants,
} from '@patternfly/react-core';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { useSites } from '../api/hooks';
import { VPCSite } from '../api/types';
import VPCNetworkingShell from '../components/VPCNetworkingShell';
import SiteActionModal from '../components/SiteActionModal';

const yesNo = (v?: boolean) => (v ? 'Yes' : 'No');

const SiteCard: React.FC<{ site: VPCSite; onChanged: () => void }> = ({ site, onChanged }) => {
  const [action, setAction] = useState<'activate' | 'deactivate' | null>(null);
  const s = site.status ?? {};
  const active = site.spec.state === 'Active';
  return (
    <Card style={{ marginBottom: '16px' }}>
      <CardTitle>
        {site.spec.name}{' '}
        <Label color={active ? 'green' : 'grey'}>{site.spec.state}</Label>{' '}
        {!active && <Label variant="outline">{site.spec.standbyMode ?? 'Warm'}</Label>}
      </CardTitle>
      <CardBody>
        {s.warnings?.map((w) => (
          <Alert key={w} variant="warning" isInline title={w} style={{ marginBottom: '12px' }} />
        ))}
        <DescriptionList isHorizontal isCompact>
          <DescriptionListGroup>
            <DescriptionListTerm>Applied</DescriptionListTerm>
            <DescriptionListDescription>
              {s.state ?? '-'} ({s.phase ?? 'Pending'})
            </DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>Epoch</DescriptionListTerm>
            <DescriptionListDescription>
              {site.spec.epoch} (applied {s.epoch ?? 0})
            </DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>Link</DescriptionListTerm>
            <DescriptionListDescription>
              {site.spec.link ? (
                <>
                  Healthy: {yesNo(s.link?.healthy)}. Denied here: {s.link?.deniedOwn?.join(', ') || 'none'}. Denied at the
                  other site: {s.link?.deniedPeer?.join(', ') || 'none'}.
                </>
              ) : (
                'No Transit Gateway link'
              )}
            </DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>Networks ready</DescriptionListTerm>
            <DescriptionListDescription>{yesNo(s.networksReady)}</DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>Last activation</DescriptionListTerm>
            <DescriptionListDescription>
              {s.lastActivation ? (
                <>
                  epoch {s.lastActivation.epoch}, {new Date(s.lastActivation.time).toLocaleString()},{' '}
                  <span>{`${s.lastActivation.seconds} s`}</span>
                </>
              ) : (
                'Never'
              )}
            </DescriptionListDescription>
          </DescriptionListGroup>
        </DescriptionList>

        {s.readiness && s.readiness.length > 0 && (
          <>
            <Text component={TextVariants.h4} style={{ marginTop: '16px' }}>
              What the site waits for
            </Text>
            <List>
              {s.readiness.map((r) => (
                <ListItem key={r}>{r}</ListItem>
              ))}
            </List>
          </>
        )}

        {s.gateways && s.gateways.length > 0 && (
          <Table aria-label={`Gateways of site ${site.spec.name}`} variant="compact" style={{ marginTop: '16px' }}>
            <Thead>
              <Tr>
                <Th>Gateway</Th>
                <Th>Ready</Th>
                <Th>Held</Th>
              </Tr>
            </Thead>
            <Tbody>
              {s.gateways.map((g) => (
                <Tr key={`${g.namespace}/${g.name}`}>
                  <Td>{`${g.namespace}/${g.name}`}</Td>
                  <Td>{yesNo(g.ready)}</Td>
                  <Td>{g.held || '-'}</Td>
                </Tr>
              ))}
            </Tbody>
          </Table>
        )}

        {s.publicAddresses && s.publicAddresses.length > 0 && (
          <>
            <Text component={TextVariants.h4} style={{ marginTop: '16px' }}>
              Public names
            </Text>
            <Table aria-label={`Public names of site ${site.spec.name}`} variant="compact">
              <Thead>
                <Tr>
                  <Th>Name</Th>
                  <Th>Type</Th>
                  <Th>This site's address</Th>
                  <Th>DNS</Th>
                </Tr>
              </Thead>
              <Tbody>
                {s.publicAddresses.map((a) => (
                  <Tr key={`${a.name}/${a.type}`}>
                    <Td>{a.name}</Td>
                    <Td>{a.type}</Td>
                    <Td>{a.address || '-'}</Td>
                    <Td>{a.applied ? 'Points here' : 'Not yet'}</Td>
                  </Tr>
                ))}
              </Tbody>
            </Table>
          </>
        )}

        <Button
          variant={active ? 'secondary' : 'primary'}
          style={{ marginTop: '16px' }}
          onClick={() => setAction(active ? 'deactivate' : 'activate')}
        >
          {active ? 'Make this site Standby' : 'Activate this site'}
        </Button>
        {action && (
          <SiteActionModal
            isOpen
            siteName={site.spec.name}
            objectName={site.metadata.name}
            action={action}
            onClose={() => setAction(null)}
            onDone={() => {
              setAction(null);
              onChanged();
            }}
          />
        )}
      </CardBody>
    </Card>
  );
};

const SitesPage: React.FC = () => {
  const { sites, loading, error, refetch } = useSites();

  if (loading && !sites) {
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
          A site is this cluster's half of a prod and DR pair. Only the Active site announces the shared VM ranges and
          runs its gateways live.
        </Text>
        {error && (
          <Alert variant="danger" isInline title="Could not load sites" style={{ marginBottom: '16px' }}>
            {error.message}
          </Alert>
        )}
        {error ? null : !sites || sites.length === 0 ? (
          <EmptyState>
            <EmptyStateHeader titleText="No sites" />
            <EmptyStateBody>No VPCSite on this cluster. This cluster runs as a single site.</EmptyStateBody>
          </EmptyState>
        ) : (
          sites.map((s) => (
            <SiteCard
              key={s.metadata.name}
              site={s}
              onChanged={() => {
                refetch();
                setTimeout(refetch, 5000);
              }}
            />
          ))
        )}
      </PageSection>
    </VPCNetworkingShell>
  );
};

export default SitesPage;
