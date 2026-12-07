import React from 'react';
import { render, screen } from '@testing-library/react';
import { FieldValue } from '../FieldValue';
import { InfoTip } from '../InfoTip';
import { DetailsDisclosure } from '../DetailsDisclosure';

describe('FieldValue', () => {
  it('renders the value when present', () => {
    render(<FieldValue value="172.16.10.8" naReason="none" />);
    expect(screen.getByText('172.16.10.8')).toBeInTheDocument();
  });

  it('renders an N/A badge with the reason when the value is absent', () => {
    render(<FieldValue naReason="No floating IP assigned" />);
    expect(screen.getByText('N/A')).toBeInTheDocument();
  });

  it('renders a working badge when absent but flagged as working', () => {
    render(<FieldValue working />);
    expect(screen.getByText(/Working on it/i)).toBeInTheDocument();
  });
});

describe('InfoTip', () => {
  it('renders the dictionary label for a known term', () => {
    render(<InfoTip term="attached" />);
    expect(screen.getByText('Attached')).toBeInTheDocument();
  });

  it('accepts an explicit label override', () => {
    render(<InfoTip label="Custom" help="help text" />);
    expect(screen.getByText('Custom')).toBeInTheDocument();
  });
});

describe('DetailsDisclosure', () => {
  it('renders its toggle title', () => {
    render(<DetailsDisclosure title="Advanced details"><span>secret</span></DetailsDisclosure>);
    expect(screen.getByText('Advanced details')).toBeInTheDocument();
  });
});
