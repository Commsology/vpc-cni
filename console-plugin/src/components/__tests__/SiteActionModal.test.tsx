import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import SiteActionModal from '../SiteActionModal';
import { apiClient } from '../../api/client';

jest.mock('../../api/client', () => ({ apiClient: { activateSite: jest.fn(), deactivateSite: jest.fn() } }));

const activate = apiClient.activateSite as jest.Mock;

function open(onDone = jest.fn()) {
  render(<SiteActionModal isOpen siteName="dr" objectName="dr" action="activate" onClose={jest.fn()} onDone={onDone} />);
  return onDone;
}

describe('SiteActionModal', () => {
  beforeEach(() => activate.mockReset());

  it('keeps the button off until the site name is typed exactly', () => {
    open();
    const button = screen.getByRole('button', { name: 'Activate dr' });
    expect(button).toBeDisabled();
    fireEvent.change(screen.getByLabelText('Site name'), { target: { value: 'DR' } });
    expect(button).toBeDisabled();
    fireEvent.change(screen.getByLabelText('Site name'), { target: { value: 'dr' } });
    expect(button).toBeEnabled();
  });

  it('says that Git holds the site state', () => {
    open();
    expect(
      screen.getByText('Git holds the site state. If a GitOps tool manages this object, set the same state in Git with an epoch at least as high as the one shown here, or the site blocks.'),
    ).toBeInTheDocument();
  });

  it('activates with the typed name', async () => {
    activate.mockResolvedValue({ data: {} });
    const onDone = open();
    fireEvent.change(screen.getByLabelText('Site name'), { target: { value: 'dr' } });
    fireEvent.click(screen.getByRole('button', { name: 'Activate dr' }));
    await waitFor(() => expect(onDone).toHaveBeenCalled());
    expect(activate).toHaveBeenCalledWith('dr', 'dr');
  });

  it('explains a missing right to change sites in plain words', async () => {
    activate.mockResolvedValue({ error: { code: 'SITE_UPDATE_FORBIDDEN', message: 'forbidden', status: 403 } });
    open();
    fireEvent.change(screen.getByLabelText('Site name'), { target: { value: 'dr' } });
    fireEvent.click(screen.getByRole('button', { name: 'Activate dr' }));
    expect(await screen.findByText('You need the right to update VPCSite objects.')).toBeInTheDocument();
  });

  it('shows any other 403 as the server says it', async () => {
    activate.mockResolvedValue({ error: { code: 'FORBIDDEN', message: 'you are not a console admin', status: 403 } });
    open();
    fireEvent.change(screen.getByLabelText('Site name'), { target: { value: 'dr' } });
    fireEvent.click(screen.getByRole('button', { name: 'Activate dr' }));
    expect(await screen.findByText('you are not a console admin')).toBeInTheDocument();
  });
});
