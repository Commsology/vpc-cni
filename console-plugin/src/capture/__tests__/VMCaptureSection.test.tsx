import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import VMCaptureSection, { MAX_SECONDS } from '../VMCaptureSection';
import { apiClient } from '../../api/client';

jest.mock('../../api/client', () => ({
  apiClient: { captureList: jest.fn(), captureStart: jest.fn(), captureText: jest.fn() },
}));
const list = apiClient.captureList as jest.Mock;
const start = apiClient.captureStart as jest.Mock;

beforeEach(() => {
  list.mockReset(); start.mockReset();
  list.mockResolvedValue({ data: [] });
});

describe('VMCaptureSection', () => {
  it('offers at most one hour', () => {
    expect(MAX_SECONDS).toBe(3600);
  });

  it('starts a capture with the chosen limits', async () => {
    start.mockResolvedValue({ data: { name: 'capture-1', pod: 'p', namespace: 'app', vm: 'web', state: 'waiting' } });
    render(<VMCaptureSection namespace="app" vm="web" />);
    fireEvent.change(await screen.findByLabelText('Minutes'), { target: { value: '5' } });
    fireEvent.change(screen.getByLabelText('Protocol'), { target: { value: 'tcp' } });
    fireEvent.change(screen.getByLabelText('Port'), { target: { value: '22' } });
    fireEvent.click(screen.getByRole('button', { name: 'Start capture' }));
    await waitFor(() => expect(start).toHaveBeenCalledWith({ namespace: 'app', vm: 'web', seconds: 300, proto: 'tcp', port: 22 }));
  });

  it('refuses more than 60 minutes before asking the BFF', async () => {
    render(<VMCaptureSection namespace="app" vm="web" />);
    fireEvent.change(await screen.findByLabelText('Minutes'), { target: { value: '61' } });
    fireEvent.click(screen.getByRole('button', { name: 'Start capture' }));
    expect(await screen.findByText(/from 1 to 60 minutes/)).toBeTruthy();
    expect(start).not.toHaveBeenCalled();
  });

  it('says plainly that only admins can capture when the BFF refuses', async () => {
    list.mockResolvedValue({ error: { code: 'CAPTURE_FORBIDDEN', message: 'you need the right' } });
    render(<VMCaptureSection namespace="app" vm="web" />);
    expect(await screen.findByText(/Only administrators/)).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Start capture' })).toBeNull();
  });

  it('is hidden when traffic capture is switched off', async () => {
    list.mockResolvedValue({ error: { code: 'CAPTURE_DISABLED', message: 'off' } });
    const { container } = render(<VMCaptureSection namespace="app" vm="web" />);
    await waitFor(() => expect(list).toHaveBeenCalled());
    await waitFor(() => expect(container.textContent).toBe(''));
  });
});
