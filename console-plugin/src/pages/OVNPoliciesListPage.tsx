import React, { useCallback, useEffect, useState } from 'react';
import {
  PageSection,
  Spinner,
  Text,
  TextVariants,
  Button,
  ButtonVariant,
  Alert,
  AlertVariant,
  EmptyState,
  EmptyStateBody,
  EmptyStateHeader,
  EmptyStateIcon,
  Label,
  Modal,
  ModalVariant,
} from '@patternfly/react-core';
import { LockIcon, CubesIcon } from '@patternfly/react-icons';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { Link, useNavigate } from 'react-router-dom-v5-compat';
import { useAccessReview } from '@openshift-console/dynamic-plugin-sdk';
import {
  listMultiNetworkPolicies,
  deleteMultiNetworkPolicy,
  isCrdMissingError,
  enableMultiNetworkPolicy,
} from '../api/k8s';
import {
  MultiNetworkPolicyResource,
  POLICY_FOR_ANNOTATION,
  parsePolicyFor,
  restrictedPolicyTypes,
} from '../api/multiNetworkPolicy';
import VPCNetworkingShell from '../components/VPCNetworkingShell';

const POLL_MS = 10000;

type PageState =
  | { phase: 'loading' }
  | { phase: 'disabled'; enabling: boolean }
  | { phase: 'enabled'; policies: MultiNetworkPolicyResource[] }
  | { phase: 'error'; message: string };

const labelsText = (labels?: Record<string, string>): string =>
  Object.entries(labels || {}).map(([k, v]) => `${k}=${v}`).join(',') || '—';

