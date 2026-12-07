import React from 'react';
import { render, screen, fireEvent } from '@testing-library/react';
import NetworkTypesInfoPanel from '../NetworkTypesInfoPanel';

describe('NetworkTypesInfoPanel', () => {
  it('does not carry a ROVS-only LocalNet caveat', () => {
    render(<NetworkTypesInfoPanel />);
    fireEvent.click(screen.getByText('OVN Network Types Reference'));
    expect(screen.queryByText(/Requires ROVS platform API/)).not.toBeInTheDocument();
  });
});
