import React from 'react';
import { Flex, FlexItem, FormSelect, FormSelectOption, Label } from '@patternfly/react-core';
import { Tenant } from '../api/types';
import { ALL_TENANTS, setSelectedTenant } from '../tenant/scope';

interface Props {
  tenants: Tenant[];
  selected: string;
  isTenantUser: boolean;
}

// The tenant chosen here narrows every list and Topology to that tenant's
// namespaces. A platform admin can also see all tenants. A user in one tenant
// just sees which tenant it is.
const TenantSwitcher: React.FC<Props> = ({ tenants, selected, isTenantUser }) => {
  if (tenants.length === 0) {
    return null;
  }
  if (isTenantUser && tenants.length === 1) {
    return (
      <Label color="blue" isCompact>
        Tenant: {tenants[0].name} ({tenants[0].role})
      </Label>
    );
  }
  return (
    <Flex alignItems={{ default: 'alignItemsCenter' }} spaceItems={{ default: 'spaceItemsSm' }}>
      <FlexItem>
        <FormSelect
          aria-label="Tenant"
          value={selected}
          onChange={(_e, v) => setSelectedTenant(v)}
          style={{ minWidth: '14rem' }}
        >
          <FormSelectOption value={ALL_TENANTS} label={isTenantUser ? 'All my tenants' : 'All tenants'} />
          {tenants.map((t) => (
            <FormSelectOption key={t.name} value={t.name} label={t.role ? `${t.name} (${t.role})` : t.name} />
          ))}
        </FormSelect>
      </FlexItem>
    </Flex>
  );
};

export default TenantSwitcher;
