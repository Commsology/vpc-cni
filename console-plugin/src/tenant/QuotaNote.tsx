import React from 'react';
import { Text, TextVariants } from '@patternfly/react-core';
import { QuotaLeft } from './scope';

interface Props {
  quota: QuotaLeft;
  /** What is counted, as it reads in a sentence: "VM", "gateway", "load balancer". */
  noun: string;
}

/** The tenant's quota for one kind, or nothing when the tenant sets none. */
const QuotaNote: React.FC<Props> = ({ quota, noun }) => {
  if (quota.limit === undefined || quota.limit === null) {
    return null;
  }
  const text =
    quota.left === 0
      ? `No ${noun} quota left (${quota.used} of ${quota.limit} used).`
      : `${noun[0].toUpperCase()}${noun.slice(1)} quota: ${quota.used} of ${quota.limit} used, ${quota.left} left.`;
  return (
    <Text component={TextVariants.small} style={{ color: 'var(--pf-v5-global--Color--200)' }}>
      {text}
    </Text>
  );
};

export default QuotaNote;
