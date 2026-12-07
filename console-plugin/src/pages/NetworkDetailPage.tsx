import React from 'react';
import {
  PageSection,
  PageSectionVariants,
  Card,
  CardBody,
  CardTitle,
  Breadcrumb,
  BreadcrumbItem,
  Spinner,
  Label,
  Icon,
  DescriptionList,
  DescriptionListGroup,
  DescriptionListTerm,
  DescriptionListDescription,
  Button,
} from '@patternfly/react-core';
import { CheckCircleIcon, ExclamationCircleIcon } from '@patternfly/react-icons';
import { useParams, useSearchParams } from 'react-router-dom-v5-compat';
import { useNetworkDefinition } from '../api/hooks';
import IPModeInfoAlert from '../components/IPModeInfoAlert';
import VPCNetworkingShell from '../components/VPCNetworkingShell';
import { HealthBadge } from '../health/HealthBadge';
import { resolveNetworkHealth } from '../health/resolve';
import { DetailsDisclosure } from '../health/DetailsDisclosure';
import { InfoTip } from '../health/InfoTip';
import { FieldValue } from '../health/FieldValue';

const componentLabels: Record<string, string> = {
  subnet: 'VPC Subnet',
  vlanAttachments: 'VLAN Attachments',
  gateway: 'Gateway',
  router: 'Router',
  l2bridge: 'L2 Bridge',
  vpnGateway: 'VPN Gateway',
};

const ipModeLabels: Record<string, string> = {
  static_reserved: 'Static Reserved IP',
  dhcp: 'DHCP',
  none: 'Manual',
};

