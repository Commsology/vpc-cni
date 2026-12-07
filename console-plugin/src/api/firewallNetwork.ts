import { GroupMember } from './types';

// The pod network is called "default". A primary user-defined network is
// "<namespace>/<name>".
export const memberNetworkLabel = (m: Pick<GroupMember, 'network' | 'primary'>): string => {
  if (!m.primary) return m.network;
  if (m.network === 'default') return 'pod network';
  return m.network ? `primary network ${m.network}` : 'primary network';
};
