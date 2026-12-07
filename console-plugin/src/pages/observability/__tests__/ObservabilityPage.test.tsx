import React from 'react';
import { render, screen } from '@testing-library/react';
import '@testing-library/jest-dom';
import ObservabilityPage from '../ObservabilityPage';

jest.mock('../../../components/VPCNetworkingShell', () => ({ __esModule: true, default: ({ children }: { children: React.ReactNode }) => <div>{children}</div> }));
jest.mock('../../../api/hooks', () => ({ useObservabilitySummary: () => ({ summary: undefined, loading: false, error: undefined }) }));
jest.mock('../../../api/client', () => ({ apiClient: { traceflow: jest.fn(), flowsTop: jest.fn().mockResolvedValue({ error: { code: 'FLOW_MONITORING_OFF', message: 'off' } }), flowsStatus: jest.fn().mockResolvedValue({ error: { code: 'FLOW_MONITORING_OFF', message: 'off' } }) } }));

describe('ObservabilityPage', () => {
  it('has a Trace section with the trace form', () => {
    render(<ObservabilityPage />);
    expect(screen.getByRole('heading', { name: 'Trace' })).toBeInTheDocument();
    expect(screen.getByLabelText('Source')).toHaveValue('');
  });
});
