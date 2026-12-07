import { healthSeverity, pathStateHealth } from '../topologyHealth';

describe('pathStateHealth', () => {
  it('names a broken step Blocked and a warning Warning', () => {
    expect(pathStateHealth('attention').summary).toBe('Blocked');
    expect(pathStateHealth('warning')).toMatchObject({ state: 'warning', summary: 'Warning' });
    expect(pathStateHealth('ready').summary).toBe('OK');
    expect(pathStateHealth('na').summary).toBe('Not checked');
  });

  it('never uses the word Broken', () => {
    for (const s of ['ready', 'working', 'warning', 'attention', 'na'] as const) {
      expect(JSON.stringify(pathStateHealth(s))).not.toMatch(/broken/i);
    }
  });
});

describe('healthSeverity', () => {
  it('orders attention > warning > working > ready > na', () => {
    expect(healthSeverity('attention')).toBeGreaterThan(healthSeverity('warning'));
    expect(healthSeverity('warning')).toBeGreaterThan(healthSeverity('working'));
    expect(healthSeverity('working')).toBeGreaterThan(healthSeverity('ready'));
    expect(healthSeverity('ready')).toBeGreaterThan(healthSeverity('na'));
  });
});
