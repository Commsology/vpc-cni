import React, { useState } from 'react';
import { useParams, useLocation, Link } from 'react-router-dom-v5-compat';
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
} from '@patternfly/react-core';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { useSiteVPN } from '../api/hooks';
import { apiClient } from '../api/client';
import VPCNetworkingShell from '../components/VPCNetworkingShell';
import { formatTimestamp } from '../utils/formatters';

type LabelColor = 'green' | 'gold' | 'red' | 'blue' | 'grey';

export function phaseColor(phase?: string): LabelColor {
  switch (phase) {
    case 'Ready':
      return 'green';
    case 'Degraded':
      return 'gold';
    case 'Failed':
      return 'red';
    default:
      return 'blue';
  }
}

export function gatewayPath(gateway: string, namespace: string): string {
  return `/vpc-networking/network-gateways/${gateway}?namespace=${namespace}`;
}

// Conditions that mean a gateway VPN will not carry traffic until someone acts.
const WARNING_CONDITIONS = ['KernelModulesMissing', 'PeerPortsClosed', 'NoVPCRoute'];

function stateColor(state?: string): LabelColor {
  switch (state) {
    case 'Up':
      return 'green';
    case 'Down':
      return 'red';
    case 'Disabled':
      return 'grey';
    default:
      return 'blue';
  }
}

