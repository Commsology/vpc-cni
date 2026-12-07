import React from 'react';
import {
  DrawerPanelContent,
  DrawerHead,
  DrawerActions,
  DrawerCloseButton,
  DescriptionList,
  DescriptionListGroup,
  DescriptionListTerm,
  DescriptionListDescription,
  Text,
  Title,
} from '@patternfly/react-core';
import { Link } from 'react-router-dom-v5-compat';
import { FWLayerStatus } from '../api/types';
import { noneReasons } from './FirewallLayerChips';

export interface PanelState {
  title: string;
  layers: FWLayerStatus[];
  problem?: string;
  // Kind of each generated object, by name; a name not listed is a MultiNetworkPolicy.
  objectKinds?: Record<string, string>;
}

const objectLink = (layer: string, name: string, kind?: string) => {
  // Generated object names carry no namespace, so OVN objects link to a list:
  // a NetworkPolicy to the console's NetworkPolicy list, filtered by name.
  if (layer === 'OVN' && kind === 'NetworkPolicy') {
    return <Link to={`/k8s/all-namespaces/networking.k8s.io~v1~NetworkPolicy?name=${encodeURIComponent(name)}`}>{name}</Link>;
  }
  if (layer === 'OVN') return <Link to="/vpc-networking/ovn-policies">{name}</Link>;
  if (layer === 'VPC SG') return <Link to={`/vpc-networking/security-groups/${name}`}>{name}</Link>;
  return <span>{name}</span>;
};

// The side panel that shows, per layer, whether a rule is enforced and why not.
const FirewallLayerPanel: React.FC<{ panel: PanelState | null; onClose: () => void }> = ({ panel, onClose }) => (
  <DrawerPanelContent data-testid="layer-panel">
    <DrawerHead>
      <Title headingLevel="h2" size="lg">
        {panel?.title}
      </Title>
      <DrawerActions>
        <DrawerCloseButton onClick={onClose} />
      </DrawerActions>
    </DrawerHead>
    <div style={{ padding: '0 24px 24px' }}>
      {panel?.layers.length === 0 && <Text>{noneReasons([], panel.problem).join('; ')}</Text>}
      {panel?.layers.map((l) => (
        <DescriptionList key={l.layer} style={{ marginBottom: 16 }}>
          <DescriptionListGroup>
            <DescriptionListTerm>Layer</DescriptionListTerm>
            <DescriptionListDescription>{l.layer}</DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>State</DescriptionListTerm>
            <DescriptionListDescription>{l.state}</DescriptionListDescription>
          </DescriptionListGroup>
          {l.reason && (
            <DescriptionListGroup>
              <DescriptionListTerm>Reason</DescriptionListTerm>
              <DescriptionListDescription>{l.reason}</DescriptionListDescription>
            </DescriptionListGroup>
          )}
          <DescriptionListGroup>
            <DescriptionListTerm>Generated objects</DescriptionListTerm>
            <DescriptionListDescription>
              {(l.objects || []).length === 0
                ? 'None'
                : (l.objects || []).map((o) => (
                    <div key={o}>
                      {objectLink(l.layer, o, panel?.objectKinds?.[o])}
                      {l.layer === 'OVN' && ` (${panel?.objectKinds?.[o] || 'MultiNetworkPolicy'})`}
                    </div>
                  ))}
            </DescriptionListDescription>
          </DescriptionListGroup>
        </DescriptionList>
      ))}
      {panel?.problem && panel.layers.length > 0 && <Text>Policy problem: {panel.problem}</Text>}
    </div>
  </DrawerPanelContent>
);

export default FirewallLayerPanel;
