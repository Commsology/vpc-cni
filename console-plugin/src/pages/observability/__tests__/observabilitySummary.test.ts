import { formatBps, utilizationState, errorRateState, selectView } from '../observabilitySummary';
import { ObservabilitySummary } from '../../../api/types';

const base: ObservabilitySummary = {
  thanosAvailable: true, gatewaysReporting: 1,
  throughput: { rxBps: 0, txBps: 0, rxSeries: [], txSeries: [] },
  errorRate: { rxPerSec: 0, txPerSec: 0, series: [] },
  conntrack: [], dhcp: [],
};

describe('formatBps', () => {
  it('humanises byte rates', () => {
    expect(formatBps(900)).toMatch(/B\/s/);
    expect(formatBps(4_200_000)).toMatch(/MB\/s/);
  });
});

describe('utilizationState', () => {
  it('maps utilisation to health state', () => {
    expect(utilizationState(0.5)).toBe('ready');
    expect(utilizationState(0.95)).toBe('warning');
    expect(utilizationState(1.0)).toBe('attention');
  });
});

describe('errorRateState', () => {
  it('flags any error rate as warning', () => {
    expect(errorRateState(0)).toBe('ready');
    expect(errorRateState(0.1)).toBe('warning');
  });
});

describe('selectView', () => {
  it('picks the right view', () => {
    expect(selectView({ ...base, thanosAvailable: false })).toBe('no-thanos');
    expect(selectView({ ...base, gatewaysReporting: 0 })).toBe('no-gateways');
    expect(selectView(base)).toBe('data');
  });
});