const SiteVPNDetailPage: React.FC = () => {
  const { name = '' } = useParams<{ name: string }>();
  const location = useLocation();
  const namespace = new URLSearchParams(location.search).get('namespace') || 'default';
  const { siteVPN: vpn, loading, error, refetch } = useSiteVPN(name, namespace);

  const [target, setTarget] = useState<{ connection: string; enable: boolean } | null>(null);
  const [busy, setBusy] = useState(false);
  const [switchError, setSwitchError] = useState('');

  const confirm = async () => {
    if (!target) return;
    setBusy(true);
    setSwitchError('');
    const resp = await apiClient.setSiteVPNConnectionEnabled(namespace, name, target.connection, target.enable);
    setBusy(false);
    if (resp.error) {
      setSwitchError(resp.error.message);
      return;
    }
    setTarget(null);
    // The operator acts a few seconds after the change is saved; read again once it has.
    refetch();
    setTimeout(refetch, 5000);
  };

  if (loading && !vpn) {
    return (
      <VPCNetworkingShell>
        <PageSection>
          <Spinner size="xl" />
        </PageSection>
      </VPCNetworkingShell>
    );
  }
  if (error || !vpn) {
    return (
      <VPCNetworkingShell>
        <PageSection>
          <Alert variant="danger" isInline title="Could not load this site VPN">
            {error?.message || 'Site VPN not found.'}
          </Alert>
        </PageSection>
      </VPCNetworkingShell>
    );
  }

  const stateOf = (conn: string) => vpn.status?.connections?.find((c) => c.name === conn);
  const verb = target?.enable ? 'Enable' : 'Disable';

  const isGateway = vpn.spec.provider === 'gateway';
  const conditions = vpn.status?.conditions ?? [];
  const warnings = conditions.filter((c) => WARNING_CONDITIONS.includes(c.type) && c.status === 'True');
  const unknowns = conditions.filter((c) => c.status === 'Unknown');

  const phase = vpn.status?.phase;
  const message = vpn.status?.message;

  return (
    <VPCNetworkingShell>
      <PageSection variant={PageSectionVariants.light}>
        <Breadcrumb>
          <BreadcrumbItem>
            <Link to="/vpc-networking/site-vpns">Site VPNs</Link>
          </BreadcrumbItem>
          <BreadcrumbItem isActive>{vpn.metadata.name}</BreadcrumbItem>
        </Breadcrumb>
      </PageSection>
      <PageSection>
        {phase === 'Failed' && (
          <Alert variant="danger" isInline title="This site VPN failed" style={{ marginBottom: '16px' }}>
            {message}
          </Alert>
        )}
        {phase === 'Degraded' && message && (
          <Alert variant="warning" isInline title="This site VPN is degraded" style={{ marginBottom: '16px' }}>
            {message}
          </Alert>
        )}
        {isGateway &&
          warnings.map((c) => (
            <Alert key={c.type} variant="warning" isInline title={c.type} style={{ marginBottom: '16px' }}>
              {c.message}
            </Alert>
          ))}
        {isGateway &&
          unknowns.map((c) => (
            <Alert key={c.type} variant="info" isInline title={`${c.type} is not known`} style={{ marginBottom: '16px' }}>
              {c.message}
            </Alert>
          ))}
        {phase === 'Provisioning' && message && (
          <Alert variant="info" isInline title="This site VPN is being built" style={{ marginBottom: '16px' }}>
            {message}
          </Alert>
        )}

        <Card style={{ marginBottom: '16px' }}>
          <CardTitle>
            {vpn.metadata.name} <Label color={phaseColor(vpn.status?.phase)}>{vpn.status?.phase || 'Pending'}</Label>
          </CardTitle>
          <CardBody>
            <DescriptionList isHorizontal>
              <DescriptionListGroup>
                <DescriptionListTerm>Namespace</DescriptionListTerm>
                <DescriptionListDescription>{vpn.metadata.namespace}</DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>Mode</DescriptionListTerm>
                <DescriptionListDescription>{vpn.spec.mode}</DescriptionListDescription>
              </DescriptionListGroup>
              {isGateway ? (
                <>
                  <DescriptionListGroup>
                    <DescriptionListTerm>Provider</DescriptionListTerm>
                    <DescriptionListDescription>Gateway</DescriptionListDescription>
                  </DescriptionListGroup>
                  <DescriptionListGroup>
                    <DescriptionListTerm>Gateway</DescriptionListTerm>
                    <DescriptionListDescription>
                      {vpn.spec.gatewayRef ? (
                        <Link to={gatewayPath(vpn.spec.gatewayRef, vpn.metadata.namespace)}>{vpn.spec.gatewayRef}</Link>
                      ) : (
                        '-'
                      )}
                    </DescriptionListDescription>
                  </DescriptionListGroup>
                  <DescriptionListGroup>
                    <DescriptionListTerm>Active member</DescriptionListTerm>
                    <DescriptionListDescription>{vpn.status?.activeMember ?? '-'}</DescriptionListDescription>
                  </DescriptionListGroup>
                </>
              ) : (
                <DescriptionListGroup>
                  <DescriptionListTerm>Zone</DescriptionListTerm>
                  <DescriptionListDescription>{vpn.status?.zone || '-'}</DescriptionListDescription>
                </DescriptionListGroup>
              )}
              <DescriptionListGroup>
                <DescriptionListTerm>Public IPs (give these to the peer)</DescriptionListTerm>
                <DescriptionListDescription>
                  {vpn.status?.publicIPs?.length ? vpn.status.publicIPs.map((ip) => <div key={ip}>{ip}</div>) : '-'}
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>Local networks</DescriptionListTerm>
                <DescriptionListDescription>{vpn.spec.localNetworks?.join(', ') || '-'}</DescriptionListDescription>
              </DescriptionListGroup>
            </DescriptionList>
          </CardBody>
        </Card>

        <Card>
          <CardTitle>Connections</CardTitle>
          <CardBody>
            <Table aria-label="Connections table" variant="compact">
              <Thead>
                <Tr>
                  <Th>Name</Th>
                  <Th>Peer</Th>
                  <Th>Peer networks</Th>
                  <Th>Key Secret</Th>
                  {isGateway && <Th>Login</Th>}
                  {isGateway && <Th>Translation</Th>}
                  <Th>State</Th>
                  {isGateway && <Th>Last error</Th>}
                  <Th>Since</Th>
                  <Th screenReaderText="Actions" />
                </Tr>
              </Thead>
              <Tbody>
                {vpn.spec.connections.map((c) => {
                  const st = stateOf(c.name);
                  const enabled = c.enabled !== false;
                  return (
                    <Tr key={c.name}>
                      <Td id={`connection-${c.name}`}>{c.name}</Td>
                      <Td>{c.peerAddress}</Td>
                      <Td>{c.peerNetworks?.join(', ')}</Td>
                      <Td>{c.pskRef?.name ?? c.certRef}</Td>
                      {isGateway && <Td>{c.certRef ? `Certificate (${c.peerID})` : 'Pre-shared key'}</Td>}
                      {isGateway && (
                        <Td>
                          {c.translate?.length ? c.translate.map((t) => <div key={t.local}>{`${t.local} → ${t.mapped}`}</div>) : '-'}
                        </Td>
                      )}
                      <Td>
                        <Label color={stateColor(st?.state)}>{st?.state || 'Pending'}</Label>
                        {st?.message && <div>{st.message}</div>}
                      </Td>
                      {isGateway && <Td>{st?.lastError || '-'}</Td>}
                      <Td>{st?.since ? formatTimestamp(st.since) : '-'}</Td>
                      <Td isActionCell>
                        <Button
                          variant={ButtonVariant.link}
                          aria-describedby={`connection-${c.name}`}
                          onClick={() => {
                            setSwitchError('');
                            setTarget({ connection: c.name, enable: !enabled });
                          }}
                        >
                          {enabled ? 'Disable' : 'Enable'}
                        </Button>
                      </Td>
                    </Tr>
                  );
                })}
              </Tbody>
            </Table>
          </CardBody>
        </Card>
      </PageSection>

      <Modal
        title={`${verb} connection "${target?.connection}"?`}
        variant={ModalVariant.small}
        isOpen={target !== null}
        onClose={() => !busy && setTarget(null)}
        actions={[
          <Button
            key="confirm"
            variant={target?.enable ? ButtonVariant.primary : ButtonVariant.danger}
            onClick={confirm}
            isLoading={busy}
            isDisabled={busy}
          >
            {verb} connection
          </Button>,
          <Button key="cancel" variant={ButtonVariant.link} onClick={() => setTarget(null)} isDisabled={busy}>
            Cancel
          </Button>,
        ]}
      >
        {target?.enable
          ? 'The tunnel comes up and its routes are made again.'
          : 'The tunnel goes down and its routes are removed. The connection stays defined, and you can enable it again.'}
        {switchError && (
          <Alert variant="danger" isInline title="The change failed" style={{ marginTop: '16px' }}>
            {switchError}
          </Alert>
        )}
      </Modal>
    </VPCNetworkingShell>
  );
};

export default SiteVPNDetailPage;
