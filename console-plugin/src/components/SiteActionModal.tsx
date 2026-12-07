import React, { useState } from 'react';
import { Alert, Button, Form, FormGroup, Modal, ModalVariant, Text, TextInput, TextVariants } from '@patternfly/react-core';
import { apiClient } from '../api/client';

export interface SiteActionModalProps {
  isOpen: boolean;
  /** spec.name: what the admin must type. */
  siteName: string;
  /** metadata.name: the object the BFF changes. */
  objectName: string;
  action: 'activate' | 'deactivate';
  onClose: () => void;
  onDone: () => void;
}

const GIT_NOTE =
  'Git holds the site state. If a GitOps tool manages this object, set the same state in Git with an epoch at least as high as the one shown here, or the site blocks.';

/** Asks the admin to type the site name before it activates or stands down a site. */
const SiteActionModal: React.FC<SiteActionModalProps> = ({ isOpen, siteName, objectName, action, onClose, onDone }) => {
  const [typed, setTyped] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const label = action === 'activate' ? `Activate ${siteName}` : `Make ${siteName} Standby`;

  const close = () => {
    setTyped('');
    setError('');
    onClose();
  };

  const confirm = async () => {
    setBusy(true);
    setError('');
    const call = action === 'activate' ? apiClient.activateSite : apiClient.deactivateSite;
    const resp = await call.call(apiClient, objectName, typed);
    setBusy(false);
    if (resp.error) {
      setError(resp.error.code === 'SITE_UPDATE_FORBIDDEN' ? 'You need the right to update VPCSite objects.' : resp.error.message);
      return;
    }
    setTyped('');
    onDone();
  };

  return (
    <Modal
      variant={ModalVariant.small}
      title={action === 'activate' ? 'Activate this site' : 'Make this site Standby'}
      isOpen={isOpen}
      onClose={close}
      actions={[
        <Button key="confirm" variant="danger" onClick={confirm} isDisabled={busy || typed !== siteName} isLoading={busy}>
          {label}
        </Button>,
        <Button key="cancel" variant="link" onClick={close}>
          Cancel
        </Button>,
      ]}
    >
      <Text component={TextVariants.p}>
        {action === 'activate'
          ? `Site ${siteName} takes the shared ranges from the other site, and its gateways go live. The epoch rises by one.`
          : `Site ${siteName} gives up the shared ranges, and its gateways hold back. The epoch rises by one.`}
      </Text>
      <Text component={TextVariants.p} style={{ marginTop: '8px' }}>
        {GIT_NOTE}
      </Text>
      <Form style={{ marginTop: '16px' }} onSubmit={(e) => e.preventDefault()}>
        <FormGroup label="Site name" fieldId="site-confirm" isRequired>
          <TextInput id="site-confirm" aria-label="Site name" value={typed} onChange={(_e, v) => setTyped(v)} />
        </FormGroup>
      </Form>
      {error && (
        <Alert variant="danger" isInline title={error} style={{ marginTop: '16px' }} />
      )}
    </Modal>
  );
};

export default SiteActionModal;
