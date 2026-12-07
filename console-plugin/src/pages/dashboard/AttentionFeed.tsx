import React from 'react';
import { Card, CardTitle, CardBody, Flex, FlexItem, Text, TextVariants, Split, SplitItem } from '@patternfly/react-core';
import { CheckCircleIcon } from '@patternfly/react-icons';
import { HealthBadge } from '../../health/HealthBadge';
import { FeedItem } from './aggregate';

export const AttentionFeed: React.FC<{ items: FeedItem[] }> = ({ items }) => {
  if (items.length === 0) {
    return (
      <Card isCompact>
        <CardBody>
          <Flex alignItems={{ default: 'alignItemsCenter' }} spaceItems={{ default: 'spaceItemsSm' }}>
            <FlexItem><CheckCircleIcon color="var(--pf-v5-global--success-color--100)" /></FlexItem>
            <FlexItem><Text component={TextVariants.p}>Everything is healthy — nothing needs your attention.</Text></FlexItem>
          </Flex>
        </CardBody>
      </Card>
    );
  }
  return (
    <Card isCompact>
      <CardTitle>Needs attention ({items.length})</CardTitle>
      <CardBody>
        {items.map((item) => (
          <Split key={item.id} hasGutter style={{ padding: '6px 0', borderBottom: '1px solid var(--pf-v5-global--BorderColor--100)' }}>
            <SplitItem><HealthBadge status={item.health} /></SplitItem>
            <SplitItem isFilled>
              <a href={item.href}>{item.name}</a>
              <Text component={TextVariants.small} style={{ marginLeft: 8, color: 'var(--pf-v5-global--Color--200)' }}>{item.kind}</Text>
            </SplitItem>
            {item.topologyId && (
              <SplitItem><a href={`/vpc-networking/topology?focus=${encodeURIComponent(item.topologyId)}`}>View in topology →</a></SplitItem>
            )}
          </Split>
        ))}
      </CardBody>
    </Card>
  );
};

export default AttentionFeed;
