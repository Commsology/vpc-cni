import { isValidIPv4, isValidCidr, cidrsOverlap, prefixInRange, cidrFitsAnyPrefix } from '../cidr';

describe('isValidIPv4', () => {
  it('accepts valid dotted quads', () => {
    expect(isValidIPv4('10.240.64.1')).toBe(true);
    expect(isValidIPv4('0.0.0.0')).toBe(true);
    expect(isValidIPv4('255.255.255.255')).toBe(true);
  });
  it('rejects out-of-range or malformed', () => {
    expect(isValidIPv4('256.0.0.1')).toBe(false);
    expect(isValidIPv4('10.0.0')).toBe(false);
    expect(isValidIPv4('10.0.0.1/24')).toBe(false);
    expect(isValidIPv4('')).toBe(false);
  });
});

describe('isValidCidr', () => {
  it('accepts a.b.c.d/n with n 0-32', () => {
    expect(isValidCidr('172.16.10.0/24')).toBe(true);
    expect(isValidCidr('0.0.0.0/0')).toBe(true);
  });
  it('rejects bad prefix or missing mask', () => {
    expect(isValidCidr('172.16.10.0/33')).toBe(false);
    expect(isValidCidr('172.16.10.0')).toBe(false);
    expect(isValidCidr('nope')).toBe(false);
  });
});

describe('cidrsOverlap', () => {
  it('detects overlap when one range contains the other', () => {
    expect(cidrsOverlap('172.16.10.0/24', '172.16.10.128/25')).toBe(true);
    expect(cidrsOverlap('10.0.0.0/8', '10.5.6.0/24')).toBe(true);
    expect(cidrsOverlap('172.16.10.0/24', '172.16.10.0/24')).toBe(true);
  });
  it('returns false for disjoint ranges', () => {
    expect(cidrsOverlap('172.16.10.0/24', '172.16.11.0/24')).toBe(false);
    expect(cidrsOverlap('10.0.0.0/8', '11.0.0.0/8')).toBe(false);
  });
  it('returns false when either is unparseable', () => {
    expect(cidrsOverlap('bad', '10.0.0.0/8')).toBe(false);
  });
});

describe('prefixInRange', () => {
  it('accepts 0-32 integers only', () => {
    expect(prefixInRange(0)).toBe(true);
    expect(prefixInRange(32)).toBe(true);
    expect(prefixInRange(33)).toBe(false);
    expect(prefixInRange(-1)).toBe(false);
    expect(prefixInRange(24.5)).toBe(false);
  });
});

describe('cidrFitsAnyPrefix', () => {
  it('is true when the cidr fits inside a prefix', () => {
    expect(cidrFitsAnyPrefix('10.240.64.0/24', [{ cidr: '10.240.0.0/16' }])).toBe(true);
  });
  it('is false when outside every prefix', () => {
    expect(cidrFitsAnyPrefix('192.168.1.0/24', [{ cidr: '10.240.0.0/16' }])).toBe(false);
  });
});
