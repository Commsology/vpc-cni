import React, { useCallback, useEffect, useState } from 'react';
import { Alert, Button, Card, CardBody, CardTitle, Spinner } from '@patternfly/react-core';
import { Table, Thead, Tbody, Tr, Th, Td } from '@patternfly/react-table';
import { apiClient } from '../api/client';
import { CaptureInfo, CaptureRequest } from '../api/types';

/** The BFF and the cluster both refuse more than this; the form refuses first. */
export const MAX_SECONDS = 3600;

type Gate = 'loading' | 'off' | 'forbidden' | 'ready';

const FORBIDDEN_CODES = ['CAPTURE_FORBIDDEN', 'FORBIDDEN'];

/** Records the packet headers of one VM for up to an hour. Administrators only. */
const VMCaptureSection: React.FC<{ namespace: string; vm: string }> = ({ namespace, vm }) => {
  const [gate, setGate] = useState<Gate>('loading');
  const [items, setItems] = useState<CaptureInfo[]>([]);
  const [minutes, setMinutes] = useState('5');
  const [proto, setProto] = useState('');
  const [port, setPort] = useState('');
  const [peer, setPeer] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);

  const load = useCallback(async () => {
    const res = await apiClient.captureList(namespace, vm);
    if (res.error) {
      if (res.error.code === 'CAPTURE_DISABLED') setGate('off');
      else if (FORBIDDEN_CODES.includes(res.error.code)) setGate('forbidden');
      else {
        setError(res.error.message);
        setGate('ready');
      }
      return;
    }
    setItems(res.data ?? []);
    setGate('ready');
  }, [namespace, vm]);

  useEffect(() => {
    load();
  }, [load]);

  const startCapture = async () => {
    setError('');
    const mins = Number(minutes);
    if (!Number.isInteger(mins) || mins < 1 || mins * 60 > MAX_SECONDS) {
      setError('Choose a time from 1 to 60 minutes.');
      return;
    }
    const req: CaptureRequest = { namespace, vm, seconds: mins * 60 };
    if (proto) req.proto = proto as CaptureRequest['proto'];
    if (port) req.port = Number(port);
    if (peer) req.peer = peer;
    setBusy(true);
    const res = await apiClient.captureStart(req);
    setBusy(false);
    if (res.error) {
      setError(res.error.message);
      return;
    }
    await load();
  };

  const download = async (name: string) => {
    const res = await apiClient.captureText(namespace, vm, name);
    if (res.error || res.data === undefined) {
      setError(res.error?.message ?? 'The capture could not be read.');
      return;
    }
    const url = URL.createObjectURL(new Blob([res.data], { type: 'text/plain' }));
    const a = document.createElement('a');
    a.href = url;
    a.download = `${name}.txt`;
    a.click();
    URL.revokeObjectURL(url);
  };

  if (gate === 'off') return null;
  return (
    <Card style={{ marginBottom: 16 }}>
      <CardTitle>Traffic capture</CardTitle>
      <CardBody>
        {gate === 'loading' && <Spinner size="md" />}
        {gate === 'forbidden' && <p>Only administrators can capture traffic.</p>}
        {gate === 'ready' && (
          <>
            <p style={{ marginBottom: 8 }}>
              Records the headers of this VM&apos;s packets (the first 128 bytes of each, never the data) for up to 60 minutes. Every capture is logged with your name.
            </p>
            {error && <Alert variant="danger" isInline title={error} style={{ marginBottom: 8 }} />}
            <div style={{ display: 'flex', gap: 12, flexWrap: 'wrap', alignItems: 'flex-end', marginBottom: 12 }}>
              <label>Minutes<br /><input aria-label="Minutes" value={minutes} onChange={(e) => setMinutes(e.target.value)} style={{ width: 70 }} /></label>
              <label>Protocol<br />
                <select aria-label="Protocol" value={proto} onChange={(e) => setProto(e.target.value)}>
                  <option value="">any</option><option value="tcp">tcp</option><option value="udp">udp</option><option value="icmp">icmp</option>
                </select>
              </label>
              <label>Port<br /><input aria-label="Port" value={port} onChange={(e) => setPort(e.target.value)} style={{ width: 70 }} /></label>
              <label>Peer address<br /><input aria-label="Peer address" value={peer} onChange={(e) => setPeer(e.target.value)} style={{ width: 150 }} /></label>
              <Button onClick={startCapture} isDisabled={busy}>Start capture</Button>
            </div>
            {items.length > 0 && (
              <Table aria-label="Captures" variant="compact">
                <Thead><Tr><Th>Capture</Th><Th>State</Th><Th /></Tr></Thead>
                <Tbody>
                  {items.map((c) => (
                    <Tr key={c.name}>
                      <Td dataLabel="Capture">{c.name}</Td>
                      <Td dataLabel="State">{c.state}</Td>
                      <Td><Button variant="link" onClick={() => download(c.name)}>Download</Button></Td>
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

export default VMCaptureSection;
