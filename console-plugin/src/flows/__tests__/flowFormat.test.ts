import { formatBytes, protoName, gapReason, formatClock, formatDateTime, localInputToUtc, presetWindow, FLOW_PRESETS, gapLine } from '../flowFormat';

describe('flowFormat', () => {
  it('formats bytes', () => {
    expect(formatBytes(0)).toBe('0 B');
    expect(formatBytes(512)).toBe('512 B');
    expect(formatBytes(1_200_000)).toBe('1.2 MB');
    expect(formatBytes(3_400_000_000)).toBe('3.4 GB');
  });
  it('names protocols with the service port', () => {
    expect(protoName(6, 8080)).toBe('TCP 8080');
    expect(protoName(17, 53)).toBe('UDP 53');
    expect(protoName(1, 0)).toBe('ICMP');
    expect(protoName(47, 0)).toBe('Protocol 47');
  });
  it('words the gap reasons', () => {
    expect(gapReason('agent not ready')).toBe('the recorder was not running');
    expect(gapReason('no agent')).toBe('no recorder on this worker');
    expect(gapReason('agent sends nothing')).toBe('the recorder sent nothing');
    expect(gapReason('collector not running')).toBe('the flow collector was not running');
    expect(gapReason('other')).toBe('other');
  });
  it('formats local clock time with the zone name', () => {
    expect(formatClock('2026-10-29T09:05:00Z')).toBe('10:05 CET');
    expect(formatDateTime('2026-10-29T09:05:00Z')).toBe('2026-10-29 10:05 CET');
  });
  it('converts local input to UTC, with or without seconds', () => {
    expect(localInputToUtc('2026-10-29T10:00')).toBe('2026-10-29T09:00:00Z');
    expect(localInputToUtc('2026-10-29T10:00:30')).toBe('2026-10-29T09:00:30Z');
    expect(localInputToUtc('')).toBe('');
  });
  it('asks for 7 days minus 5 minutes in the last 7 days preset', () => {
    const p = FLOW_PRESETS.find((x) => x.label === 'Last 7 days')!;
    const w = presetWindow(p.minutes!, new Date('2026-10-29T12:00:00Z'));
    expect(w).toEqual({ kind: 'range', from: '2026-10-22T12:05:00Z', to: '2026-10-29T12:00:00Z' });
  });
  it('puts the date in gap lines when asked', () => {
    const g = { node: 'w1', from: '2026-10-28T09:00:00Z', to: '2026-10-28T09:30:00Z', reason: 'no agent' };
    expect(gapLine(g, true)).toBe('No flow data from w1 from 2026-10-28 10:00 CET to 2026-10-28 10:30 CET. Traffic in that time is not shown.');
  });
});
