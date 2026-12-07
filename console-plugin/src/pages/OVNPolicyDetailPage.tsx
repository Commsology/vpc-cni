import React, { useEffect, useState } from 'react';
import {
  PageSection,
  Spinner,
  Title,
  Button,
  ButtonVariant,
  Alert,
  AlertVariant,
  DescriptionList,
  DescriptionListGroup,
  DescriptionListTerm,
  DescriptionListDescription,
  Modal,
  ModalVariant,
} from '@patternfly/react-core';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { Link, useNavigate, useParams } from 'react-router-dom-v5-compat';
import { getMultiNetworkPolicy, deleteMultiNetworkPolicy } from '../api/k8s';
import {
  MultiNetworkPolicyResource,
  MNPPeer,
  MNPRule,
  POLICY_FOR_ANNOTATION,
  parsePolicyFor,
  effectivePolicyTypes,
} from '../api/multiNetworkPolicy';
import VPCNetworkingShell from '../components/VPCNetworkingShell';

const labelsText = (labels?: Record<string, string>): string =>
  Object.entries(labels || {}).map(([k, v]) => `${k}=${v}`).join(',');

function peerText(peer: MNPPeer): string {
  if (peer.ipBlock) {
    const except = peer.ipBlock.except?.length ? ` except ${peer.ipBlock.except.join(', ')}` : '';
    return `${peer.ipBlock.cidr}${except}`;
  }
  const parts: string[] = [];
  if (peer.namespaceSelector) parts.push(`namespaces ${labelsText(peer.namespaceSelector.matchLabels) || 'all'}`);
  if (peer.podSelector) parts.push(`pods ${labelsText(peer.podSelector.matchLabels) || 'all'}`);
  return parts.join(', ') || 'any';
}

function ruleRows(rules: MNPRule[] | undefined, direction: 'Ingress' | 'Egress'): { direction: string; peers: string; ports: string }[] {
  if (!rules || rules.length === 0) {
    return [{ direction, peers: `Deny all ${direction.toLowerCase()} (no allow rules)`, ports: '—' }];
  }
  return rules.map((r) => {
    const peers = (direction === 'Ingress' ? r.from : r.to)?.map(peerText).join('; ') || 'any';
    const ports = r.ports?.length ? r.ports.map((p) => (p.port !== undefined ? `${p.protocol}/${p.port}` : p.protocol)).join(', ') : 'all ports';
    return { direction, peers, ports };
  });
}

const OVNPolicyDetailPage: React.FC = () => {
  const { namespace, name } = useParams<{ namespace: string; name: string }>();
  const [policy, setPolicy] = useState<MultiNetworkPolicyResource | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const navigate = useNavigate();

  useEffect(() => {
    if (!namespace || !name) return;
    getMultiNetworkPolicy(namespace, name)
      .then(setPolicy)
      .catch((e) => setError(e instanceof Error ? e.message : String(e)));
  }, [namespace, name]);

  const onDeleteConfirmed = async () => {
    setConfirmDelete(false);
    setActionError(null);
    try {
      await deleteMultiNetworkPolicy(namespace!, name!);
      navigate('/vpc-networking/ovn-policies');
    } catch (e) {
      setActionError(e instanceof Error ? e.message : String(e));
    }
  };

  if (error) {
    return (
      <VPCNetworkingShell>
        <PageSection>
          <Alert variant={AlertVariant.danger} title="Error" isInline>{error}</Alert>
        </PageSection>
      </VPCNetworkingShell>
    );
  }
  if (!policy) {
    return (
      <VPCNetworkingShell>
        <PageSection><Spinner size="xl" /></PageSection>
      </VPCNetworkingShell>
    );
  }

  const targets = parsePolicyFor(policy.metadata.annotations?.[POLICY_FOR_ANNOTATION], policy.metadata.namespace);
  const types = effectivePolicyTypes(policy.spec);
  const rows = [
    ...(types.includes('Ingress') ? ruleRows(policy.spec.ingress, 'Ingress') : []),
    ...(types.includes('Egress') ? ruleRows(policy.spec.egress, 'Egress') : []),
  ];

  return (
    <VPCNetworkingShell>
      <PageSection>
        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 16 }}>
          <Title headingLevel="h2">{policy.metadata.name}</Title>
          <div>
            <Button variant={ButtonVariant.secondary} onClick={() => navigate(`/vpc-networking/ovn-policies/${namespace}/${name}/edit`)} style={{ marginRight: 8 }}>
              Edit
            </Button>
            <Button variant={ButtonVariant.danger} onClick={() => setConfirmDelete(true)}>Delete</Button>
          </div>
        </div>
        {actionError && (
          <Alert variant={AlertVariant.danger} title="Action failed" isInline style={{ marginBottom: 16 }}>
            {actionError}
          </Alert>
        )}
        <DescriptionList isCompact columnModifier={{ default: '2Col' }}>
          <DescriptionListGroup>
            <DescriptionListTerm>Namespace</DescriptionListTerm>
            <DescriptionListDescription>{policy.metadata.namespace}</DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>Applies to</DescriptionListTerm>
            <DescriptionListDescription>
              {targets.length
                ? targets.map((t) => (
                    <Link key={`${t.namespace}/${t.name}`} to={`/vpc-networking/networks/${t.name}`} style={{ marginRight: 8 }}>{t.name}</Link>
                  ))
                : '—'}
            </DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>Pod selector</DescriptionListTerm>
            <DescriptionListDescription>{labelsText(policy.spec.podSelector?.matchLabels) || 'All pods on the network(s)'}</DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>Created</DescriptionListTerm>
            <DescriptionListDescription>{policy.metadata.creationTimestamp || '—'}</DescriptionListDescription>
          </DescriptionListGroup>
        </DescriptionList>

        <Title headingLevel="h3" style={{ margin: '24px 0 8px' }}>Rules</Title>
        <Table aria-label="Policy rules" variant="compact">
          <Thead>
            <Tr><Th>Direction</Th><Th>Peers</Th><Th>Ports</Th></Tr>
          </Thead>
          <Tbody>
            {rows.map((r, i) => (
              <Tr key={i}><Td>{r.direction}</Td><Td>{r.peers}</Td><Td>{r.ports}</Td></Tr>
            ))}
          </Tbody>
        </Table>
      </PageSection>

      <Modal
        variant={ModalVariant.small}
        title={`Delete policy ${policy.metadata.name}?`}
        isOpen={confirmDelete}
        onClose={() => setConfirmDelete(false)}
        actions={[
          <Button key="confirm" variant={ButtonVariant.danger} aria-label="Confirm delete" onClick={onDeleteConfirmed}>Delete</Button>,
          <Button key="cancel" variant={ButtonVariant.link} onClick={() => setConfirmDelete(false)}>Cancel</Button>,
        ]}
      >
        Traffic currently blocked by this policy will be allowed again.
      </Modal>
    </VPCNetworkingShell>
  );
};

export default OVNPolicyDetailPage;
