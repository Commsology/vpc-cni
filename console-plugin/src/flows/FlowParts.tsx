import React, { useCallback, useEffect, useRef, useState } from 'react';
import { Alert, Button, TextInput, ToggleGroup, ToggleGroupItem } from '@patternfly/react-core';
import { apiClient } from '../api/client';
import { ApiResponse, FlowGap, FlowStatus, FlowWindow } from '../api/types';
import {
  FLOW_OFF_CODE,
  FLOW_OFF_MESSAGE,
  FLOW_PRESETS,
  formatDateTime,
  gapLine,
  gapReason,
  historyLate,
  isLongWindow,
  localInputToUtc,
  localZoneName,
  presetWindow,
} from './flowFormat';

export const POLL_MS = 30_000;
const LIVE = 'Live (last 5 minutes)';
const CUSTOM = 'Custom';

/** The window picker. Live starts the 30 second refresh; the others load once. */
export const FlowWindowPicker: React.FC<{ onChange: (w: FlowWindow) => void }> = ({ onChange }) => {
  const [selected, setSelected] = useState(LIVE);
  const [from, setFrom] = useState('');
  const [to, setTo] = useState('');

  const pick = (label: string) => {
    setSelected(label);
    const preset = FLOW_PRESETS.find((p) => p.label === label);
    if (!preset) return;
    onChange(preset.minutes === undefined ? { kind: 'live' } : presetWindow(preset.minutes));
  };

  // Custom times are typed in the browser's local time and sent as UTC.
  const fromUtc = localInputToUtc(from);
  const toUtc = localInputToUtc(to);
  const valid = fromUtc !== '' && toUtc !== '' && new Date(fromUtc) < new Date(toUtc);
  const zone = localZoneName();

  return (
    <div style={{ marginBottom: 12 }}>
      <ToggleGroup aria-label="Time window">
        {[...FLOW_PRESETS.map((p) => p.label), CUSTOM].map((label) => (
          <ToggleGroupItem key={label} text={label} buttonId={`flow-window-${label}`} isSelected={selected === label} onChange={() => pick(label)} />
        ))}
      </ToggleGroup>
      {selected === CUSTOM && (
        <div style={{ display: 'flex', gap: 8, alignItems: 'center', marginTop: 8 }}>
          <TextInput type="datetime-local" aria-label={`From (${zone})`} value={from} onChange={(_e, v) => setFrom(v)} style={{ maxWidth: 220 }} />
          <span>to</span>
          <TextInput type="datetime-local" aria-label={`To (${zone})`} value={to} onChange={(_e, v) => setTo(v)} style={{ maxWidth: 220 }} />
          <span>{zone}, at most 7 days</span>
          <Button variant="secondary" isDisabled={!valid} onClick={() => onChange({ kind: 'range', from: fromUtc, to: toUtc })}>
            Show
          </Button>
        </div>
      )}
    </div>
  );
};

export interface FlowLoad<T> {
  data?: T;
  error?: { code: string; message: string };
  loading: boolean;
}

