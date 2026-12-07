import React from 'react';
import {
  PageSection,
  Text,
  TextVariants,
} from '@patternfly/react-core';
import { TopologyViewer } from '../topology/TopologyViewer';
import VPCNetworkingShell from '../components/VPCNetworkingShell';

/**
 * Network Topology Page
 * Every VM and network on the cluster; selecting a VM opens its in/out path
 */
const TopologyPage: React.FC = () => {
  return (
    <VPCNetworkingShell>
      <PageSection padding={{ default: 'padding' }}>
        <Text component={TextVariants.p} style={{ color: 'var(--pf-v5-global--Color--200)' }}>
          How traffic from each VM gets in and out, and where it is blocked. Each VM card shows its way out and its way in; select a VM for every step.
        </Text>
      </PageSection>
      <PageSection isFilled padding={{ default: 'noPadding' }}>
        <TopologyViewer />
      </PageSection>
    </VPCNetworkingShell>
  );
};

export default TopologyPage;
