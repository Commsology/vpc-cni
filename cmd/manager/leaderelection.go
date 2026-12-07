package main

import (
	"fmt"
	"time"

	ctrl "sigs.k8s.io/controller-runtime"
)

// Leader election timings. The goal is an external failover in 20 s when the
// worker running the leading operator is hard reset: the new leader can only
// start deciding once the old lease has lapsed, so the lease length is part of
// the failover time. controller-runtime's 15 s / 10 s / 2 s spent most of the
// budget waiting. 8 s / 5 s / 1 s keeps the lease wait under 9 s.
//
// Safety margins, which client-go enforces and applyLeaderElectionTimings
// checks:
//   - lease (8) > renew (5): a leader that cannot renew gives up leading 3 s
//     before a challenger may take the lease, so two operators never lead at
//     once through a slow API server;
//   - renew (5) > 1.2 x retry (1): about four renewal attempts fit in the
//     renew deadline, so one lost call does not cost the lease.
//
// The load is one Lease write a second, for one object.
const (
	defaultLeaseDuration = 8 * time.Second
	defaultRenewDeadline = 5 * time.Second
	defaultRetryPeriod   = time.Second

	// leaderElectionJitterFactor is client-go's JitterFactor, which it multiplies
	// into the retry period when it checks the renew deadline.
	leaderElectionJitterFactor = 1.2
)

// applyLeaderElectionTimings sets the manager's lease timings, refusing values
// client-go would reject (lease > renew > 1.2 x retry, retry > 0).
func applyLeaderElectionTimings(o *ctrl.Options, lease, renew, retry time.Duration) error {
	switch {
	case retry <= 0:
		return fmt.Errorf("leader election retry period %s must be positive", retry)
	case lease <= renew:
		return fmt.Errorf("leader election lease duration %s must be longer than the renew deadline %s", lease, renew)
	case float64(renew) <= leaderElectionJitterFactor*float64(retry):
		return fmt.Errorf("leader election renew deadline %s must be longer than 1.2 x the retry period %s", renew, retry)
	}
	o.LeaseDuration, o.RenewDeadline, o.RetryPeriod = &lease, &renew, &retry
	return nil
}
