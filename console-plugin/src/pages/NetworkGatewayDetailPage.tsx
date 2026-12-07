import React, { useState } from 'react';
import { useParams, useLocation } from 'react-router-dom-v5-compat';
import {
  PageSection,
  PageSectionVariants,
  Card,
  CardBody,
  CardTitle,
  Breadcrumb,
  BreadcrumbItem,
  Spinner,
  DescriptionList,
  DescriptionListGroup,
  DescriptionListTerm,
  DescriptionListDescription,
  Label,
  Tabs,
  Tab,
  TabTitleText,
  Grid,
  GridItem,
  EmptyState,
  EmptyStateBody,
  EmptyStateHeader,
  EmptyStateIcon,
  Text,
  TextVariants,
} from '@patternfly/react-core';
import { CubesIcon } from '@patternfly/react-icons';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { Link } from 'react-router-dom-v5-compat';
import { useNetworkGateway, useSiteVPNs } from '../api/hooks';
import { OneToOneRule } from '../api/types';
import apiClient from '../api/client';
import GatewayHACard from '../components/GatewayHACard';
import GatewayOneToOneCard from '../components/GatewayOneToOneCard';
import { HealthBadge } from '../health/HealthBadge';
import { resolveGatewayHealth, resolveStatusHealth } from '../health/resolve';
import { DetailsDisclosure } from '../health/DetailsDisclosure';
import { FieldValue } from '../health/FieldValue';
import { phaseColor } from './SiteVPNDetailPage';
import { formatTimestamp } from '../utils/formatters';
import VPCNetworkingShell from '../components/VPCNetworkingShell';

/**
 * Network Gateway Detail Page
 * Displays detailed information about a specific VPCNetworkGateway with tabs
 */
