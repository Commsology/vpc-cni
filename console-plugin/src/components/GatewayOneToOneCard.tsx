import React, { useState } from 'react';
import {
  Alert,
  Button,
  ButtonVariant,
  Card,
  CardBody,
  CardTitle,
  Flex,
  FlexItem,
  Modal,
  ModalVariant,
  TextInput,
} from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';
import { NetworkGateway, OneToOneRule } from '../api/types';

export interface GatewayOneToOneCardProps {
  gateway: NetworkGateway;
  /** Saves the whole list of mappings; rejects with the reason when it is refused. */
  onSave: (mappings: OneToOneRule[]) => Promise<void>;
}

const IPV4 = /^(\d{1,3})(\.\d{1,3}){3}$/;
const isIPv4 = (v: string): boolean => IPV4.test(v) && v.split('.').every((p) => Number(p) <= 255);

/**
 * One-to-one NAT: VMs that have their own public address from the gateway's
 * public address range. Renders nothing for a gateway without such a range.
 * Every change asks for a confirm, because it rebuilds the gateway pods.
 */
const GatewayOneToOneCard: React.FC<GatewayOneToOneCardProps> = ({ gateway, onSave }) => {
  const [ext, setExt] = useState('');
  const [vm, setVm] = useState('');
  const [pending, setPending] = useState<OneToOneRule[] | null>(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string>();

  const hasRange = !!gateway.uplink && (!!gateway.uplink.publicAddressRange?.enabled || !!gateway.uplink.publicAddressRange?.id || !!gateway.publicAddressRangeCIDR);
  if (!hasRange) {
    return null;
  }
  const mappings = gateway.nat?.oneToOne ?? [];
  const usedExt = mappings.map((m) => m.externalAddress);
  const usedVm = mappings.map((m) => m.internalAddress);
  const canAdd = isIPv4(ext) && isIPv4(vm) && ext !== vm && !usedExt.includes(ext) && !usedVm.includes(ext) && !usedVm.includes(vm) && !usedExt.includes(vm);
  const hasFirewall = !!gateway.firewall?.enabled && (gateway.firewall.rules?.length ?? 0) > 0;
  const refusal = gateway.conditions?.find((c) => c.type === 'Ready' && c.status === 'False' && c.message?.includes('nat.oneToOne'));

  const confirm = async () => {
    if (!pending) {
      return;
    }
    setSaving(true);
    setError(undefined);
    try {
      await onSave(pending);
      setExt('');
      setVm('');
      setPending(null);
    } catch (e) {
      setPending(null);
      setError(e instanceof Error ? e.message : 'The change was refused.');
    } finally {
      setSaving(false);
    }
  };

  const rebuildNote = gateway.highAvailabilityEnabled
    ? 'The two router pods are rebuilt one at a time, so traffic through this gateway keeps flowing.'
    : 'The router pod is recreated, so traffic through this gateway stops briefly.';

  return (
    <Card style={{ marginTop: '16px' }}>
      <CardTitle>One-to-one NAT</CardTitle>
      <CardBody>
        <p style={{ marginBottom: '12px' }}>
          Public address range: <code>{gateway.publicAddressRangeCIDR ?? 'being allocated'}</code>. A VM listed here has its own public address in and out, on every port. Other VMs share the
          gateway&apos;s address.
        </p>
        {error && <Alert isInline variant="danger" title={error} style={{ marginBottom: '12px' }} />}
        {refusal && <Alert isInline variant="danger" title="The gateway refused a mapping" style={{ marginBottom: '12px' }}>{refusal.message}</Alert>}
        {mappings.length > 0 && !hasFirewall && (
          <Alert isInline variant="warning" title="This gateway has no firewall rules" style={{ marginBottom: '12px' }}>
            A gateway without firewall rules forwards everything, so every port of a mapped VM is open to whatever the uplink security group allows. Add firewall rules for the ports you want open.
          </Alert>
        )}
        {mappings.length === 0 ? (
          <p>No VM has its own public address yet.</p>
        ) : (
          <Table aria-label="One-to-one NAT mappings" variant="compact" borders>
            <Thead>
              <Tr>
                <Th>Public address</Th>
                <Th>VM address</Th>
                <Th screenReaderText="Actions" />
              </Tr>
            </Thead>
            <Tbody>
              {mappings.map((m) => (
                <Tr key={m.externalAddress}>
                  <Td>{m.externalAddress}</Td>
                  <Td>{m.internalAddress}</Td>
                  <Td isActionCell>
                    <Button variant={ButtonVariant.link} isDanger aria-label={`Remove ${m.externalAddress}`} onClick={() => setPending(mappings.filter((x) => x !== m))}>
                      Remove
                    </Button>
                  </Td>
                </Tr>
              ))}
            </Tbody>
          </Table>
        )}
        <Flex style={{ marginTop: '16px' }} alignItems={{ default: 'alignItemsFlexEnd' }}>
          <FlexItem>
            <TextInput aria-label="Public address" placeholder="Public address" value={ext} onChange={(_e, v) => setExt(v)} />
          </FlexItem>
          <FlexItem>
            <TextInput aria-label="VM address" placeholder="VM address" value={vm} onChange={(_e, v) => setVm(v)} />
          </FlexItem>
          <FlexItem>
            <Button variant={ButtonVariant.secondary} isDisabled={!canAdd} onClick={() => setPending([...mappings, { externalAddress: ext, internalAddress: vm }])}>
              Add mapping
            </Button>
          </FlexItem>
        </Flex>
      </CardBody>
      <Modal
        variant={ModalVariant.small}
        title="Change the one-to-one NAT mappings?"
        isOpen={pending !== null}
        onClose={() => setPending(null)}
        actions={[
          <Button key="confirm" variant={ButtonVariant.primary} isLoading={saving} isDisabled={saving} onClick={confirm}>
            Confirm
          </Button>,
          <Button key="cancel" variant={ButtonVariant.link} onClick={() => setPending(null)}>
            Cancel
          </Button>,
        ]}
      >
        {rebuildNote}
      </Modal>
    </Card>
  );
};

GatewayOneToOneCard.displayName = 'GatewayOneToOneCard';

export default GatewayOneToOneCard;
