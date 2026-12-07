import React, { useState } from 'react';
import {
  Alert,
  AlertVariant,
  Button,
  ButtonVariant,
  Form,
  FormGroup,
  FormSelect,
  FormSelectOption,
  TextInput,
} from '@patternfly/react-core';
import { apiClient } from '../api/client';
import { TraceflowResult, TraceQuery } from '../api/types';
import ProbePanel from './ProbePanel';
import TraceResult from './TraceResult';

type Proto = TraceQuery['proto'];

const PRESETS: { label: string; proto: Proto; port?: number }[] = [
  { label: 'Web (443)', proto: 'tcp', port: 443 },
  { label: 'Web (80)', proto: 'tcp', port: 80 },
  { label: 'SSH (22)', proto: 'tcp', port: 22 },
  { label: 'Ping', proto: 'icmp' },
];

export interface TraceFormProps {
  /** "ns/vm" of a VM to trace from. */
  source?: string;
  /** The source VM's interfaces; with exactly one, it is preselected. */
  interfaces?: string[];
}

/** Asks for a source, a target and a packet, and shows the trace's answer. */
const TraceForm: React.FC<TraceFormProps> = ({ source = '', interfaces }) => {
  const [src, setSrc] = useState(source && interfaces?.length === 1 ? `${source}/${interfaces[0]}` : source);
  const [dst, setDst] = useState('');
  const [proto, setProto] = useState<Proto>('tcp');
  const [port, setPort] = useState<number | ''>(443);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [result, setResult] = useState<TraceflowResult>();
  const [asked, setAsked] = useState<TraceQuery>();

  const run = async () => {
    setBusy(true);
    setError('');
    setResult(undefined);
    setAsked(undefined);
    const q: TraceQuery = { src: src.trim(), dst: dst.trim(), proto };
    if (proto !== 'icmp' && port !== '') q.port = port;
    const resp = await apiClient.traceflow(q);
    setBusy(false);
    if (resp.error) {
      setError(resp.error.message);
      return;
    }
    setResult(resp.data);
    setAsked(q);
  };

  return (
    <div>
      <Form
        isHorizontal
        onSubmit={(e) => {
          e.preventDefault();
          run();
        }}
      >
        <FormGroup label="Source" fieldId="trace-src">
          <TextInput id="trace-src" aria-label="Source" value={src} onChange={(_e, v) => setSrc(v)} placeholder="namespace/vm[/interface] or an address" />
        </FormGroup>
        <FormGroup label="Target" fieldId="trace-dst">
          <TextInput id="trace-dst" aria-label="Target" value={dst} onChange={(_e, v) => setDst(v)} placeholder="namespace/vm[/interface] or an address" />
        </FormGroup>
        <FormGroup label="Packet" fieldId="trace-proto">
          <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap', marginBottom: 8 }}>
            {PRESETS.map((p) => (
              <Button
                key={p.label}
                variant={ButtonVariant.secondary}
                size="sm"
                onClick={() => {
                  setProto(p.proto);
                  setPort(p.port ?? '');
                }}
              >
                {p.label}
              </Button>
            ))}
          </div>
          <div style={{ display: 'flex', gap: 8 }}>
            <FormSelect id="trace-proto" aria-label="Protocol" value={proto} onChange={(_e, v) => setProto(v as Proto)}>
              <FormSelectOption value="tcp" label="TCP" />
              <FormSelectOption value="udp" label="UDP" />
              <FormSelectOption value="icmp" label="ICMP (ping)" />
            </FormSelect>
            <TextInput
              id="trace-port"
              aria-label="Port"
              type="number"
              isDisabled={proto === 'icmp'}
              value={proto === 'icmp' ? '' : port}
              onChange={(_e, v) => setPort(v === '' ? '' : Number(v))}
            />
          </div>
        </FormGroup>
        <div>
          <Button type="submit" isDisabled={busy || !src.trim() || !dst.trim()} isLoading={busy}>
            Trace
          </Button>
        </div>
      </Form>
      <p style={{ fontSize: '0.8rem', marginTop: 8 }}>
        The answer is worked out from the rules. No packet is sent unless you choose to send one real test packet below the answer.
      </p>
      {error && <Alert variant={AlertVariant.danger} title="The trace could not run" isInline>{error}</Alert>}
      {result && <TraceResult result={result} />}
      {result && asked && <ProbePanel query={asked} />}
    </div>
  );
};

export default TraceForm;