const NetworkDetailPage: React.FC = () => {
  const { name } = useParams<{ name: string }>();
  const [searchParams] = useSearchParams();
  const kind = searchParams.get('kind') || 'ClusterUserDefinedNetwork';
  const ns = searchParams.get('ns') || undefined;

  const { network, loading } = useNetworkDefinition(name || '', kind, ns);

  return (
    <VPCNetworkingShell>
      <PageSection variant={PageSectionVariants.light}>
        <Breadcrumb>
          <BreadcrumbItem href="/vpc-networking/networks">Networks</BreadcrumbItem>
          <BreadcrumbItem isActive>{name}</BreadcrumbItem>
        </Breadcrumb>
      </PageSection>

      <PageSection>
        {loading ? (
          <Spinner size="lg" />
        ) : network ? (
          <>
            {/* Overview Section */}
            <Card style={{ marginBottom: '16px' }}>
              <CardTitle>Overview</CardTitle>
              <CardBody>
                <DescriptionList isHorizontal>
                  <DescriptionListGroup>
                    <DescriptionListTerm>Name</DescriptionListTerm>
                    <DescriptionListDescription>{network.name}</DescriptionListDescription>
                  </DescriptionListGroup>
                  <DescriptionListGroup>
                    <DescriptionListTerm>Kind</DescriptionListTerm>
                    <DescriptionListDescription>
                      {network.kind === 'ClusterUserDefinedNetwork' ? (
                        <Label color="purple">ClusterUserDefinedNetwork</Label>
                      ) : (
                        <Label color="cyan">UserDefinedNetwork</Label>
                      )}
                    </DescriptionListDescription>
                  </DescriptionListGroup>
                  <DescriptionListGroup>
                    <DescriptionListTerm>Topology</DescriptionListTerm>
                    <DescriptionListDescription>
                      {network.topology === 'LocalNet' ? (
                        <Label color="blue">LocalNet</Label>
                      ) : (
                        <Label color="green">Layer2</Label>
                      )}
                    </DescriptionListDescription>
                  </DescriptionListGroup>
                  <DescriptionListGroup>
                    <DescriptionListTerm>Role</DescriptionListTerm>
                    <DescriptionListDescription>{network.role || 'Secondary'}</DescriptionListDescription>
                  </DescriptionListGroup>
                  {network.namespace && (
                    <DescriptionListGroup>
                      <DescriptionListTerm>Namespace</DescriptionListTerm>
                      <DescriptionListDescription>{network.namespace}</DescriptionListDescription>
                    </DescriptionListGroup>
                  )}
                  <DescriptionListGroup>
                    <DescriptionListTerm>Status</DescriptionListTerm>
                    <DescriptionListDescription>
                      <HealthBadge status={resolveNetworkHealth(network)} />
                    </DescriptionListDescription>
                  </DescriptionListGroup>
                </DescriptionList>
              </CardBody>
            </Card>

            {/* IP Assignment Section */}
            {network.ip_mode && (
              <Card style={{ marginBottom: '16px' }}>
                <CardTitle>IP Assignment</CardTitle>
                <CardBody>
                  <DescriptionList isHorizontal>
                    <DescriptionListGroup>
                      <DescriptionListTerm>Mode</DescriptionListTerm>
                      <DescriptionListDescription>
                        {ipModeLabels[network.ip_mode] || network.ip_mode}
                      </DescriptionListDescription>
                    </DescriptionListGroup>
                  </DescriptionList>
                  <div style={{ marginTop: '16px' }}>
                    <IPModeInfoAlert mode={network.ip_mode} />
                  </div>
                </CardBody>
              </Card>
            )}

            {/* Network Readiness Section (LocalNet only) */}
            {network.topology === 'LocalNet' && network.readiness && (
              <Card style={{ marginBottom: '16px' }}>
                <CardTitle>Network Readiness</CardTitle>
                <CardBody>
                  <DescriptionList isHorizontal>
                    {network.readiness.components.map((comp) => (
                      <DescriptionListGroup key={comp.type}>
                        <DescriptionListTerm>
                          <Icon status={comp.ready ? 'success' : 'danger'} isInline>
                            {comp.ready ? <CheckCircleIcon /> : <ExclamationCircleIcon />}
                          </Icon>{' '}
                          {componentLabels[comp.type] || comp.type}
                        </DescriptionListTerm>
                        <DescriptionListDescription>
                          {comp.actual}/{comp.expected} synced
                          {comp.message ? ` — ${comp.message}` : ''}
                        </DescriptionListDescription>
                      </DescriptionListGroup>
                    ))}
                  </DescriptionList>
                </CardBody>
              </Card>
            )}

            {/* VPC Resources Section (LocalNet only) */}
            {network.topology === 'LocalNet' && (
              <Card>
                <CardTitle>VPC Resources</CardTitle>
                <CardBody>
                  <DescriptionList isHorizontal>
                    {network.subnet_id && (
                      <DescriptionListGroup>
                        <DescriptionListTerm>VPC Subnet</DescriptionListTerm>
                        <DescriptionListDescription>
                          <Button
                            variant="link"
                            isInline
                            component="a"
                            href={`/vpc-networking/subnets/${network.subnet_id}`}
                          >
                            {network.subnet_name || network.subnet_id}
                          </Button>
                        </DescriptionListDescription>
                      </DescriptionListGroup>
                    )}
                    {network.zone && (
                      <DescriptionListGroup>
                        <DescriptionListTerm>Zone</DescriptionListTerm>
                        <DescriptionListDescription>{network.zone}</DescriptionListDescription>
                      </DescriptionListGroup>
                    )}
                    <DescriptionListGroup>
                      <DescriptionListTerm><InfoTip term="cidr" /></DescriptionListTerm>
                      <DescriptionListDescription>
                        <FieldValue value={network.cidr} naReason="No CIDR has been assigned yet." />
                      </DescriptionListDescription>
                    </DescriptionListGroup>
                  </DescriptionList>
                  <DetailsDisclosure title="Advanced details">
                    <DescriptionList isHorizontal>
                      <DescriptionListGroup>
                        <DescriptionListTerm>Subnet ID</DescriptionListTerm>
                        <DescriptionListDescription>
                          <FieldValue value={network.subnet_id} naReason="No subnet has been created yet." />
                        </DescriptionListDescription>
                      </DescriptionListGroup>
                      <DescriptionListGroup>
                        <DescriptionListTerm>VPC</DescriptionListTerm>
                        <DescriptionListDescription>
                          <FieldValue value={network.vpc_id} naReason="No VPC is associated with this network." />
                        </DescriptionListDescription>
                      </DescriptionListGroup>
                      <DescriptionListGroup>
                        <DescriptionListTerm>VLAN ID</DescriptionListTerm>
                        <DescriptionListDescription>
                          <FieldValue value={network.vlan_id} naReason="No VLAN has been assigned yet." />
                        </DescriptionListDescription>
                      </DescriptionListGroup>
                      <DescriptionListGroup>
                        <DescriptionListTerm>VLAN Attachments</DescriptionListTerm>
                        <DescriptionListDescription>
                          <FieldValue value={network.vlan_attachments} naReason="No VLAN attachments have been created yet." />
                        </DescriptionListDescription>
                      </DescriptionListGroup>
                    </DescriptionList>
                  </DetailsDisclosure>
                </CardBody>
              </Card>
            )}
          </>
        ) : (
          <Card>
            <CardBody>Network not found</CardBody>
          </Card>
        )}
      </PageSection>
    </VPCNetworkingShell>
  );
};

NetworkDetailPage.displayName = 'NetworkDetailPage';
export default NetworkDetailPage;
