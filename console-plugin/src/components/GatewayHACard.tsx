import React, { useState } from 'react';
import {
  Alert,
  Button,
  ButtonVariant,
  Card,
  CardBody,
  CardTitle,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Label,
  Modal,
  ModalVariant,
} from '@patternfly/react-core';
import { NetworkGateway } from '../api/types';
import { formatTimestamp } from '../utils/formatters';

export interface GatewayHACardProps {
  gateway: NetworkGateway;
  /** Asks the BFF for a planned switch; rejects with the reason when it is refused. */
  onSwitch: () => Promise<void>;
}

/**
 * The active and standby router pods of a high availability gateway, the last
 * failover, and the planned switch. Renders nothing for a gateway without HA.
 */
const GatewayHACard: React.FC<GatewayHACardProps> = ({ gateway, onSwitch }) => {
  const [confirming, setConfirming] = useState(false);
  const [switching, setSwitching] = useState(false);
  const [error, setError] = useState<string>();

  if (!gateway.highAvailabilityEnabled) {
    return null;
  }
  const ha = gateway.highAvailability;
  const members = ha?.members ?? [];
  const active = members.find((m) => m.role === 'Active');
  const standby = members.find((m) => m.role !== 'Active');
  const noStandby = !ha?.standbyReady;

  const confirm = async () => {
    setSwitching(true);
    setError(undefined);
    try {
      await onSwitch();
      setConfirming(false);
    } catch (e) {
      setConfirming(false);
      setError(e instanceof Error ? e.message : 'The switch was refused.');
    } finally {
      setSwitching(false);
    }
  };

  return (
    <Card style={{ marginBottom: '16px' }}>
      <CardTitle>High availability</CardTitle>
      <CardBody>
        {error && <Alert isInline variant="danger" title={error} style={{ marginBottom: '12px' }} />}
        <DescriptionList columnModifier={{ default: '2Col' }}>
          <DescriptionListGroup>
            <DescriptionListTerm>Active</DescriptionListTerm>
            <DescriptionListDescription>
              {active ? `Active on ${active.nodeName ?? 'unknown node'}` : 'No active member'}
            </DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>Standby</DescriptionListTerm>
            <DescriptionListDescription>
              {standby ? `${standby.role} on ${standby.nodeName ?? 'unknown node'}` : 'No standby member'}
              {noStandby && (
                <Label isCompact color="orange" style={{ marginLeft: '8px' }}>
                  No standby
                </Label>
              )}
            </DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>Last failover</DescriptionListTerm>
            <DescriptionListDescription>
              {ha?.lastFailoverTime
                ? `${formatTimestamp(ha.lastFailoverTime)} · ${ha.lastFailoverReason ?? 'unknown reason'} · ${ha.lastFailoverSeconds ?? 0} s`
                : 'None yet'}
            </DescriptionListDescription>
          </DescriptionListGroup>
        </DescriptionList>
        <Button variant={ButtonVariant.secondary} isDisabled={noStandby} onClick={() => setConfirming(true)} style={{ marginTop: '12px' }}>
          Switch active
        </Button>
      </CardBody>
      <Modal
        variant={ModalVariant.small}
        title="Switch the active member?"
        isOpen={confirming}
        onClose={() => setConfirming(false)}
        actions={[
          <Button key="confirm" variant={ButtonVariant.primary} isLoading={switching} isDisabled={switching} onClick={confirm}>
            Confirm switch
          </Button>,
          <Button key="cancel" variant={ButtonVariant.link} onClick={() => setConfirming(false)}>
            Cancel
          </Button>,
        ]}
      >
        The standby becomes the active router. Traffic through this gateway will briefly interrupt while the floating IP and routes move.
      </Modal>
    </Card>
  );
};

GatewayHACard.displayName = 'GatewayHACard';

export default GatewayHACard;
