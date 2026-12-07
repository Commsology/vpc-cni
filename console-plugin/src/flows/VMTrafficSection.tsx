import React, { useMemo, useState } from 'react';
import { Card, CardBody, CardTitle, Spinner } from '@patternfly/react-core';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { apiClient } from '../api/client';
import { FlowRow, FlowVMRef, FlowVMResponse, FlowWindow } from '../api/types';
import { FLOW_OFF_CODE, formatBytes, protoName } from './flowFormat';
import { askedFrom, askedTo, FlowError, FlowNotices, FlowStatusNotices, FlowWindowPicker, useFlowData, useFlowStatus } from './FlowParts';

/** What the firewall does with a flow, in words; a dash when no policy governs the VM. */
function ruleText(f?: FlowRow['firewall']): string {
  if (!f) return '\u2014';
  if (f.notEnforced) return `Not enforced: ${f.rule}`;
  const verdict = f.allowed ? 'Allowed' : 'Denied';
  return `${verdict} by ${f.rule || 'default'}`;
}

/** A VM made by a VPCVirtualMachine links to its Networked VMs page; any other to the KubeVirt VM page. */
export const vmLink = (v: FlowVMRef) =>
  v.vvm ? `/vpc-networking/networked-vms/${v.namespace}/${v.name}` : `/k8s/ns/${v.namespace}/kubevirt.io~v1~VirtualMachine/${v.name}`;

export const CONNECTIONS_LABEL = 'Connections (summed per minute)';

const total = (r: FlowRow) => r.bytesOut + r.bytesIn;
const bytesAndPackets = (bytes: number, packets: number) => `${formatBytes(bytes)}, ${packets} ${packets === 1 ? 'packet' : 'packets'}`;

/** Traffic of one VM by peer and service, from the flow recorder. */
const VMTrafficSection: React.FC<{ namespace: string; name: string }> = ({ namespace, name }) => {
  const [win, setWin] = useState<FlowWindow>({ kind: 'live' });
  const { data, error, loading } = useFlowData<FlowVMResponse>((w) => apiClient.flowsVM(namespace, name, w), win, [namespace, name]);
  const status = useFlowStatus(win);
  const rows = useMemo(() => [...(data?.rows ?? [])].sort((a, b) => total(b) - total(a)), [data]);
  const unknown = data?.unknownAddressNetworks ?? [];

  return (
    <Card style={{ marginBottom: 16 }}>
      <CardTitle>Traffic</CardTitle>
      <CardBody>
        {error?.code !== FLOW_OFF_CODE && <FlowWindowPicker onChange={setWin} />}
        {error && <FlowError error={error} />}
        {!data && !error && loading && <Spinner size="md" />}
        {data && (
          <>
            <FlowStatusNotices status={status} />
            <FlowNotices gaps={data.gaps} historyFrom={data.historyFrom} windowFrom={askedFrom(win, data.window?.from)} windowTo={askedTo(win, data.window?.to)} repairedHours={data.repairedHours} />
            {unknown.map((n) => (
              <p key={n} style={{ marginBottom: 8 }}>{`This VM reports no address on network ${n}, so its traffic on that network cannot be shown.`}</p>
            ))}
            {rows.length === 0 ? (
              unknown.length === 0 && <span style={{ color: '#6a6e73' }}>No traffic recorded in this window.</span>
            ) : (
              <Table aria-label="Traffic" variant="compact">
                <Thead>
                  <Tr>
                    <Th>Peer</Th>
                    <Th>Service</Th>
                    <Th>Started by</Th>
                    <Th>Sent</Th>
                    <Th>Received</Th>
                    <Th>{CONNECTIONS_LABEL}</Th>
                    <Th info={{ popover: 'The firewall rule that decides this traffic under the policies as they are now. A policy changed since the traffic ran can give a different answer.' }}>Firewall rule</Th>
                  </Tr>
                </Thead>
                <Tbody>
                  {rows.map((r) => (
                    <Tr key={`${r.minute}-${r.vm.network}-${r.peer}-${r.proto}-${r.servicePort}-${r.initiator}-${r.node}`} title={r.iface ? `Seen on interface ${r.iface}` : undefined}>
                      <Td dataLabel="Peer">
                        <span data-testid="flow-peer">
                          {r.peerVM ? <a href={vmLink(r.peerVM)}>{`${r.peerVM.namespace}/${r.peerVM.name}`}</a> : r.peer}
                        </span>
                      </Td>
                      <Td dataLabel="Service">{protoName(r.proto, r.servicePort)}</Td>
                      <Td dataLabel="Started by">{r.initiator === 'vm' ? 'This VM' : 'The peer'}</Td>
                      <Td dataLabel="Sent">{bytesAndPackets(r.bytesOut, r.packetsOut)}</Td>
                      <Td dataLabel="Received">{bytesAndPackets(r.bytesIn, r.packetsIn)}</Td>
                      <Td dataLabel={CONNECTIONS_LABEL}>{r.conns}</Td>
                      <Td dataLabel="Firewall rule"><span data-testid="flow-rule">{ruleText(r.firewall)}</span></Td>
                    </Tr>
                  ))}
                </Tbody>
              </Table>
            )}
          </>
        )}
      </CardBody>
    </Card>
  );
};

export default VMTrafficSection;
