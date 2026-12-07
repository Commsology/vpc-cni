import React from 'react';
import { Tooltip } from '@patternfly/react-core';
import { OutlinedQuestionCircleIcon } from '@patternfly/react-icons';
import { terminology } from './terminology';

// InfoTip shows a label followed by an (i) icon whose tooltip explains the term.
// Pulls copy from the terminology dictionary via `term`, or takes explicit
// label/help props.
export const InfoTip: React.FC<{ term?: string; label?: string; help?: string }> = ({ term, label, help }) => {
  const entry = term ? terminology[term] : undefined;
  const text = help ?? entry?.help ?? '';
  const displayLabel = label ?? entry?.label ?? term ?? '';
  return (
    <span>
      {displayLabel}{' '}
      <Tooltip content={text}>
        <OutlinedQuestionCircleIcon style={{ cursor: 'help', color: 'var(--pf-v5-global--Color--200)' }} />
      </Tooltip>
    </span>
  );
};

export default InfoTip;
