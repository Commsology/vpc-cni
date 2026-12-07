export type HealthState = 'ready' | 'working' | 'warning' | 'attention' | 'na';

export interface HealthStatus {
  state: HealthState;
  summary: string;      // short label shown on the badge
  reason?: string;      // why — required for 'attention' and 'na'
  nextAction?: string;  // what to do — for 'attention'
}
