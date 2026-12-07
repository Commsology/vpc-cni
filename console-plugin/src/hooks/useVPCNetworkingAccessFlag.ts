import { useEffect } from 'react';
import { SetFeatureFlag, useAccessReview } from '@openshift-console/dynamic-plugin-sdk';
import { loadTenants } from '../tenant/scope';

/** Console feature flag that gates the IBM VPC Networking menu entry. */
export const FLAG_VPC_NETWORKING_ACCESS = 'VPC_NETWORKING_ACCESS';

/**
 * Sets FLAG_VPC_NETWORKING_ACCESS when the BFF would let the user in: they may
 * read the cluster-scoped vpcnetworking resource (a platform admin), or they
 * belong to at least one tenant (the BFF lists only their own tenants). Users
 * the BFF would refuse never see the menu entry. Hiding it is cosmetic; the BFF
 * still enforces access.
 */
export const useVPCNetworkingAccessFlag = (setFeatureFlag: SetFeatureFlag): void => {
  const [allowed, loading] = useAccessReview({
    group: 'vpc.rovs.ibm.com',
    resource: 'vpcnetworking',
    verb: 'get',
  });

  useEffect(() => {
    if (loading) {
      return undefined;
    }
    setFeatureFlag(FLAG_VPC_NETWORKING_ACCESS, allowed);
    if (allowed) {
      return undefined;
    }
    let live = true;
    loadTenants().then((tenants) => {
      if (live && tenants.length > 0) {
        setFeatureFlag(FLAG_VPC_NETWORKING_ACCESS, true);
      }
    });
    return () => {
      live = false;
    };
  }, [allowed, loading, setFeatureFlag]);
};
