import React from 'react';
import { HealthBadge } from './HealthBadge';

// FieldValue renders a real value, or a fallback badge when the value is absent —
// so a table/detail never shows a bare "—". Absent + working => "Working on it…";
// otherwise a grey N/A badge carrying naReason.
export const FieldValue: React.FC<{
  value?: React.ReactNode;
  naReason?: string;
  working?: boolean;
}> = ({ value, naReason, working }) => {
  if (value !== undefined && value !== null && value !== '') {
    return <>{value}</>;
  }
  if (working) {
    return <HealthBadge status={{ state: 'working', summary: 'Working on it…' }} />;
  }
  return <HealthBadge status={{ state: 'na', summary: 'N/A', reason: naReason }} />;
};

export default FieldValue;
