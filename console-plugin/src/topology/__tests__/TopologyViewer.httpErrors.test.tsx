import React from 'react';
import { render, screen } from '@testing-library/react';
import '@testing-library/jest-dom';
import { MemoryRouter } from 'react-router-dom-v5-compat';
import { consoleFetch } from '@openshift-console/dynamic-plugin-sdk';
import { TopologyViewer } from '../TopologyViewer';

// Uses the real BFF client. The console SDK's consoleFetch REJECTS on any
// non-2xx with an HttpError: the status in `code`, the Response in
// `response`, the parsed body in `json`. It never resolves with ok:false.
const mockConsoleFetch = consoleFetch as jest.MockedFunction<typeof consoleFetch>;

const httpError = (status: number, json: unknown) =>
  Object.assign(new Error(`HTTP ${status}`), { code: status, response: { status }, json });

const renderViewer = (url: string) =>
  render(
    <MemoryRouter initialEntries={[url]}>
      <TopologyViewer />
    </MemoryRouter>,
  );

beforeEach(() => jest.clearAllMocks());

describe('TopologyViewer HTTP errors from the real client', () => {
  it('a deep link to a VM that does not exist shows "VM not found" with Back to map, not Retry', async () => {
    mockConsoleFetch.mockRejectedValue(httpError(404, { error: { code: 'NOT_FOUND', message: 'VM not found' } }));
    renderViewer('/vpc-networking/topology?vm=ns/gone');
    expect(await screen.findByText('VM not found')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Back to map' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Retry' })).not.toBeInTheDocument();
  });

  it('a 403 on the map says the user has no access', async () => {
    mockConsoleFetch.mockRejectedValue(httpError(403, { error: 'forbidden' }));
    renderViewer('/vpc-networking/topology');
    expect(await screen.findByText('You do not have access to VPC networking.')).toBeInTheDocument();
  });

  it('a 5xx on the map gives a clear message', async () => {
    mockConsoleFetch.mockRejectedValue(httpError(503, undefined));
    renderViewer('/vpc-networking/topology');
    expect(
      await screen.findByText('The VPC networking service failed (HTTP 503). Try again in a moment.'),
    ).toBeInTheDocument();
  });
});
