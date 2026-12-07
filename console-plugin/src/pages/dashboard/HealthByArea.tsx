import React from 'react';
import { Card, CardTitle, CardBody, Grid, GridItem, Flex, FlexItem, Text, TextVariants } from '@patternfly/react-core';
import { HealthBadge } from '../../health/HealthBadge';
import { AreaRollup } from './aggregate';
import { HealthState } from '../../health/types';

const ORDER: HealthState[] = ['attention', 'warning', 'working', 'ready', 'na'];

export const HealthByArea: React.FC<{ rollups: AreaRollup[] }> = ({ rollups }) => (
  <Grid hasGutter>
    {rollups.map((r) => (
      <GridItem span={3} key={r.area}>
        <Card isCompact>
          <CardTitle>{r.area}</CardTitle>
          <CardBody>
            {r.total === 0 ? (
              <Text component={TextVariants.small} style={{ color: 'var(--pf-v5-global--Color--200)' }}>None yet</Text>
            ) : (
              <Flex spaceItems={{ default: 'spaceItemsSm' }}>
                {ORDER.filter((s) => r.counts[s] > 0).map((s) => (
                  <FlexItem key={s}>
                    <HealthBadge status={{ state: s, summary: String(r.counts[s]) }} />
                  </FlexItem>
                ))}
              </Flex>
            )}
            <div style={{ marginTop: 8 }}><a href={r.href}>View all →</a></div>
          </CardBody>
        </Card>
      </GridItem>
    ))}
  </Grid>
);

export default HealthByArea;
