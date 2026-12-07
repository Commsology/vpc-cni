import React, { useState } from 'react';
import { Alert, Spinner, Text, TextVariants, Title } from '@patternfly/react-core';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { apiClient } from '../api/client';
import { FlowCloudLogsStatus, FlowTalker, FlowTopResponse, FlowVMRef, FlowWindow } from '../api/types';
import { formatBytes, formatDateTime, FLOW_OFF_CODE, isSet, protoName } from './flowFormat';
import { askedFrom, askedTo, FlowError, FlowNotices, FlowStatusNotices, FlowWindowPicker, useFlowData, useFlowStatus } from './FlowParts';
import { CONNECTIONS_LABEL, vmLink } from './VMTrafficSection';

const End: React.FC<{ addr: string; vm: FlowVMRef | null; label?: string }> = ({ addr, vm, label }) => (
  <>
    {label && `${label}: `}
    {vm ? <a href={vmLink(vm)}>{`${vm.namespace}/${vm.name}`}</a> : addr}
  </>
);

/** Uncompressed volume a day: MB below 1 GB, else GB with one decimal. */
const dayVolume = (bytes: number): string =>
  bytes < 1e9 ? `${Math.round(bytes / 1e6)} MB` : `${(bytes / 1e9).toFixed(1)} GB`;

export const cloudLogsLine = (c: FlowCloudLogsStatus, bytesPerDay: number): string =>
  c.enabled
    ? `Cloud Logs: on, last sent ${isSet(c.lastSend) ? formatDateTime(c.lastSend) : 'never'}, about ${dayVolume(bytesPerDay)} a day`
    : 'Cloud Logs: off';

interface Ends {
  from: { addr: string; vm: FlowVMRef | null };
  to: { addr: string; vm: FlowVMRef | null };
  /** ICMP has no service port: the ends stay in address order, labelled End A and End B. */
  unordered: boolean;
}

/** The client under From and the end that owns the service port under To. */
export function talkerEnds(t: FlowTalker): Ends {
  const a = { addr: t.key.a, vm: t.aVM };
  const b = { addr: t.key.b, vm: t.bVM };
  if (t.key.servicePort === 0 || !t.server) return { from: a, to: b, unordered: true };
  return t.server === t.key.a ? { from: b, to: a, unordered: false } : { from: a, to: b, unordered: false };
}

/** The busiest conversations between VMs and their peers. */
const TopTalkersSection: React.FC = () => {
  const [win, setWin] = useState<FlowWindow>({ kind: 'live' });
  const top = useFlowData<FlowTopResponse>((w) => apiClient.flowsTop(w), win, []);
  const status = useFlowStatus(win);
  const off = top.error?.code === FLOW_OFF_CODE;

  const talkers: FlowTalker[] = top.data?.talkers ?? [];
  const cl = status.data?.cloudLogs;

  return (
    <>
      <Title headingLevel="h2" size="lg">Top talkers</Title>
      <Text component={TextVariants.p} style={{ margin: '8px 0 16px' }}>
        The busiest conversations between VMs, and between VMs and other addresses.
      </Text>
      {!off && <FlowWindowPicker onChange={setWin} />}
      {top.error && <FlowError error={top.error} />}
      {!top.data && !top.error && top.loading && <Spinner size="md" />}
      {top.data && (
        <>
          <FlowStatusNotices status={status} />
          <FlowNotices gaps={top.data.gaps} historyFrom={top.data.historyFrom} windowFrom={askedFrom(win, top.data.window?.from)} windowTo={askedTo(win, top.data.window?.to)} repairedHours={top.data.repairedHours} />
          {talkers.length === 0 ? (
            <Text component={TextVariants.small}>No traffic recorded in this window.</Text>
          ) : (
            <Table aria-label="Top talkers" variant="compact">
              <Thead>
                <Tr>
                  <Th>From</Th>
                  <Th>To</Th>
                  <Th>Service</Th>
                  <Th>Traffic</Th>
                  <Th>{CONNECTIONS_LABEL}</Th>
                </Tr>
              </Thead>
              <Tbody>
                {talkers.map((t) => {
                  const e = talkerEnds(t);
                  return (
                    <Tr key={`${t.key.a}-${t.key.b}-${t.key.proto}-${t.key.servicePort}`}>
                      <Td dataLabel={e.unordered ? 'End A' : 'From'}><End {...e.from} label={e.unordered ? 'End A' : undefined} /></Td>
                      <Td dataLabel={e.unordered ? 'End B' : 'To'}><End {...e.to} label={e.unordered ? 'End B' : undefined} /></Td>
                      <Td dataLabel="Service">{protoName(t.key.proto, t.key.servicePort)}</Td>
                      <Td dataLabel="Traffic">{formatBytes(t.bytes)}</Td>
                      <Td dataLabel={CONNECTIONS_LABEL}>{t.conns}</Td>
                    </Tr>
                  );
                })}
              </Tbody>
            </Table>
          )}
        </>
      )}
      {cl && (
        <div style={{ marginTop: 12 }}>
          <Text component={TextVariants.p}>{cloudLogsLine(cl, status.data?.bytesPerDay ?? 0)}</Text>
          {cl.dropped > 0 && (
            <Alert variant="warning" isInline isPlain title={`${cl.dropped} batches were dropped and not sent to Cloud Logs.`} />
          )}
          {isSet(cl.lastError) && cl.lastErrorText && (
            <Text component={TextVariants.small}>{`Last Cloud Logs error (${formatDateTime(cl.lastError)}): ${cl.lastErrorText}`}</Text>
          )}
        </div>
      )}
    </>
  );
};

export default TopTalkersSection;
