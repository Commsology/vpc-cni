import { Edge } from 'reactflow';
import { HealthState } from '../health/types';

// ── Tiered layout edges ──

const TIER_EDGE_NEUTRAL = '#4a6785';
const TIER_EDGE_STATE_HEX: Partial<Record<HealthState, string>> = {
  warning: '#f0ab00',
  attention: '#c9190b',
};

/**
 * Single edge factory for the tiered layout. All relationships render as
 * neutral orthogonal connectors; unhealthy relationships tint amber/red.
 * No handle ids — each tiered node exposes exactly one hidden target handle
 * (top) and at most one hidden source handle (bottom), so React Flow
 * resolves them automatically.
 */
export const createTierEdge = (id: string, source: string, target: string, state?: HealthState): Edge => {
  const tint = state ? TIER_EDGE_STATE_HEX[state] : undefined;
  return {
    id,
    source,
    target,
    type: 'smoothstep',
    style: { stroke: tint ?? TIER_EDGE_NEUTRAL, strokeWidth: tint ? 2 : 1.5 },
    data: { edgeType: 'tier' },
  };
};
