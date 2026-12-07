import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import CreateFloatingIPModal from '../CreateFloatingIPModal';

const createFloatingIP = jest.fn().mockResolvedValue({ data: {} });
jest.mock('../../api/client', () => ({ apiClient: { createFloatingIP: (...a: unknown[]) => createFloatingIP(...a) } }));

let tenants: any[] | null = [];
jest.mock('../../api/hooks', () => ({
  useZones: () => ({ zones: [{ name: 'eu-de-3' }] }),
  useTenants: () => ({ tenants, loading: false, error: null }),
}));

beforeEach(() => {
  createFloatingIP.mockClear();
  tenants = [{ name: 'payments', namespaces: [], allow: {}, quota: {}, used: {}, headroom: {}, conditions: [], dryRun: false }];
});

const fill = () => {
  fireEvent.change(screen.getByLabelText(/Name/), { target: { value: 'mine' } });
  fireEvent.change(screen.getByLabelText(/Zone/), { target: { value: 'eu-de-3' } });
};

describe('CreateFloatingIPModal tenant choice', () => {
  it('sends no tenant by default (platform)', async () => {
    render(<CreateFloatingIPModal isOpen onClose={jest.fn()} onCreated={jest.fn()} />);
    fill();
    fireEvent.click(screen.getByRole('button', { name: /Reserve/ }));
    await waitFor(() => expect(createFloatingIP).toHaveBeenCalled());
    expect(createFloatingIP.mock.calls[0][0].tenant).toBeUndefined();
  });

  it('sends the chosen tenant', async () => {
    render(<CreateFloatingIPModal isOpen onClose={jest.fn()} onCreated={jest.fn()} />);
    fill();
    fireEvent.change(screen.getByLabelText(/Tenant/), { target: { value: 'payments' } });
    fireEvent.click(screen.getByRole('button', { name: /Reserve/ }));
    await waitFor(() => expect(createFloatingIP).toHaveBeenCalled());
    expect(createFloatingIP.mock.calls[0][0]).toMatchObject({ name: 'mine', zone: 'eu-de-3', tenant: 'payments' });
  });

  it('hides the tenant choice when there are no tenants', () => {
    tenants = [];
    render(<CreateFloatingIPModal isOpen onClose={jest.fn()} onCreated={jest.fn()} />);
    expect(screen.queryByLabelText(/Tenant/)).not.toBeInTheDocument();
  });
});
