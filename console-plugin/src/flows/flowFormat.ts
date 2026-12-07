import { FlowGap, FlowWindow } from '../api/types';

/** Bytes in decimal units: 1.2 MB, 512 B. */
export function formatBytes(n: number): string {
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let v = n;
  let i = 0;
  while (v >= 1000 && i < units.length - 1) {
    v /= 1000;
    i += 1;
  }
  const text = i === 0 ? String(Math.round(v)) : String(Math.round(v * 10) / 10);
  return `${text} ${units[i]}`;
}

/** "TCP 8080", "UDP 53", "ICMP". */
export function protoName(proto: number, servicePort: number): string {
  switch (proto) {
    case 1:
      return 'ICMP';
    case 6:
      return `TCP ${servicePort}`;
    case 17:
      return `UDP ${servicePort}`;
    default:
      return `Protocol ${proto}`;
  }
}

const GAP_REASONS: Record<string, string> = {
  'agent not ready': 'the recorder was not running',
  'no agent': 'no recorder on this worker',
  'agent sends nothing': 'the recorder sent nothing',
  'collector not running': 'the flow collector was not running',
};

export const gapReason = (reason: string): string => GAP_REASONS[reason] ?? reason;

const pad = (n: number) => String(n).padStart(2, '0');

const clockFmt = () =>
  new Intl.DateTimeFormat('en-GB', { hour: '2-digit', minute: '2-digit', hourCycle: 'h23', timeZoneName: 'short' });

/** HH:MM ZONE in the browser's local time, e.g. "14:05 CET". */
export function formatClock(iso: string): string {
  const parts = clockFmt().formatToParts(new Date(iso));
  const get = (t: string) => parts.find((p) => p.type === t)?.value ?? '';
  return `${get('hour')}:${get('minute')} ${get('timeZoneName')}`;
}

/** YYYY-MM-DD HH:MM ZONE in the browser's local time. */
export function formatDateTime(iso: string): string {
  const d = new Date(iso);
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${formatClock(iso)}`;
}

/** The browser's zone name, for labels ("CET"). */
export function localZoneName(now = new Date()): string {
  return formatClock(now.toISOString()).split(' ').slice(1).join(' ');
}

/** A datetime-local value ("2026-10-29T09:00" or with seconds) as UTC RFC 3339, or '' when not a time. */
export function localInputToUtc(v: string): string {
  const d = new Date(v);
  return Number.isNaN(d.getTime()) ? '' : d.toISOString().replace(/\.\d{3}Z$/, 'Z');
}

/** A Go zero time (0001-01-01) or empty string means "never". */
export const isSet = (iso?: string): boolean => !!iso && !iso.startsWith('0001-');

export const FLOW_OFF_CODE = 'FLOW_MONITORING_OFF';
export const FLOW_OFF_MESSAGE =
  'Flow monitoring is not switched on. An admin can turn it on with the chart value flowMonitoring.enabled.';

export interface FlowPreset {
  label: string;
  minutes?: number;
}

export const FLOW_PRESETS: FlowPreset[] = [
  { label: 'Live (last 5 minutes)' },
  { label: 'Last hour', minutes: 60 },
  { label: 'Last 24 hours', minutes: 24 * 60 },
  // 5 minutes short of 7 days, so browser clock skew cannot pass the BFF's limit.
  { label: 'Last 7 days', minutes: 7 * 24 * 60 - 5 },
];

export function presetWindow(minutes: number, now = new Date()): FlowWindow {
  const to = new Date(Math.floor(now.getTime() / 1000) * 1000);
  const from = new Date(to.getTime() - minutes * 60_000);
  const iso = (d: Date) => d.toISOString().replace(/\.\d{3}Z$/, 'Z');
  return { kind: 'range', from: iso(from), to: iso(to) };
}

/** The message under "History starts at": shown only when history starts after the window began. */
export function historyLate(historyFrom: string | undefined, windowFrom: string | undefined): boolean {
  if (!isSet(historyFrom) || !windowFrom) return false;
  return new Date(historyFrom as string).getTime() > new Date(windowFrom).getTime();
}

const DAY_MS = 24 * 3600_000;

/** True when the window is longer than 24 hours, so times need their date. */
export const isLongWindow = (from: string, to: string): boolean => new Date(to).getTime() - new Date(from).getTime() > DAY_MS;

export function gapLine(g: FlowGap, withDate = false): string {
  const t = (iso: string) => (withDate ? formatDateTime(iso) : formatClock(iso));
  return `No flow data from ${g.node} from ${t(g.from)} to ${t(g.to)}. Traffic in that time is not shown.`;
}
