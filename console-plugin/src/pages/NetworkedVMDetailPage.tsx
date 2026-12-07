import React, { useState, useEffect } from 'react';
import { useParams, useNavigate, useSearchParams } from 'react-router-dom-v5-compat';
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
  Alert,
  Button,
  Modal,
  ModalVariant,
  Flex,
  FlexItem,
} from '@patternfly/react-core';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { Link } from 'react-router-dom-v5-compat';
import { useVPCVM, useNetworkDefinitions } from '../api/hooks';
import { apiClient } from '../api/client';
import { formatTimestamp } from '../utils/formatters';
import VMFirewallCard from '../components/VMFirewallCard';
import VMTrafficSection from '../flows/VMTrafficSection';
import VMCaptureSection from '../capture/VMCaptureSection';
import VPCNetworkingShell from '../components/VPCNetworkingShell';
import { HealthBadge } from '../health/HealthBadge';
import { InfoTip } from '../health/InfoTip';
import { FieldValue } from '../health/FieldValue';
import { resolveVMHealth, resolveVMNetworkAttachment, topologyForVMNetwork } from '../health/resolve';

// vpcVMReadyMessage returns the Ready condition's message (the operator writes
// the failure reason there), or '' when absent.
export function vpcVMFailureMessage(conditions?: Array<{ type?: string; message?: string }>): string {
  return conditions?.find((c) => c.type === 'Ready')?.message || '';
}

// shouldRedirectToVM decides whether to jump from the NetworkedVM detail page to
// the generated KubeVirt VM: only when the create flow asked for it (redirectOnReady),
// provisioning succeeded (phase Ready), and the VM name is known.
export function shouldRedirectToVM(redirectOnReady: boolean, phase?: string, vmName?: string): boolean {
  return redirectOnReady && phase === 'Ready' && !!vmName;
}

