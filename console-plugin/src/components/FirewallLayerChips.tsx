import React from 'react';
import { Label } from '@patternfly/react-core';
import { FWLayerStatus } from '../api/types';

export const ENFORCED = 'Enforced';
const PENDING = 'Pending';

const LAYER_COLOR: Record<string, 'blue' | 'green'> = { OVN: 'blue', 'VPC SG': 'green' };

// A rule is enforced nowhere when no layer reports Enforced. That includes a
// rule whose status has not been written yet.
export const enforcedLayers = (layers?: FWLayerStatus[]): FWLayerStatus[] =>
  (layers || []).filter((l) => l.state === ENFORCED);

export const isEnforcedNowhere = (layers?: FWLayerStatus[]): boolean => enforcedLayers(layers).length === 0;

// Partly enforced: some layer enforces the rule and another requested layer does not.
export const isPartlyEnforced = (layers?: FWLayerStatus[]): boolean =>
  !isEnforcedNowhere(layers) && (layers || []).some((l) => l.state !== ENFORCED);

// The reasons to show in the None chip: the reason of each layer that is not
// enforcing, or the policy problem when the layers give none.
export const noneReasons = (layers?: FWLayerStatus[], problem?: string): string[] => {
  const reasons = (layers || []).filter((l) => l.reason).map((l) => `${l.layer}: ${l.reason}`);
  if (reasons.length > 0) return reasons;
  if (problem) return [problem];
  return ['The operator has not reported this rule yet'];
};

// Why a rule is not (yet) in force, other than a fault.
export type RuleOff = 'suspended' | 'off' | 'pending' | null;

interface RuleLike {
  rule: string;
  suspended: boolean;
  disabled: boolean;
  running: boolean;
  layers?: FWLayerStatus[];
  problem?: string;
}

export const ruleOff = (r: { suspended: boolean; disabled: boolean; running: boolean; layers?: FWLayerStatus[] }): RuleOff => {
  if (r.suspended) return 'suspended';
  if (r.disabled) return 'off';
  if (r.running && (r.layers || []).length === 0) return 'pending';
  return null;
};

// A rule the operator does not run, though nothing switched it off: its
// policy is invalid or lost a tie. Any layers it still carries are stale.
export const notRunning = (r: RuleLike): boolean => !r.suspended && !r.disabled && !r.running;

// A rule enforced nowhere: it does not run, or it runs and no layer reports
// Enforced. A default-action row has no layers by design, so only the first applies.
export const enforcedNowhere = (r: RuleLike): boolean => {
  if (notRunning(r)) return true;
  if (r.rule === '' || ruleOff(r) !== null) return false;
  return isEnforcedNowhere(r.layers);
};

// The layers to show for a row. A rule that does not run keeps only the
// layers that say why; an Enforced layer on it is stale and is dropped.
export const shownLayers = (r: RuleLike): FWLayerStatus[] =>
  notRunning(r) ? (r.layers || []).filter((l) => l.state !== ENFORCED) : r.layers || [];

const OFF_LABEL: Record<string, string> = { suspended: 'Suspended', off: 'Off', pending: 'Pending' };

interface Props {
  layers?: FWLayerStatus[];
  problem?: string;
  off?: RuleOff;
  onSelect: () => void;
}

const FirewallLayerChips: React.FC<Props> = ({ layers, problem, off, onSelect }) => {
  if (off) {
    return (
      <>
        <Label color="grey" onClick={onSelect} style={{ cursor: 'pointer' }}>
          {OFF_LABEL[off]}
        </Label>
        {off === 'pending' && (
          <div style={{ fontSize: 'var(--pf-v5-global--FontSize--sm)' }}>The operator has not reported this rule yet</div>
        )}
      </>
    );
  }
  const enforced = enforcedLayers(layers);
  if (enforced.length === 0) {
    const reasons = noneReasons(layers, problem);
    return (
      <>
        <Label color="red" onClick={onSelect} style={{ cursor: 'pointer' }}>
          None
        </Label>
        <div style={{ color: 'var(--pf-v5-global--danger-color--100)', fontSize: 'var(--pf-v5-global--FontSize--sm)' }}>
          {reasons.join('; ')}
        </div>
      </>
    );
  }
  // Enforced layers in their colour; a requested layer that is not enforced
  // stays visible next to them: red when it cannot be, outlined grey while pending.
  return (
    <>
      {(layers || []).map((l) => (
        <Label
          key={l.layer}
          color={l.state === ENFORCED ? LAYER_COLOR[l.layer] || 'grey' : l.state === PENDING ? 'grey' : 'red'}
          variant={l.state === PENDING ? 'outline' : 'filled'}
          onClick={onSelect}
          style={{ cursor: 'pointer', marginRight: 4 }}
        >
          {l.layer}
        </Label>
      ))}
    </>
  );
};

export default FirewallLayerChips;
