import React from 'react';
import { Alert, AlertVariant, Label } from '@patternfly/react-core';
import { TraceDecision, TraceflowHop, TraceflowResult, TraceVerdict } from '../api/types';

const VERDICT: Record<TraceVerdict, { title: string; variant: AlertVariant; detail: string }> = {
  allowed: { title: 'Allowed', variant: AlertVariant.success, detail: 'Every rule on the path allows this packet.' },
  blocked: { title: 'Blocked', variant: AlertVariant.danger, detail: 'A rule on the path stops this packet.' },
  'cannot-tell': {
    title: 'Cannot tell',
    variant: AlertVariant.warning,
    detail: 'Nothing on the checked path blocks it, but part of the path could not be checked.',
  },
};

/** The decision as a symbol with its words for screen readers; never colour alone. */
const MARK: Record<TraceDecision, { symbol: string; label: string }> = {
  allow: { symbol: '✓', label: 'allowed' },
  forward: { symbol: '✓', label: 'forwarded' },
  deny: { symbol: '✗', label: 'denied' },
  'not-checked': { symbol: '—', label: 'not checked' },
};

const DANGER_COLOR = 'var(--pf-v5-global--danger-color--100)';
const MUTED_COLOR = 'var(--pf-v5-global--Color--200)';

const isConsolePath = (link: string) => link.startsWith('/') && link[1] !== '/' && link[1] !== '\\';

const HopRow: React.FC<{ hop: TraceflowHop; first: boolean }> = ({ hop, first }) => {
  const mark = MARK[hop.decision] ?? MARK['not-checked'];
  const reply = hop.direction === 'reply';
  return (
    <li
      data-first-block={first ? 'true' : undefined}
      data-reply={reply ? 'true' : undefined}
      style={{
        display: 'flex',
        gap: 12,
        alignItems: 'baseline',
        padding: '4px 0',
        marginLeft: reply ? 24 : 0,
        fontWeight: first ? 600 : undefined,
        color: first ? DANGER_COLOR : undefined,
      }}
    >
      <span aria-label={mark.label} style={{ width: 16 }}>
        {mark.symbol}
      </span>
      <span style={{ minWidth: 72, color: MUTED_COLOR }}>{hop.layer.toUpperCase()}</span>
      <span style={{ minWidth: 160 }}>
        {hop.link && isConsolePath(hop.link) ? <a href={hop.link}>{hop.name}</a> : hop.name}
      </span>
      <span style={{ flex: 1 }}>{first ? `Stopped here: ${hop.reason}` : hop.reason}</span>
      <Label isCompact>Simulated</Label>
    </li>
  );
};

/** The answer of a trace: a verdict, then every hop in path order. */
const TraceResult: React.FC<{ result: TraceflowResult }> = ({ result }) => {
  const v = VERDICT[result.verdict] ?? VERDICT['cannot-tell'];
  const at = new Date(result.vpcDataAt);
  return (
    <div style={{ marginTop: 12 }}>
      <Alert variant={v.variant} title={v.title} isInline>
        {v.detail} Path: {result.path}.
      </Alert>
      <ol style={{ listStyle: 'none', padding: 0, marginTop: 8 }}>
        {result.hops.map((h, i) => (
          <HopRow key={`${h.kind}-${h.direction}-${i}`} hop={h} first={i === result.firstBlock} />
        ))}
      </ol>
      {!isNaN(at.getTime()) && (
        <p style={{ fontSize: '0.8rem', color: MUTED_COLOR }}>{`VPC data as of ${at.toLocaleTimeString('en-GB')}`}</p>
      )}
    </div>
  );
};

export default TraceResult;
