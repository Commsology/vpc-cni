import React, { useCallback, useEffect, useRef, useState } from 'react';
import { Link } from 'react-router-dom-v5-compat';
import {
  Alert,
  AlertVariant,
  Button,
  ButtonVariant,
  Spinner,
  Title,
} from '@patternfly/react-core';
import { SyncAltIcon } from '@patternfly/react-icons';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import {
  fetchVMPath,
  Hop,
  HopState,
  InterfacePath,
  VMNotFoundError,
  VMPath,
  VPC_PENDING_RETRY_MS,
} from '../../api/topologyPath';
import HealthBadge from '../../health/HealthBadge';
import TraceForm from '../../traceflow/TraceForm';
import { HealthState } from '../../health/types';

const BADGE_STATE: Record<Exclude<HopState, 'none'>, { state: HealthState; summary: string }> = {
  ok: { state: 'ready', summary: 'OK' },
  broken: { state: 'attention', summary: 'Blocked' },
  warning: { state: 'warning', summary: 'Warning' },
  'not-checked': { state: 'na', summary: 'Not checked' },
};

/** The state as text, never colour alone. `none` is plain text, not a badge. */
const StateLabel: React.FC<{ state: HopState }> = ({ state }) =>
  state === 'none' ? <span>None</span> : <HealthBadge status={BADGE_STATE[state]} />;

const DANGER_COLOR = 'var(--pf-v5-global--danger-color--100)';
const WARNING_COLOR = 'var(--pf-v5-global--warning-color--200)';

const ROW_COLOR: Partial<Record<HopState, string>> = { broken: DANGER_COLOR, warning: WARNING_COLOR };

const REFRESH_INTERVAL_MS = 30000;

const POD_NETWORK_LABEL = 'cluster pod network';

// Only a console path becomes a link: it starts with "/" and the next
// character is neither "/" nor a backslash (browsers read "/" + backslash + "host" as "//host").
const isConsolePath = (link: string) => link.startsWith('/') && link[1] !== '/' && link[1] !== '\\';

// The BFF leaves the name empty on pod-network and internal-only hops.
const hopName = (hop: Hop) => hop.name || (hop.kind === 'pod-network' ? POD_NETWORK_LABEL : hop.kind);

const HopRow: React.FC<{ hop: Hop }> = ({ hop }) => (
  <li
    data-danger={hop.state === 'broken' ? 'true' : undefined}
    data-warning={hop.state === 'warning' ? 'true' : undefined}
    style={{
      display: 'flex',
      gap: 12,
      alignItems: 'baseline',
      padding: '4px 0',
      color: ROW_COLOR[hop.state],
    }}
  >
    <strong data-testid="hop-name" style={{ minWidth: 160 }}>
      {isConsolePath(hop.link) ? <Link to={hop.link}>{hopName(hop)}</Link> : hopName(hop)}
    </strong>
    <StateLabel state={hop.state} />
    <span>{hop.reason}</span>
  </li>
);

const HopList: React.FC<{ label: string; hops: Hop[]; title?: string }> = ({ label, hops, title }) => (
  <>
    <Title headingLevel="h4" size="md">{title || label.split(' ')[0]}</Title>
    <ul aria-label={label} style={{ listStyle: 'none', padding: 0, margin: '0 0 12px' }}>
      {hops.map((hop, i) => (
        <HopRow key={`${hop.kind}-${hop.name}-${i}`} hop={hop} />
      ))}
    </ul>
  </>
);

/** Two gateways on one network give two paths for one interface; the gateway hop tells them apart. */
function interfaceTitle(path: InterfacePath): string {
  const gateway = [...path.outbound, ...path.inbound].find((h) => h.kind === 'gateway');
  return gateway ? `${path.interface} via gateway ${gateway.name}` : path.interface;
}

// The pod network interface has no network key or name; any other nameless network shows its key.
const networkLabel = (path: InterfacePath) =>
  path.networkName || (path.networkKey ? path.networkKey : POD_NETWORK_LABEL);

const InterfaceSection: React.FC<{ path: InterfacePath }> = ({ path }) => (
  <section style={{ marginTop: 24 }}>
    <Title headingLevel="h3" size="lg">{interfaceTitle(path)}</Title>
    <div style={{ marginBottom: 8, color: 'var(--pf-v5-global--Color--200)' }}>Network: {networkLabel(path)}</div>
    <HopList label={`Outbound ${path.interface}`} hops={path.outbound} />
    <HopList label={`Inbound ${path.interface}`} hops={path.inbound} />
    {(path.loadBalancers || []).length > 0 && (
      <HopList label={`Load balancers ${path.interface}`} title="Load balancers" hops={path.loadBalancers || []} />
    )}
    {path.inboundEntries.length > 0 && (
      <Table aria-label={`Inbound entries ${path.interface}`} variant="compact">
        <Thead>
          <Tr>
            <Th>Via</Th>
            <Th>Protocol</Th>
            <Th>Port</Th>
            <Th>State</Th>
            <Th>Reason</Th>
          </Tr>
        </Thead>
        <Tbody>
          {path.inboundEntries.map((e, i) => (
            <Tr key={`${e.via}-${e.protocol}-${e.port}-${i}`}>
              <Td>{e.via}</Td>
              <Td>{e.protocol}</Td>
              <Td>{e.port}</Td>
              <Td><StateLabel state={e.state} /></Td>
              <Td>{e.reason}</Td>
            </Tr>
          ))}
        </Tbody>
      </Table>
    )}
  </section>
);

