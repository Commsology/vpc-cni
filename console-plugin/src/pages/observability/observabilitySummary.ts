import { ObservabilitySummary } from '../../api/types';
import { HealthState } from '../../health/types';

// formatBps humanises a bytes-per-second rate.
export function formatBps(bps: number): string {
  const units = ['B/s', 'KB/s', 'MB/s', 'GB/s'];
  let v = bps;
  let i = 0;
  while (v >= 1000 && i < units.length - 1) {
    v /= 1000;
    i += 1;
  }
  const rounded = v >= 10 || i === 0 ? Math.round(v) : Math.round(v * 10) / 10;
  return `${rounded} ${units[i]}`;
}

// utilizationState maps a 0..1+ utilisation ratio to a health state.
export function utilizationState(pct: number): HealthState {
  if (pct >= 1) return 'attention';
  if (pct >= 0.9) return 'warning';
  return 'ready';
}

// errorRateState flags any non-zero error rate as a warning.
export function errorRateState(perSec: number): HealthState {
  return perSec > 0 ? 'warning' : 'ready';
}

export type ObservabilityView = 'no-thanos' | 'no-gateways' | 'data';

// selectView chooses which page state to render.
export function selectView(s: ObservabilitySummary): ObservabilityView {
  if (!s.thanosAvailable) return 'no-thanos';
  if (s.gatewaysReporting === 0) return 'no-gateways';
  return 'data';
}
