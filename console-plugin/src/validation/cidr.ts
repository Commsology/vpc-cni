// Pure IPv4/CIDR validation helpers, shared across the create forms.

/** Parse "10.0.0.0/24" → { ip: 32-bit number, bits: prefix length } or null. */
export function parseCIDR(cidr: string): { ip: number; bits: number } | null {
  const m = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})\/(\d{1,2})$/.exec((cidr || '').trim());
  if (!m) return null;
  const octets = [+m[1], +m[2], +m[3], +m[4]];
  const bits = +m[5];
  if (octets.some((o) => o > 255) || bits > 32) return null;
  const ip = ((octets[0] << 24) | (octets[1] << 16) | (octets[2] << 8) | octets[3]) >>> 0;
  return { ip, bits };
}

/** Does the given CIDR fit entirely within any of the address prefixes? */
export function cidrFitsAnyPrefix(cidr: string, prefixes: { cidr: string }[]): boolean {
  const inner = parseCIDR(cidr);
  if (!inner) return false;
  for (const p of prefixes) {
    const outer = parseCIDR(p.cidr);
    if (!outer) continue;
    if (inner.bits < outer.bits) continue;
    const outerMask = outer.bits === 0 ? 0 : (0xffffffff << (32 - outer.bits)) >>> 0;
    if ((inner.ip & outerMask) === (outer.ip & outerMask)) return true;
  }
  return false;
}

/** True for a valid dotted-quad IPv4 with no mask. */
export function isValidIPv4(s: string): boolean {
  const m = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec((s || '').trim());
  if (!m) return false;
  return [1, 2, 3, 4].every((i) => +m[i] <= 255);
}

/** True for a valid a.b.c.d/n CIDR (n 0-32). */
export function isValidCidr(s: string): boolean {
  return parseCIDR(s) !== null;
}

/** True if the two CIDR ranges intersect. */
export function cidrsOverlap(a: string, b: string): boolean {
  const pa = parseCIDR(a);
  const pb = parseCIDR(b);
  if (!pa || !pb) return false;
  const bits = Math.min(pa.bits, pb.bits);
  const mask = bits === 0 ? 0 : (0xffffffff << (32 - bits)) >>> 0;
  return (pa.ip & mask) === (pb.ip & mask);
}

/** True for an integer prefix length 0-32. */
export function prefixInRange(n: number): boolean {
  return Number.isInteger(n) && n >= 0 && n <= 32;
}
