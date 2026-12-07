import React from 'react';
import { ExpandableSection } from '@patternfly/react-core';

// DetailsDisclosure hides raw/advanced fields behind a collapsed-by-default
// expander so primary views stay clean.
export const DetailsDisclosure: React.FC<{ title?: string; children: React.ReactNode }> = ({
  title = 'Advanced details',
  children,
}) => {
  const [expanded, setExpanded] = React.useState(false);
  return (
    <ExpandableSection
      toggleText={title}
      isExpanded={expanded}
      onToggle={(_event, isExpanded) => setExpanded(isExpanded)}
    >
      {children}
    </ExpandableSection>
  );
};

export default DetailsDisclosure;
