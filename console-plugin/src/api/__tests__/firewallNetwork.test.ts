import { memberNetworkLabel } from '../firewallNetwork';

describe('memberNetworkLabel', () => {
  it('reads the primary default network as the pod network', () => {
    expect(memberNetworkLabel({ network: 'default', primary: true })).toBe('pod network');
  });
  it('names a primary user-defined network', () => {
    expect(memberNetworkLabel({ network: 'team-a/blue', primary: true })).toBe('primary network team-a/blue');
  });
  it('leaves a secondary network named default alone', () => {
    expect(memberNetworkLabel({ network: 'default' })).toBe('default');
  });
  it('keeps a pending primary port readable', () => {
    expect(memberNetworkLabel({ network: '', primary: true })).toBe('primary network');
  });
});