/** Loads on every window change; polls every 30 seconds while the window is live. */
export function useFlowData<T>(fetcher: (w: FlowWindow) => Promise<ApiResponse<T>>, win: FlowWindow, deps: unknown[]): FlowLoad<T> {
  const [state, setState] = useState<FlowLoad<T>>({ loading: true });
  const fetchRef = useRef(fetcher);
  fetchRef.current = fetcher;
  const live = win.kind === 'live';
  const from = win.kind === 'range' ? win.from : '';
  const to = win.kind === 'range' ? win.to : '';

  const load = useCallback(async (cancelled: { current: boolean }): Promise<boolean> => {
    const w: FlowWindow = live ? { kind: 'live' } : { kind: 'range', from, to };
    const resp = await fetchRef.current(w);
    if (cancelled.current) return false;
    setState(resp.error ? { error: resp.error, loading: false } : { data: resp.data, loading: false });
    return !resp.error || resp.error.code !== FLOW_OFF_CODE;
  }, [live, from, to]);

  useEffect(() => {
    const cancelled = { current: false };
    let timer: ReturnType<typeof setInterval> | undefined;
    // A new window starts empty: old rows must never sit under its notices.
    setState({ loading: true });
    load(cancelled).then((keepGoing) => {
      if (cancelled.current || !live || !keepGoing) return;
      timer = setInterval(() => {
        if (!cancelled.current) load(cancelled);
      }, POLL_MS);
    });
    return () => {
      cancelled.current = true;
      if (timer) clearInterval(timer);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [load, live, ...deps]);

  return state;
}

export const FlowError: React.FC<{ error: { code: string; message: string } }> = ({ error }) =>
  error.code === FLOW_OFF_CODE ? (
    <Alert variant="info" isInline title={FLOW_OFF_MESSAGE} />
  ) : (
    <Alert variant="danger" isInline title="Could not load flow data">
      {error.message}
    </Alert>
  );

/** Missing data is never shown as quiet traffic: gaps, late history and damaged records are said out loud. */
export const FlowNotices: React.FC<{
  gaps?: FlowGap[];
  historyFrom?: string;
  windowFrom: string;
  windowTo?: string;
  repairedHours?: string[];
}> = ({ gaps, historyFrom, windowFrom, windowTo, repairedHours }) => {
  const withDate = windowTo !== undefined && isLongWindow(windowFrom, windowTo);
  return (
  <>
    {(gaps ?? []).length > 0 && (
      <Alert variant="warning" isInline title="Some traffic is missing" style={{ marginBottom: 8 }}>
        {(gaps ?? []).map((g) => (
          <div key={`${g.node}-${g.from}-${g.to}`} style={{ marginBottom: 4 }}>
            <div>{gapLine(g, withDate)}</div>
            <div>{`Reason: ${gapReason(g.reason)}`}</div>
          </div>
        ))}
      </Alert>
    )}
    {historyLate(historyFrom, windowFrom) && (
      <p style={{ marginBottom: 8 }}>{`History starts at ${formatDateTime(historyFrom as string)}.`}</p>
    )}
    {(repairedHours ?? []).length > 0 && (
      <p style={{ marginBottom: 8 }}>
        {`Some records from ${(repairedHours ?? []).map(formatDateTime).join(', ')} were damaged and are missing.`}
      </p>
    )}
  </>
  );
};

/** The collector's status, loaded with the section and refreshed with its live poll. */
export function useFlowStatus(win: FlowWindow): FlowLoad<FlowStatus> {
  return useFlowData<FlowStatus>(() => apiClient.flowsStatus(), win, []);
}

export const STORE_WARNING = 'Flow history could not be saved completely. Some traffic may be missing.';
export const STATUS_UNREADABLE = 'Flow monitoring status could not be read.';

/** Warnings from the collector's status that apply to every flow view. */
export const FlowStatusNotices: React.FC<{ status: FlowLoad<FlowStatus> }> = ({ status }) => {
  if (status.error) {
    return status.error.code === FLOW_OFF_CODE ? null : (
      <Alert variant="warning" isInline isPlain title={STATUS_UNREADABLE} style={{ marginBottom: 8 }} />
    );
  }
  const s = status.data;
  if (!s) return null;
  const lines: string[] = [];
  if ((s.storeDropped ?? 0) > 0 || s.storeError || s.coverageError) lines.push(STORE_WARNING);
  Object.entries(s.agentDroppedFlows ?? {})
    .filter(([, n]) => n > 0)
    .sort(([a], [b]) => a.localeCompare(b))
    .forEach(([node]) => lines.push(`The recorder on ${node} could not keep up and missed some connections.`));
  Object.entries(s.agentMetricsErrors ?? {})
    .sort(([a], [b]) => a.localeCompare(b))
    .forEach(([node, why]) => lines.push(`The recorder on ${node} could not be checked for missed connections: ${why}`));
  (s.vmAddressInInternalRanges ?? []).forEach((entry) => {
    const [vm, addr] = entry.split(' ');
    lines.push(`VM ${vm} has the address ${addr}, inside the cluster's internal ranges, so its traffic with other internal addresses is not recorded.`);
  });
  if (lines.length === 0) return null;
  return (
    <Alert variant="warning" isInline title={lines.length === 1 ? lines[0] : 'Flow monitoring warnings'} style={{ marginBottom: 8 }}>
      {lines.length > 1 && lines.map((l) => <div key={l}>{l}</div>)}
    </Alert>
  );
};

/** The start of the window the user asked for, for the "history starts later" check. */
export function askedFrom(win: FlowWindow, responseFrom?: string): string {
  if (responseFrom) return responseFrom;
  return win.kind === 'range' ? win.from : new Date(Date.now() - 5 * 60_000).toISOString();
}

export function askedTo(win: FlowWindow, responseTo?: string): string {
  if (responseTo) return responseTo;
  return win.kind === 'range' ? win.to : new Date().toISOString();
}
