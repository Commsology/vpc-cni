import React from 'react';
import {
  Page,
  PageSection,
  PageSectionVariants,
  Title,
  Tabs,
  Tab,
  TabTitleText,
  Flex,
  FlexItem,
} from '@patternfly/react-core';
import { useLocation, useNavigate } from 'react-router-dom-v5-compat';
import { primaryTabs, subTabs, tenantPrimaryTabs, tenantSubTabs, resolveActiveNav } from './vpcNavConfig';
import { useTenantScope } from '../tenant/scope';
import TenantSwitcher from './TenantSwitcher';

const VPCNetworkingShell: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  const location = useLocation();
  const navigate = useNavigate();

  const scope = useTenantScope();
  const tenantUser = scope.isTenantUser;
  const tabs = tenantUser ? tenantPrimaryTabs : primaryTabs;
  const subs = tenantUser ? tenantSubTabs : subTabs;
  const nav = resolveActiveNav(location.pathname, tenantUser);
  const groupSubTabs = nav.group ? subs[nav.group] : undefined;

  const handlePrimarySelect = (_event: React.MouseEvent<HTMLElement>, tabKey: string | number) => {
    const tab = tabs.find((t) => t.key === tabKey);
    if (tab) {
      navigate(tab.path);
    }
  };

  const handleSubSelect = (_event: React.MouseEvent<HTMLElement>, tabKey: string | number) => {
    const tab = groupSubTabs?.find((t) => t.key === tabKey);
    if (tab) {
      navigate(tab.path);
    }
  };

  return (
    <Page>
      <PageSection variant={PageSectionVariants.light}>
        <Flex justifyContent={{ default: 'justifyContentSpaceBetween' }} alignItems={{ default: 'alignItemsCenter' }} style={{ marginBottom: '16px' }}>
          <FlexItem>
            <Title headingLevel="h1">IBM VPC Networking</Title>
          </FlexItem>
          <FlexItem>
            <TenantSwitcher tenants={scope.tenants} selected={scope.selected} isTenantUser={tenantUser} />
          </FlexItem>
        </Flex>
        <Tabs activeKey={nav.primaryKey} onSelect={handlePrimarySelect} isOverflowHorizontal={{ showTabCount: true, defaultTitleText: 'More' }}>
          {tabs.map((tab) => (
            <Tab
              key={tab.key}
              eventKey={tab.key}
              title={<TabTitleText>{tab.label}</TabTitleText>}
            />
          ))}
        </Tabs>
        {groupSubTabs && (
          <Tabs activeKey={nav.subKey} onSelect={handleSubSelect} style={{ marginTop: '8px' }}>
            {groupSubTabs.map((tab) => (
              <Tab
                key={tab.key}
                eventKey={tab.key}
                title={<TabTitleText>{tab.label}</TabTitleText>}
              />
            ))}
          </Tabs>
        )}
      </PageSection>
      {children}
    </Page>
  );
};

export default VPCNetworkingShell;
