import { vpcVMFailureMessage, shouldRedirectToVM } from '../NetworkedVMDetailPage';
import { resolveVMNetworkAttachment } from '../../health/resolve';

test('returns the Ready condition message', () => {
  expect(
    vpcVMFailureMessage([
      { type: 'Ready', status: 'False', message: 'NAD "nrt-l2" not found in namespace "x"' } as never,
    ]),
  ).toBe('NAD "nrt-l2" not found in namespace "x"');
});

test('returns empty when there is no Ready condition', () => {
  expect(vpcVMFailureMessage([{ type: 'Other', message: 'x' } as never])).toBe('');
  expect(vpcVMFailureMessage(undefined)).toBe('');
  expect(vpcVMFailureMessage([])).toBe('');
});

describe('shouldRedirectToVM', () => {
  it('redirects only when asked, Ready, and the VM name is known', () => {
    expect(shouldRedirectToVM(true, 'Ready', 'nrt-02')).toBe(true);
  });
  it('does not redirect when the create flow did not ask (e.g. opened from the list)', () => {
    expect(shouldRedirectToVM(false, 'Ready', 'nrt-02')).toBe(false);
  });
  it('does not redirect while still provisioning', () => {
    expect(shouldRedirectToVM(true, 'Provisioning', 'nrt-02')).toBe(false);
    expect(shouldRedirectToVM(true, undefined, 'nrt-02')).toBe(false);
  });
  it('does not redirect until the VM name is populated', () => {
    expect(shouldRedirectToVM(true, 'Ready', '')).toBe(false);
    expect(shouldRedirectToVM(true, 'Ready', undefined)).toBe(false);
  });
});

describe('VM detail Attached cell contract', () => {
  it('shows N/A for a LocalNet network row', () => {
    expect(resolveVMNetworkAttachment({ attached: undefined }, 'LocalNet').summary).toBe('Not applicable');
  });
});