const OVNPoliciesListPage: React.FC = () => {
  const [state, setState] = useState<PageState>({ phase: 'loading' });
  const [confirmEnable, setConfirmEnable] = useState(false);
  const [pendingDelete, setPendingDelete] = useState<MultiNetworkPolicyResource | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  const navigate = useNavigate();
  const [canEnable] = useAccessReview({
    group: 'operator.openshift.io',
    resource: 'networks',
    name: 'cluster',
    verb: 'update',
  });
  const [canCreate] = useAccessReview({
    group: 'k8s.cni.cncf.io',
    resource: 'multi-networkpolicies',
    verb: 'create',
  });

  const refresh = useCallback(async () => {
    try {
      const policies = await listMultiNetworkPolicies();
      setState({ phase: 'enabled', policies });
    } catch (e) {
      if (isCrdMissingError(e)) {
        setState((prev) => ({
          phase: 'disabled',
          enabling: prev.phase === 'disabled' ? prev.enabling : false,
        }));
      } else {
        setState({ phase: 'error', message: e instanceof Error ? e.message : String(e) });
      }
    }
  }, []);

  useEffect(() => {
    refresh();
    const t = setInterval(refresh, POLL_MS);
    return () => clearInterval(t);
  }, [refresh]);

  const onEnableConfirmed = async () => {
    setConfirmEnable(false);
    setActionError(null);
    setState({ phase: 'disabled', enabling: true });
    try {
      await enableMultiNetworkPolicy();
      // the 10s poll flips the page to 'enabled' once the CRD exists
    } catch (e) {
      setActionError(e instanceof Error ? e.message : String(e));
      setState({ phase: 'disabled', enabling: false });
    }
  };

  const onDeleteConfirmed = async () => {
    if (!pendingDelete) return;
    const { namespace, name } = pendingDelete.metadata;
    setPendingDelete(null);
    setActionError(null);
    try {
      await deleteMultiNetworkPolicy(namespace, name);
      refresh();
    } catch (e) {
      setActionError(e instanceof Error ? e.message : String(e));
    }
  };

  const body = () => {
    if (state.phase === 'loading') return <Spinner size="xl" />;
    if (state.phase === 'error') {
      return <Alert variant={AlertVariant.danger} title="Error loading OVN policies" isInline>{state.message}</Alert>;
    }
    if (state.phase === 'disabled') {
      return (
        <EmptyState>
          <EmptyStateHeader
            titleText="Multi-network policy is disabled on this cluster"
            icon={<EmptyStateIcon icon={LockIcon} />}
          />
          <EmptyStateBody>
            OVN-Kubernetes only enforces MultiNetworkPolicy on secondary networks when the cluster
            network operator has <code>spec.useMultiNetworkPolicy: true</code>.
            {state.enabling && (
              <div style={{ marginTop: 12 }}>
                <Spinner size="md" /> Enabling — waiting for the MultiNetworkPolicy API to appear. This can take a minute.
              </div>
            )}
            {canEnable && !state.enabling && (
              <div style={{ marginTop: 16 }}>
                <Button variant={ButtonVariant.primary} onClick={() => setConfirmEnable(true)}>
                  Enable multi-network policy
                </Button>
              </div>
            )}
          </EmptyStateBody>
        </EmptyState>
      );
    }
    if (state.policies.length === 0) {
      return (
        <EmptyState>
          <EmptyStateHeader titleText="No OVN policies found" icon={<EmptyStateIcon icon={CubesIcon} />} />
          <EmptyStateBody>Create a policy to control traffic between workloads on secondary networks.</EmptyStateBody>
        </EmptyState>
      );
    }
    return (
      <Table aria-label="OVN policies table" variant="compact">
        <Thead>
          <Tr>
            <Th>Name</Th><Th>Namespace</Th><Th>Applies to</Th><Th>Pod selector</Th>
            <Th>Ingress rules</Th><Th>Egress rules</Th><Th aria-label="Actions" />
          </Tr>
        </Thead>
        <Tbody>
          {state.policies.map((p) => {
            const { name, namespace } = p.metadata;
            const targets = parsePolicyFor(p.metadata.annotations?.[POLICY_FOR_ANNOTATION], namespace);
            const types = restrictedPolicyTypes(p.spec);
            return (
              <Tr key={`${namespace}/${name}`}>
                <Td><Link to={`/vpc-networking/ovn-policies/${namespace}/${name}`}>{name}</Link></Td>
                <Td>{namespace}</Td>
                <Td>
                  {targets.length
                    ? targets.map((t) => (
                        <Link key={`${t.namespace}/${t.name}`} to={`/vpc-networking/networks/${t.name}`} style={{ marginRight: 8 }}>
                          {t.name}
                        </Link>
                      ))
                    : '—'}
                </Td>
                <Td>{labelsText(p.spec.podSelector?.matchLabels)}</Td>
                <Td>{types.includes('Ingress') ? (p.spec.ingress || []).length : '—'}</Td>
                <Td>{types.includes('Egress') ? (p.spec.egress || []).length : '—'}</Td>
                <Td>
                  <Button variant={ButtonVariant.link} onClick={() => navigate(`/vpc-networking/ovn-policies/${namespace}/${name}/edit`)}>
                    Edit
                  </Button>
                  <Button variant={ButtonVariant.link} isDanger aria-label={`Delete ${name}`} onClick={() => setPendingDelete(p)}>
                    Delete
                  </Button>
                </Td>
              </Tr>
            );
          })}
        </Tbody>
      </Table>
    );
  };

  return (
    <VPCNetworkingShell>
      <PageSection>
        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 16 }}>
          <Text component={TextVariants.p} style={{ color: 'var(--pf-v5-global--Color--200)' }}>
            OVN-Kubernetes MultiNetworkPolicies controlling traffic between workloads on secondary (LocalNet/Layer2) networks.
            {state.phase === 'enabled' && <Label color="green" style={{ marginLeft: 8 }}>Multi-network policy: Enabled</Label>}
          </Text>
          {state.phase === 'enabled' && canCreate && (
            <Button variant={ButtonVariant.primary} onClick={() => navigate('/vpc-networking/ovn-policies/~new')}>
              Create policy
            </Button>
          )}
        </div>
        {actionError && (
          <Alert variant={AlertVariant.danger} title="Action failed" isInline style={{ marginBottom: 16 }}>{actionError}</Alert>
        )}
        {body()}
      </PageSection>

      <Modal
        variant={ModalVariant.small}
        title="Enable multi-network policy?"
        isOpen={confirmEnable}
        onClose={() => setConfirmEnable(false)}
        actions={[
          <Button key="confirm" variant={ButtonVariant.primary} onClick={onEnableConfirmed}>Enable</Button>,
          <Button key="cancel" variant={ButtonVariant.link} onClick={() => setConfirmEnable(false)}>Cancel</Button>,
        ]}
      >
        This sets <code>spec.useMultiNetworkPolicy: true</code> on the cluster network operator. OVN-Kubernetes
        rolls out to apply it — expect brief network control-plane churn; running workloads keep forwarding.
        Disabling later is a deliberate operation outside this console.
      </Modal>

      <Modal
        variant={ModalVariant.small}
        title={`Delete policy ${pendingDelete?.metadata.name ?? ''}?`}
        isOpen={!!pendingDelete}
        onClose={() => setPendingDelete(null)}
        actions={[
          <Button key="confirm" variant={ButtonVariant.danger} onClick={onDeleteConfirmed}>Delete</Button>,
          <Button key="cancel" variant={ButtonVariant.link} onClick={() => setPendingDelete(null)}>Cancel</Button>,
        ]}
      >
        Traffic currently blocked by this policy on{' '}
        {parsePolicyFor(pendingDelete?.metadata.annotations?.[POLICY_FOR_ANNOTATION], pendingDelete?.metadata.namespace || '')
          .map((t) => t.name)
          .join(', ') || 'its networks'}{' '}
        will be allowed again.
      </Modal>
    </VPCNetworkingShell>
  );
};

export default OVNPoliciesListPage;
