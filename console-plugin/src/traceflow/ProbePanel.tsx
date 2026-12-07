import React, { useEffect, useState } from 'react';
import { Alert, AlertVariant, Button, ButtonVariant, Label } from '@patternfly/react-core';
import { apiClient } from '../api/client';
import { ProbeAgreement, TraceflowProbe, TraceQuery } from '../api/types';

const AGREEMENT: Record<ProbeAgreement, { title: string; variant: AlertVariant }> = {
  agrees: { title: 'Agrees with the rules', variant: AlertVariant.success },
  differs: { title: 'Differs from the rules', variant: AlertVariant.warning },
  'not-compared': { title: 'Not compared with the rules', variant: AlertVariant.info },
};

const MUTED_COLOR = 'var(--pf-v5-global--Color--200)';

/**
 * Sends one real test packet along the traced path and shows what came back.
 * It appears only when the cluster has the feature on and the caller may use
 * it, asks before it sends, and never replaces the trace's own verdict.
 */
const ProbePanel: React.FC<{ query: TraceQuery }> = ({ query }) => {
  const [on, setOn] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [probe, setProbe] = useState<TraceflowProbe>();

  useEffect(() => {
    let live = true;
    apiClient.traceProbeEnabled().then((v) => live && setOn(v));
    return () => {
      live = false;
    };
  }, []);

  if (!on || query.proto === 'udp') return null;

  const send = async () => {
    setConfirming(false);
    setBusy(true);
    setError('');
    setProbe(undefined);
    const resp = await apiClient.traceProbe(query);
    setBusy(false);
    if (resp.error) {
      setError(resp.error.message);
      return;
    }
    setProbe(resp.data?.probe);
  };

  const what = query.proto === 'icmp' ? 'a ping' : `a TCP connect to port ${query.port}`;
  const a = probe && AGREEMENT[probe.agreement];
  return (
    <div style={{ marginTop: 12 }}>
      {!confirming && (
        <Button variant={ButtonVariant.secondary} isDisabled={busy} isLoading={busy} onClick={() => setConfirming(true)}>
          Send one real test packet
        </Button>
      )}
      {confirming && (
        <Alert variant={AlertVariant.warning} title="This sends one real packet" isInline>
          <p>
            {`It runs ${what} to ${query.dst} once, from the gateway's router pod, using the address the gateway gives the VM's packets (its floating IP) when the router holds it, and the router's own address otherwise. `}
            It is recorded in the audit log with your name. Only one packet can be sent every 5 seconds, and 30 an hour.
          </p>
          <Button variant={ButtonVariant.primary} size="sm" onClick={send}>
            Send
          </Button>{' '}
          <Button variant={ButtonVariant.link} size="sm" onClick={() => setConfirming(false)}>
            Cancel
          </Button>
        </Alert>
      )}
      {error && (
        <Alert variant={AlertVariant.danger} title="The test packet was not sent" isInline>
          {error}
        </Alert>
      )}
      {probe && a && (
        <div style={{ marginTop: 8 }}>
          {!probe.sent ? (
            <Alert variant={AlertVariant.info} title="No packet was sent" isInline>
              {probe.explanation}
            </Alert>
          ) : (
            <Alert variant={a.variant} title={a.title} isInline>
              <p>
                <Label isCompact>Measured</Label> {probe.detail} ({probe.outcome}, from {probe.from}).
              </p>
              <p>{probe.explanation}.</p>
            </Alert>
          )}
          <p style={{ fontSize: '0.8rem', color: MUTED_COLOR }}>{probe.note}</p>
        </div>
      )}
    </div>
  );
};

export default ProbePanel;