interface Props {
  namespace: string;
  name: string;
  onBack: () => void;
}

type Failure = { notFound: boolean; message: string };

export const VMPathView: React.FC<Props> = ({ namespace, name, onBack }) => {
  const [path, setPath] = useState<VMPath>();
  const [failure, setFailure] = useState<Failure>();
  const [loading, setLoading] = useState(true);
  const [tracing, setTracing] = useState(false);

  // Each request takes a number; only the latest answer is kept, and leaving
  // the VM (or unmounting) invalidates any request still in flight.
  const latestRequest = useRef(0);
  const inFlight = useRef(false);
  // A path marked vpcPending is fetched again, from the cache, after 2 seconds.
  const pendingRetry = useRef<ReturnType<typeof setTimeout>>();

  const load = useCallback(
    async (refresh: boolean) => {
      const request = ++latestRequest.current;
      clearTimeout(pendingRetry.current);
      pendingRetry.current = undefined;
      inFlight.current = true;
      setLoading(true);
      try {
        const loaded = await fetchVMPath(namespace, name, refresh);
        if (request !== latestRequest.current) return;
        setPath(loaded);
        setFailure(undefined);
        if (loaded.vpcPending) {
          pendingRetry.current = setTimeout(() => load(false), VPC_PENDING_RETRY_MS);
        }
      } catch (e) {
        if (request !== latestRequest.current) return;
        setFailure({ notFound: e instanceof VMNotFoundError, message: e instanceof Error ? e.message : String(e) });
      } finally {
        if (request === latestRequest.current) {
          inFlight.current = false;
          setLoading(false);
        }
      }
    },
    [namespace, name],
  );

  // Load on open, then every 30 seconds from the BFF's cache, as the map
  // does. A tick is skipped while a request (such as a Refresh) is in flight.
  useEffect(() => {
    load(false);
    const timer = setInterval(() => {
      if (!inFlight.current) load(false);
    }, REFRESH_INTERVAL_MS);
    const requests = latestRequest;
    const retry = pendingRetry;
    return () => {
      clearInterval(timer);
      clearTimeout(retry.current);
      requests.current++;
      inFlight.current = false;
    };
  }, [load]);

  const back = (
    <Button variant={ButtonVariant.link} isInline onClick={onBack}>
      Back to map
    </Button>
  );

  if (failure?.notFound) {
    return (
      <div style={{ padding: 16 }}>
        {back}
        <Alert variant={AlertVariant.warning} title="VM not found" isInline style={{ marginTop: 8 }}>
          {namespace}/{name} does not exist on this cluster.
        </Alert>
      </div>
    );
  }

  if (failure && !path) {
    return (
      <div style={{ padding: 16 }}>
        {back}
        <Alert variant={AlertVariant.danger} title="Could not load the VM path" isInline style={{ marginTop: 8 }}>
          <p>{failure.message}</p>
          <Button variant={ButtonVariant.secondary} onClick={() => load(false)}>
            Retry
          </Button>
        </Alert>
      </div>
    );
  }

  if (!path) {
    return (
      <div style={{ textAlign: 'center', padding: 50 }}>
        <Spinner size="lg" />
      </div>
    );
  }

  const fetchedAt = path.vpcFetchedAt ? new Date(path.vpcFetchedAt) : undefined;
  const vpcDataAge =
    fetchedAt && !isNaN(fetchedAt.getTime()) ? `VPC data as of ${fetchedAt.toLocaleTimeString('en-GB')}` : undefined;

  return (
    <div style={{ padding: 16, overflowY: 'auto' }}>
      {back}
      <div style={{ display: 'flex', gap: 12, alignItems: 'center', marginTop: 8 }}>
        <Title headingLevel="h2" size="xl">
          {path.namespace}/{path.name}
        </Title>
        <StateLabel state={path.state} />
        <Button
          icon={<SyncAltIcon />}
          variant={ButtonVariant.secondary}
          isDisabled={loading}
          onClick={() => load(true)}
        >
          Refresh
        </Button>
        <Button variant={ButtonVariant.secondary} onClick={() => setTracing(!tracing)}>
          {tracing ? 'Close trace' : 'Trace'}
        </Button>
        {vpcDataAge && <span style={{ fontSize: '0.8rem', color: 'var(--pf-v5-global--Color--200)' }}>{vpcDataAge}</span>}
      </div>
      {tracing && (
        <div style={{ marginTop: 12, padding: 12, border: '1px solid var(--pf-v5-global--BorderColor--100)' }}>
          <TraceForm source={`${path.namespace}/${path.name}`} interfaces={path.interfaces.map((i) => i.interface)} />
        </div>
      )}
      {failure && (
        <Alert variant={AlertVariant.warning} title="Could not refresh the VM path" isInline style={{ marginTop: 8 }}>
          {failure.message}
        </Alert>
      )}
      {path.vpcPending && <Alert variant={AlertVariant.info} title="Loading VPC data…" isInline isPlain style={{ marginTop: 8 }} />}
      {path.vpcError && (
        <Alert variant={AlertVariant.warning} title="VPC data is unavailable; VPC checks are marked not checked." isInline style={{ marginTop: 8 }} />
      )}
      <p style={{ marginTop: 12 }}>{path.summary}</p>
      {path.interfaces.map((p, i) => (
        <InterfaceSection key={`${p.interface}-${i}`} path={p} />
      ))}
    </div>
  );
};