const NetworkedVMDetailPage: React.FC = () => {
  const { namespace, name } = useParams<{ namespace: string; name: string }>();
  const navigate = useNavigate();
  const [searchParams] = useSearchParams();
  const { vpcVM, loading, error } = useVPCVM(namespace || '', name || '');

  const { networks } = useNetworkDefinitions();
  const topologyByName = React.useMemo(
    () => new Map((networks || []).map((n) => [n.name, n.topology])),
    [networks],
  );

  const [deleteOpen, setDeleteOpen] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [actionError, setActionError] = useState<string | null>(null);

  const phase = vpcVM?.status?.phase;
  const vmName = vpcVM?.status?.virtualMachineName;

  // When arriving fresh from the create form, jump to the KubeVirt VM once the
  // operator has created it (phase Ready). Failures stay here with the reason.
  // Carried in the URL (not ephemeral router state) so it survives a browser
  // refresh while the VM is still provisioning.
  const redirectOnReady = searchParams.get('redirectOnReady') === '1';
  useEffect(() => {
    if (shouldRedirectToVM(redirectOnReady, phase, vmName)) {
      navigate(`/k8s/ns/${namespace}/kubevirt.io~v1~VirtualMachine/${vmName}`, { replace: true });
    }
  }, [redirectOnReady, phase, vmName, namespace, navigate]);

  const handleDelete = async () => {
    setDeleting(true);
    setActionError(null);
    const resp = await apiClient.deleteVPCVM(namespace || '', name || '');
    setDeleting(false);
    if (resp.error) {
      setActionError(resp.error.message);
      setDeleteOpen(false);
    } else {
      navigate('/vpc-networking/networked-vms');
    }
  };

  return (
    <VPCNetworkingShell>
      <PageSection variant={PageSectionVariants.light}>
        <Breadcrumb>
          <BreadcrumbItem>
            <Link to="/vpc-networking/networked-vms">Networked VMs</Link>
          </BreadcrumbItem>
          <BreadcrumbItem isActive>{vpcVM?.metadata.name || name}</BreadcrumbItem>
        </Breadcrumb>
      </PageSection>

      <PageSection>
        {error && (
          <Alert variant="danger" title="Error loading Networked VM" style={{ marginBottom: '16px' }}>
            {error.message}
          </Alert>
        )}
        {loading ? (
          <Spinner size="lg" />
        ) : vpcVM ? (
          <>
            {actionError && (
              <Alert variant="danger" title="Action failed" isInline style={{ marginBottom: '16px' }}>
                {actionError}
              </Alert>
            )}
            <Flex style={{ marginBottom: '16px' }}>
              <FlexItem>
                <Button
                  variant="secondary"
                  onClick={() =>
                    navigate('/vpc-networking/networked-vms/~new', { state: { prefill: vpcVM } })
                  }
                >
                  Recreate
                </Button>
              </FlexItem>
              <FlexItem>
                <Button variant="danger" onClick={() => setDeleteOpen(true)}>
                  Delete
                </Button>
              </FlexItem>
            </Flex>
            {phase === 'Failed' && vpcVMFailureMessage(vpcVM.status?.conditions) && (
              <Alert variant="danger" title="This VM failed to provision" isInline style={{ marginBottom: '16px' }}>
                {vpcVMFailureMessage(vpcVM.status?.conditions)}
              </Alert>
            )}
            <Card style={{ marginBottom: '16px' }}>
              <CardTitle>Details</CardTitle>
              <CardBody>
                <DescriptionList columnModifier={{ default: '2Col' }}>
                  <DescriptionListGroup>
                    <DescriptionListTerm>Name</DescriptionListTerm>
                    <DescriptionListDescription>{vpcVM.metadata.name}</DescriptionListDescription>
                  </DescriptionListGroup>
                  <DescriptionListGroup>
                    <DescriptionListTerm>Namespace</DescriptionListTerm>
                    <DescriptionListDescription>{vpcVM.metadata.namespace}</DescriptionListDescription>
                  </DescriptionListGroup>
                  <DescriptionListGroup>
                    <DescriptionListTerm>Phase</DescriptionListTerm>
                    <DescriptionListDescription>
                      <HealthBadge status={resolveVMHealth(vpcVM)} />
                    </DescriptionListDescription>
                  </DescriptionListGroup>
                  <DescriptionListGroup>
                    <DescriptionListTerm>Created</DescriptionListTerm>
                    <DescriptionListDescription>
                      {formatTimestamp(vpcVM.metadata.creationTimestamp)}
                    </DescriptionListDescription>
                  </DescriptionListGroup>
                  {vpcVM.status?.virtualMachineName && (
                    <DescriptionListGroup>
                      <DescriptionListTerm>Virtual Machine</DescriptionListTerm>
                      <DescriptionListDescription>
                        <Link
                          to={`/k8s/ns/${vpcVM.metadata.namespace}/kubevirt.io~v1~VirtualMachine/${vpcVM.status.virtualMachineName}/console`}
                          target="_blank"
                          rel="noopener noreferrer"
                        >
                          {vpcVM.status.virtualMachineName}
                        </Link>
                      </DescriptionListDescription>
                    </DescriptionListGroup>
                  )}
                </DescriptionList>
              </CardBody>
            </Card>

            <Card>
              <CardTitle>Networks ({vpcVM.status?.networks?.length ?? 0})</CardTitle>
              <CardBody>
                {vpcVM.status?.networks && vpcVM.status.networks.length > 0 ? (
                  <Table aria-label="Networks table" variant="compact" borders>
                    <Thead>
                      <Tr>
                        <Th>Network</Th>
                        <Th>IP</Th>
                        <Th>MAC</Th>
                        <Th><InfoTip term="attached" /></Th>
                        <Th><InfoTip term="floatingIp" /></Th>
                      </Tr>
                    </Thead>
                    <Tbody>
                      {vpcVM.status.networks.map((net, idx) => (
                        <Tr key={idx}>
                          <Td>{net.name}</Td>
                          <Td>
                            <FieldValue
                              value={net.ip ? <code>{net.ip}</code> : undefined}
                              naReason="No IP assigned yet."
                            />
                          </Td>
                          <Td>
                            <FieldValue
                              value={net.mac ? <code>{net.mac}</code> : undefined}
                              naReason="No MAC assigned yet."
                            />
                          </Td>
                          <Td>
                            <HealthBadge
                              status={resolveVMNetworkAttachment(
                                net,
                                topologyForVMNetwork(net.name, vpcVM.spec?.networks, topologyByName),
                              )}
                            />
                          </Td>
                          <Td>
                            <FieldValue
                              value={net.fipAddress ? <code>{net.fipAddress}</code> : undefined}
                              naReason="No floating IP assigned to this interface."
                            />
                          </Td>
                        </Tr>
                      ))}
                    </Tbody>
                  </Table>
                ) : (
                  <span style={{ color: '#6a6e73' }}>No network assignments yet.</span>
                )}
              </CardBody>
            </Card>

            <VMFirewallCard namespace={vpcVM.metadata.namespace || namespace || ''} vm={vpcVM.metadata.name} />

            <VMTrafficSection namespace={vpcVM.metadata.namespace || namespace || ''} name={vpcVM.metadata.name} />

            <VMCaptureSection namespace={vpcVM.metadata.namespace || namespace || ''} vm={vpcVM.metadata.name} />
          </>
        ) : (
          <Card>
            <CardBody>Networked VM not found</CardBody>
          </Card>
        )}
      </PageSection>

      <Modal
        variant={ModalVariant.small}
        title="Delete Networked VM"
        isOpen={deleteOpen}
        onClose={() => setDeleteOpen(false)}
        actions={[
          <Button key="confirm" variant="danger" onClick={handleDelete} isLoading={deleting} isDisabled={deleting}>
            Delete
          </Button>,
          <Button key="cancel" variant="link" onClick={() => setDeleteOpen(false)} isDisabled={deleting}>
            Cancel
          </Button>,
        ]}
      >
        Delete <strong>{name}</strong> in namespace <strong>{namespace}</strong>? This removes the
        VPCVirtualMachine and its generated VM. This cannot be undone.
      </Modal>
    </VPCNetworkingShell>
  );
};

NetworkedVMDetailPage.displayName = 'NetworkedVMDetailPage';

export default NetworkedVMDetailPage;
