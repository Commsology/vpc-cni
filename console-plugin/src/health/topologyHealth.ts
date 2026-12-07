import { HealthStatus, HealthState } from './types';

// TOPOLOGY_STATE_HEX maps each health state to the hex color used against the
// dark topology canvas. Shared by NetworkNode, GatewayNode, and VMNode so
// the palette stays in one place.
export const TOPOLOGY_STATE_HEX: Record<HealthState, string> = {
  ready: '#3e8635',
  working: '#2b9af3',
  warning: '#f0ab00',
  attention: '#c9190b',
  na: '#8a8a8a',
};

// pathStateHealth gives the badge for a state from the topology map.
// 'attention' (a blocked step) is the alarm; 'warning' means no way out to the
// internet, which can be intended; 'na' covers both "not checked" and "no VPC
// side to judge" and is shown grey.
export function pathStateHealth(state: HealthState): HealthStatus {
  switch (state) {
    case 'ready':
      return { state, summary: 'OK' };
    case 'attention':
      return {
        state,
        summary: 'Blocked',
        reason: 'A check on this path found that traffic cannot pass.',
        nextAction: 'Open the VM to see which step is blocked and why.',
      };
    case 'warning':
      return {
        state,
        summary: 'Warning',
        reason: 'Traffic can pass inside the cluster, but there is no way out to the internet. This can be intended.',
      };
    default:
      return { state: 'na', summary: 'Not checked', reason: 'This is not checked, so it is not reported as a fault.' };
  }
}

// The states the topology page names, worst first.
export const TOPOLOGY_STATE_ORDER: HealthState[] = ['attention', 'warning', 'na', 'ready'];

// stateCountsText lists each state with at least one item, worst first:
// "1 Blocked, 2 OK".
export function stateCountsText(counts: Partial<Record<HealthState, number>>): string {
  return TOPOLOGY_STATE_ORDER.filter((s) => (counts[s] ?? 0) > 0)
    .map((s) => `${counts[s]} ${pathStateHealth(s).summary}`)
    .join(', ');
}

// healthSeverity ranks a state for sorting; higher is more urgent. Used by the
// dashboard feed order and topology "focus on problems".
export function healthSeverity(state: HealthState): number {
  switch (state) {
    case 'attention': return 4;
    case 'warning': return 3;
    case 'working': return 2;
    case 'ready': return 1;
    case 'na': return 0;
  }
}