const NetworkGatewayDetailPage: React.FC = () => {
  const { name } = useParams<{ name: string }>();
  const location = useLocation();
  const params = new URLSearchParams(location.search);
  const namespace = params.get('namespace') || 'default';

  const { networkGateway: gw, loading, refetch } = useNetworkGateway(name || '', namespace);

  // The switch takes a few seconds; read the gateway again once it has settled.
  const switchActive = async () => {
    const resp = await apiClient.switchoverNetworkGateway(name || '', namespace);
    if (resp.error) {
      throw new Error(resp.error.message);
    }
    setTimeout(refetch, 5000);
  };
  // The pods are rebuilt after a change; read the gateway now and again once they have settled.
  const saveOneToOne = async (mappings: OneToOneRule[]) => {
    const resp = await apiClient.setNetworkGatewayOneToOne(name || '', namespace, mappings);
    if (resp.error) {
      throw new Error(resp.error.message);
    }
    refetch();
    setTimeout(refetch, 5000);
  };
  const { siteVPNs } = useSiteVPNs();
  const gatewayVPNs = (siteVPNs ?? []).filter(
    (v) => v.spec.provider === 'gateway' && v.spec.gatewayRef === name && v.metadata.namespace === namespace,
  );
  const [activeTab, setActiveTab] = useState<string | number>(0);

  return (
    <VPCNetworkingShell>
      <PageSection variant={PageSectionVariants.light}>
        <Breadcrumb>
          <BreadcrumbItem>
            <Link to="/vpc-networking/network-gateways">Network Gateways</Link>
          </BreadcrumbItem>
          <BreadcrumbItem isActive>{gw?.name || name}</BreadcrumbItem>
        </Breadcrumb>
      </PageSection>

      <PageSection>
        {loading ? (
          <Spinner size="lg" />
        ) : gw ? (
          <Tabs
            activeKey={activeTab}
            onSelect={(_event, tabIndex) => setActiveTab(tabIndex)}
            aria-label="Network gateway detail tabs"
          >
            {/* Overview Tab */}
            <Tab eventKey={0} title={<TabTitleText>Overview</TabTitleText>}>
              <div style={{ paddingTop: '16px' }}>
                <GatewayHACard gateway={gw} onSwitch={switchActive} />
                {gatewayVPNs.length > 0 && (
                  <Card style={{ marginBottom: '16px' }}>
                    <CardTitle>Site VPNs</CardTitle>
                    <CardBody>
                      <Table aria-label="Site VPNs on this gateway" variant="compact">
                        <Thead>
                          <Tr>
                            <Th>Name</Th>
                            <Th>Mode</Th>
                            <Th>Phase</Th>
                            <Th>Connections up</Th>
                          </Tr>
                        </Thead>
                        <Tbody>
                          {gatewayVPNs.map((v) => {
                            const up = v.status?.connections?.filter((c) => c.state === 'Up').length ?? 0;
                            return (
                              <Tr key={v.metadata.name}>
                                <Td>
                                  <Link to={`/vpc-networking/site-vpns/${v.metadata.name}?namespace=${v.metadata.namespace}`}>
                                    {v.metadata.name}
                                  </Link>
                                </Td>
                                <Td>{v.spec.mode}</Td>
                                <Td>
                                  <Label color={phaseColor(v.status?.phase)}>{v.status?.phase || 'Pending'}</Label>
                                </Td>
                                <Td>{`${up} of ${v.spec.connections?.length ?? 0}`}</Td>
                              </Tr>
                            );
                          })}
                        </Tbody>
                      </Table>
                    </CardBody>
                  </Card>
                )}
                <Card>
                  <CardTitle>Details</CardTitle>
                  <CardBody>
                    <DescriptionList columnModifier={{ default: '2Col' }}>
                      <DescriptionListGroup>
                        <DescriptionListTerm>Name</DescriptionListTerm>
                        <DescriptionListDescription>{gw.name}</DescriptionListDescription>
                      </DescriptionListGroup>
                      <DescriptionListGroup>
                        <DescriptionListTerm>Namespace</DescriptionListTerm>
                        <DescriptionListDescription>{gw.namespace}</DescriptionListDescription>
                      </DescriptionListGroup>
                      <DescriptionListGroup>
                        <DescriptionListTerm>Mode</DescriptionListTerm>
                        <DescriptionListDescription>
                          <Label isCompact color={gw.mode === 'Gateway' ? 'green' : 'blue'}>
                            {gw.mode || 'Router'}
                          </Label>
                        </DescriptionListDescription>
                      </DescriptionListGroup>
                      <DescriptionListGroup>
                        <DescriptionListTerm>Phase</DescriptionListTerm>
                        <DescriptionListDescription>
                          <HealthBadge status={resolveGatewayHealth(gw)} />
                        </DescriptionListDescription>
                      </DescriptionListGroup>
                      <DescriptionListGroup>
                        <DescriptionListTerm>Created</DescriptionListTerm>
                        <DescriptionListDescription>
                          {formatTimestamp(gw.creationTimestamp)}
                        </DescriptionListDescription>
                      </DescriptionListGroup>
                      {gw.dhcp && (
                        <DescriptionListGroup>
                          <DescriptionListTerm>DHCP</DescriptionListTerm>
                          <DescriptionListDescription>
                            <Label isCompact color={gw.dhcp.enabled ? 'green' : 'grey'}>
                              {gw.dhcp.enabled ? 'Enabled' : 'Disabled'}
                            </Label>
                            {gw.dhcp.enabled && gw.dhcp.leaseTime && (
                              <span style={{ marginLeft: '8px', fontSize: '0.875rem', color: '#6a6e73' }}>
                                Lease: {gw.dhcp.leaseTime}
                              </span>
                            )}
                          </DescriptionListDescription>
                        </DescriptionListGroup>
                      )}
                      {gw.dns && (
                        <DescriptionListGroup>
                          <DescriptionListTerm>DNS</DescriptionListTerm>
                          <DescriptionListDescription>
                            <Label isCompact color={gw.dns.enabled ? 'green' : 'grey'}>
                              {gw.dns.enabled ? 'Enabled' : 'Disabled'}
                            </Label>
                            {gw.dns.enabled && gw.dns.domain && (
                              <span style={{ marginLeft: '8px', fontSize: '0.875rem', color: '#6a6e73' }}>
                                Domain: {gw.dns.domain}
                              </span>
                            )}
                          </DescriptionListDescription>
                        </DescriptionListGroup>
                      )}
                      {gw.drainUntil && (
                        <DescriptionListGroup>
                          <DescriptionListTerm>Draining</DescriptionListTerm>
                          <DescriptionListDescription>
                            <Label isCompact color="orange">Until {formatTimestamp(gw.drainUntil)}</Label>
                            <span style={{ marginLeft: '8px', fontSize: '0.875rem', color: '#6a6e73' }}>
                              A DHCP or DNS service was switched off. It keeps answering for one lease time.
                            </span>
                          </DescriptionListDescription>
                        </DescriptionListGroup>
                      )}
                      {gw.metrics && (
                        <DescriptionListGroup>
                          <DescriptionListTerm>Metrics</DescriptionListTerm>
                          <DescriptionListDescription>
                            <Label isCompact color={gw.metrics.enabled ? 'green' : 'grey'}>
                              {gw.metrics.enabled ? 'Enabled' : 'Disabled'}
                            </Label>
                          </DescriptionListDescription>
                        </DescriptionListGroup>
                      )}
                    </DescriptionList>
                  </CardBody>
                </Card>
              </div>
            </Tab>

            {/* Uplink Tab — Gateway mode only */}
            {gw.mode === 'Gateway' && (
              <Tab eventKey={1} title={<TabTitleText>Uplink</TabTitleText>}>
                <div style={{ paddingTop: '16px' }}>
                  <Card>
                    <CardTitle>Uplink Details</CardTitle>
                    <CardBody>
                      {gw.uplink ? (
                        <>
                          <DescriptionList columnModifier={{ default: '2Col' }}>
                            <DescriptionListGroup>
                              <DescriptionListTerm>Uplink Network</DescriptionListTerm>
                              <DescriptionListDescription>
                                <FieldValue
                                  value={gw.uplink.network || undefined}
                                  naReason="No uplink network configured."
                                />
                              </DescriptionListDescription>
                            </DescriptionListGroup>
                            <DescriptionListGroup>
                              <DescriptionListTerm>Uplink IP</DescriptionListTerm>
                              <DescriptionListDescription>
                                <FieldValue
                                  value={gw.uplinkIP ? <code>{gw.uplinkIP}</code> : undefined}
                                  naReason="No uplink IP has been assigned yet."
                                />
                              </DescriptionListDescription>
                            </DescriptionListGroup>
                            <DescriptionListGroup>
                              <DescriptionListTerm>Floating IP</DescriptionListTerm>
                              <DescriptionListDescription>
                                <FieldValue
                                  value={gw.floatingIP ? <code>{gw.floatingIP}</code> : undefined}
                                  naReason="No floating IP has been assigned yet."
                                />
                              </DescriptionListDescription>
                            </DescriptionListGroup>
                            <DescriptionListGroup>
                              <DescriptionListTerm>PAR CIDR</DescriptionListTerm>
                              <DescriptionListDescription>
                                <FieldValue
                                  value={gw.publicAddressRangeCIDR ? <code>{gw.publicAddressRangeCIDR}</code> : undefined}
                                  naReason="No public address range has been assigned yet."
                                />
                              </DescriptionListDescription>
                            </DescriptionListGroup>
                          </DescriptionList>
                          <DetailsDisclosure title="Advanced details">
                            <DescriptionList isHorizontal>
                              <DescriptionListGroup>
                                <DescriptionListTerm>VNI ID</DescriptionListTerm>
                                <DescriptionListDescription>
                                  <FieldValue
                                    value={gw.uplinkVNIID ? <code>{gw.uplinkVNIID}</code> : undefined}
                                    naReason="No VNI has been created yet."
                                  />
                                </DescriptionListDescription>
                              </DescriptionListGroup>
                              <DescriptionListGroup>
                                <DescriptionListTerm>MAC Address</DescriptionListTerm>
                                <DescriptionListDescription>
                                  <FieldValue
                                    value={gw.uplinkMAC ? <code>{gw.uplinkMAC}</code> : undefined}
                                    naReason="No MAC address has been assigned yet."
                                  />
                                </DescriptionListDescription>
                              </DescriptionListGroup>
                              <DescriptionListGroup>
                                <DescriptionListTerm>Floating IP ID</DescriptionListTerm>
                                <DescriptionListDescription>
                                  <FieldValue
                                    value={gw.floatingIPID ? <code>{gw.floatingIPID}</code> : undefined}
                                    naReason="No floating IP has been created yet."
                                  />
                                </DescriptionListDescription>
                              </DescriptionListGroup>
                              <DescriptionListGroup>
                                <DescriptionListTerm>PAR ID</DescriptionListTerm>
                                <DescriptionListDescription>
                                  <FieldValue
                                    value={gw.publicAddressRangeID ? <code>{gw.publicAddressRangeID}</code> : undefined}
                                    naReason="No public address range has been created yet."
                                  />
                                </DescriptionListDescription>
                              </DescriptionListGroup>
                            </DescriptionList>
                          </DetailsDisclosure>
                        </>
                      ) : (
                        <Text component={TextVariants.p} style={{ color: '#6a6e73' }}>
                          No uplink configuration found.
                        </Text>
                      )}
                    </CardBody>
                  </Card>

                  {gw.vpcRouteIDs && gw.vpcRouteIDs.length > 0 && (
                    <Card style={{ marginTop: '16px' }}>
                      <CardTitle>VPC Routes ({gw.vpcRouteIDs.length})</CardTitle>
                      <CardBody>
                        <Table aria-label="VPC route IDs" variant="compact" borders>
                          <Thead>
                            <Tr>
                              <Th>#</Th>
                              <Th>Route ID</Th>
                            </Tr>
                          </Thead>
                          <Tbody>
                            {gw.vpcRouteIDs.map((id, idx) => (
                              <Tr key={id}>
                                <Td>{idx + 1}</Td>
                                <Td><code>{id}</code></Td>
                              </Tr>
                            ))}
                          </Tbody>
                        </Table>
                      </CardBody>
                    </Card>
                  )}
                  <GatewayOneToOneCard gateway={gw} onSave={saveOneToOne} />
                </div>
              </Tab>
            )}

            {/* Networks Tab */}
            <Tab eventKey={2} title={<TabTitleText>Networks</TabTitleText>}>
              <div style={{ paddingTop: '16px' }}>
                {(!gw.networks || gw.networks.length === 0) ? (
                  <Card>
                    <CardBody>
                      <EmptyState>
                        <EmptyStateHeader
                          titleText="No networks attached"
                          icon={<EmptyStateIcon icon={CubesIcon} />}
                        />
                        <EmptyStateBody>
                          No networks are attached to this gateway.
                        </EmptyStateBody>
                      </EmptyState>
                    </CardBody>
                  </Card>
                ) : (
                  <Grid hasGutter>
                    {gw.networks.map((net, idx) => {
                      const statusEntry = gw.networkStatuses?.find((s) => s.name === net.name);
                      return (
                        <GridItem key={idx} span={4}>
                          <Card isCompact>
                            <CardTitle>
                              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                                <span>{net.name}</span>
                                {statusEntry && (
                                  <Label
                                    isCompact
                                    color={statusEntry.connected ? 'green' : 'red'}
                                  >
                                    {statusEntry.connected ? 'Connected' : 'Disconnected'}
                                  </Label>
                                )}
                              </div>
                            </CardTitle>
                            <CardBody>
                              <DescriptionList isCompact>
                                <DescriptionListGroup>
                                  <DescriptionListTerm>Kind</DescriptionListTerm>
                                  <DescriptionListDescription>
                                    <Label isCompact color="grey">{net.kind}</Label>
                                  </DescriptionListDescription>
                                </DescriptionListGroup>
                                <DescriptionListGroup>
                                  <DescriptionListTerm>Address</DescriptionListTerm>
                                  <DescriptionListDescription><code>{net.address}</code></DescriptionListDescription>
                                </DescriptionListGroup>
                                {net.namespace && (
                                  <DescriptionListGroup>
                                    <DescriptionListTerm>Namespace</DescriptionListTerm>
                                    <DescriptionListDescription>{net.namespace}</DescriptionListDescription>
                                  </DescriptionListGroup>
                                )}
                                {statusEntry && (
                                  <DescriptionListGroup>
                                    <DescriptionListTerm>Assigned Address</DescriptionListTerm>
                                    <DescriptionListDescription>
                                      <code>{statusEntry.address}</code>
                                    </DescriptionListDescription>
                                  </DescriptionListGroup>
                                )}
                                {statusEntry?.dnsmasq && (
                                  <DescriptionListGroup>
                                    <DescriptionListTerm>DHCP/DNS server</DescriptionListTerm>
                                    <DescriptionListDescription>
                                      <Label isCompact color={statusEntry.dnsmasq.running ? 'green' : 'orange'}>
                                        {statusEntry.dnsmasq.running ? 'Running' : 'Down'}
                                      </Label>
                                      {statusEntry.dnsmasq.dns && (
                                        <Label isCompact color="blue" style={{ marginLeft: '4px' }}>DNS</Label>
                                      )}
                                      <span style={{ marginLeft: '8px', fontSize: '0.75rem', color: '#6a6e73' }}>
                                        Restarts (5 min): {statusEntry.dnsmasq.restarts ?? 0} · Leases: {statusEntry.dnsmasq.leases ?? 0}
                                      </span>
                                    </DescriptionListDescription>
                                  </DescriptionListGroup>
                                )}
                                {gw.dhcp?.enabled && (
                                  <DescriptionListGroup>
                                    <DescriptionListTerm>DHCP</DescriptionListTerm>
                                    <DescriptionListDescription>
                                      <Label isCompact color="green">Enabled</Label>
                                      {gw.dhcp.leaseTime && (
                                        <span style={{ marginLeft: '8px', fontSize: '0.75rem', color: '#6a6e73' }}>
                                          {gw.dhcp.leaseTime}
                                        </span>
                                      )}
                                    </DescriptionListDescription>
                                  </DescriptionListGroup>
                                )}
                              </DescriptionList>
                            </CardBody>
                          </Card>
                        </GridItem>
                      );
                    })}
                  </Grid>
                )}
              </div>
            </Tab>

            {/* Pod Tab */}
            <Tab eventKey={3} title={<TabTitleText>Pod</TabTitleText>}>
              <div style={{ paddingTop: '16px' }}>
                <Card>
                  <CardTitle>Pod Status</CardTitle>
                  <CardBody>
                    {gw.podName ? (
                      <DescriptionList columnModifier={{ default: '2Col' }}>
                        <DescriptionListGroup>
                          <DescriptionListTerm>Pod Name</DescriptionListTerm>
                          <DescriptionListDescription>
                            <Link
                              to={`/k8s/ns/${gw.namespace}/pods/${gw.podName}`}
                              target="_blank"
                              rel="noopener noreferrer"
                            >
                              {gw.podName}
                            </Link>
                          </DescriptionListDescription>
                        </DescriptionListGroup>
                        <DescriptionListGroup>
                          <DescriptionListTerm>Namespace</DescriptionListTerm>
                          <DescriptionListDescription>{gw.namespace}</DescriptionListDescription>
                        </DescriptionListGroup>
                        <DescriptionListGroup>
                          <DescriptionListTerm>Pod IP</DescriptionListTerm>
                          <DescriptionListDescription>
                            <FieldValue
                              value={gw.podIP ? <code>{gw.podIP}</code> : undefined}
                              naReason="No pod IP assigned yet."
                            />
                          </DescriptionListDescription>
                        </DescriptionListGroup>
                        <DescriptionListGroup>
                          <DescriptionListTerm>Ready</DescriptionListTerm>
                          <DescriptionListDescription>
                            <HealthBadge status={resolveStatusHealth(gw.podReady ? 'ready' : 'pending')} />
                          </DescriptionListDescription>
                        </DescriptionListGroup>
                      </DescriptionList>
                    ) : (
                      <EmptyState>
                        <EmptyStateHeader
                          titleText="No pod assigned"
                          icon={<EmptyStateIcon icon={CubesIcon} />}
                        />
                        <EmptyStateBody>
                          No pod is currently running for this network gateway.
                        </EmptyStateBody>
                      </EmptyState>
                    )}
                  </CardBody>
                </Card>
              </div>
            </Tab>
          </Tabs>
        ) : (
          <Card>
            <CardBody>Network gateway not found</CardBody>
          </Card>
        )}
      </PageSection>
    </VPCNetworkingShell>
  );
};

NetworkGatewayDetailPage.displayName = 'NetworkGatewayDetailPage';

export default NetworkGatewayDetailPage;
