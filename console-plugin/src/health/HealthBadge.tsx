import React from 'react';
import { Label, Popover } from '@patternfly/react-core';
import { CheckCircleIcon, InProgressIcon, ExclamationCircleIcon, ExclamationTriangleIcon } from '@patternfly/react-icons';
import { HealthStatus, HealthState } from './types';

const stateConfig: Record<HealthState, { color: 'green' | 'blue' | 'gold' | 'red' | 'grey'; icon?: React.ReactNode }> = {
  ready: { color: 'green', icon: <CheckCircleIcon /> },
  working: { color: 'blue', icon: <InProgressIcon /> },
  warning: { color: 'gold', icon: <ExclamationTriangleIcon /> },
  attention: { color: 'red', icon: <ExclamationCircleIcon /> },
  na: { color: 'grey' },
};

export const HealthBadge: React.FC<{ status: HealthStatus }> = ({ status }) => {
  const cfg = stateConfig[status.state];
  const hasDetail = Boolean(status.reason || status.nextAction);
  const label = (
    <Label color={cfg.color} icon={cfg.icon} style={hasDetail ? { cursor: 'pointer' } : undefined}>
      {status.summary}
    </Label>
  );
  if (!hasDetail) {
    return label;
  }
  return (
    <Popover
      headerContent={status.summary}
      bodyContent={
        <div>
          {status.reason && (
            <p><strong>What this means:</strong> {status.reason}</p>
          )}
          {status.nextAction && (
            <p style={{ marginTop: '8px' }}><strong>What to do:</strong> {status.nextAction}</p>
          )}
        </div>
      }
    >
      {label}
    </Popover>
  );
};

export default HealthBadge;
