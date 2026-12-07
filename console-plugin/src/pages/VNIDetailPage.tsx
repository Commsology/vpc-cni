import React from 'react';
import { useParams } from 'react-router-dom-v5-compat';
import {
  PageSection,
  PageSectionVariants,
  Card,
  CardBody,
  Breadcrumb,
  BreadcrumbItem,
  Spinner,
  Alert,
  DescriptionList,
  DescriptionListGroup,
  DescriptionListTerm,
  DescriptionListDescription,
} from '@patternfly/react-core';
import { Link } from 'react-router-dom-v5-compat';
import { useVNI } from '../api/hooks';
import { HealthBadge } from '../health/HealthBadge';
import { resolveStatusHealth } from '../health/resolve';
import { formatTimestamp } from '../utils/formatters';
import VPCNetworkingShell from '../components/VPCNetworkingShell';

/** Virtual Network Interface Detail Page */
const VNIDetailPage: React.FC = () => {
  const { id } = useParams<{ id: string }>();
  const { vni, loading } = useVNI(id || '');

  return (
    <VPCNetworkingShell>
      <PageSection variant={PageSectionVariants.light}>
        <Breadcrumb>
          <BreadcrumbItem><Link to="/vpc-networking/vnis">VNIs</Link></BreadcrumbItem>
          <BreadcrumbItem isActive>{vni?.name || id}</BreadcrumbItem>
        </Breadcrumb>
      </PageSection>

      <PageSection>
        {loading ? (
          <Spinner size="lg" />
        ) : vni ? (
          <>
          <Alert variant="info" isInline title="VNIs are created automatically" style={{ marginBottom: '16px' }}>
            When a VPCVirtualMachine is created, the operator provisions a VNI on the appropriate
            VPC subnet, assigns a MAC address and reserved IP, and injects them into the VM spec.
            VNIs are deleted when the VM is removed.
          </Alert>
          <Card>
            <CardBody>
              <DescriptionList>
                <DescriptionListGroup>
                  <DescriptionListTerm>ID</DescriptionListTerm>
                  <DescriptionListDescription>{vni.id}</DescriptionListDescription>
                </DescriptionListGroup>
                <DescriptionListGroup>
                  <DescriptionListTerm>Name</DescriptionListTerm>
                  <DescriptionListDescription>{vni.name || '-'}</DescriptionListDescription>
                </DescriptionListGroup>
                <DescriptionListGroup>
                  <DescriptionListTerm>Primary IP</DescriptionListTerm>
                  <DescriptionListDescription>
                    {vni.primaryIp?.address || 'Not assigned'}
                  </DescriptionListDescription>
                </DescriptionListGroup>
                <DescriptionListGroup>
                  <DescriptionListTerm>Allow IP Spoofing</DescriptionListTerm>
                  <DescriptionListDescription>
                    {vni.allowIpSpoofing ? 'Yes' : 'No'}
                  </DescriptionListDescription>
                </DescriptionListGroup>
                <DescriptionListGroup>
                  <DescriptionListTerm>Infrastructure NAT</DescriptionListTerm>
                  <DescriptionListDescription>
                    {vni.enableInfrastructureNat ? 'Yes' : 'No'}
                  </DescriptionListDescription>
                </DescriptionListGroup>
                <DescriptionListGroup>
                  <DescriptionListTerm>Subnet</DescriptionListTerm>
                  <DescriptionListDescription>
                    {vni.subnet?.name || vni.subnet?.id || 'None'}
                  </DescriptionListDescription>
                </DescriptionListGroup>
                <DescriptionListGroup>
                  <DescriptionListTerm>Status</DescriptionListTerm>
                  <DescriptionListDescription>
                    <HealthBadge status={resolveStatusHealth(vni.status)} />
                  </DescriptionListDescription>
                </DescriptionListGroup>
                <DescriptionListGroup>
                  <DescriptionListTerm>Created</DescriptionListTerm>
                  <DescriptionListDescription>
                    {formatTimestamp(vni.createdAt)}
                  </DescriptionListDescription>
                </DescriptionListGroup>
              </DescriptionList>
            </CardBody>
          </Card>
          </>
        ) : (
          <Card>
            <CardBody>VNI not found</CardBody>
          </Card>
        )}
      </PageSection>
    </VPCNetworkingShell>
  );
};

export default VNIDetailPage;
