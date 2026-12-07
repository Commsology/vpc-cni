package main

import (
	"testing"
	"time"

	ctrl "sigs.k8s.io/controller-runtime"
)

func TestApplyLeaderElectionTimings_SetsTheOptions(t *testing.T) {
	var o ctrl.Options
	if err := applyLeaderElectionTimings(&o, 8*time.Second, 5*time.Second, time.Second); err != nil {
		t.Fatal(err)
	}
	if o.LeaseDuration == nil || *o.LeaseDuration != 8*time.Second {
		t.Errorf("lease duration = %v, want 8s", o.LeaseDuration)
	}
	if o.RenewDeadline == nil || *o.RenewDeadline != 5*time.Second {
		t.Errorf("renew deadline = %v, want 5s", o.RenewDeadline)
	}
	if o.RetryPeriod == nil || *o.RetryPeriod != time.Second {
		t.Errorf("retry period = %v, want 1s", o.RetryPeriod)
	}
}

// client-go refuses to start an elector whose timings do not nest; fail at
// startup with a clear message instead of a panic deep inside the manager.
func TestApplyLeaderElectionTimings_RejectsTimingsThatDoNotNest(t *testing.T) {
	cases := map[string][3]time.Duration{
		"lease equals renew":       {5 * time.Second, 5 * time.Second, time.Second},
		"renew below the retry":    {8 * time.Second, time.Second, time.Second},
		"retry zero":               {8 * time.Second, 5 * time.Second, 0},
		"renew within jitter band": {8 * time.Second, 1100 * time.Millisecond, time.Second},
	}
	for name, c := range cases {
		var o ctrl.Options
		if err := applyLeaderElectionTimings(&o, c[0], c[1], c[2]); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestDefaultLeaderElectionTimingsNest(t *testing.T) {
	var o ctrl.Options
	if err := applyLeaderElectionTimings(&o, defaultLeaseDuration, defaultRenewDeadline, defaultRetryPeriod); err != nil {
		t.Fatalf("the defaults must be valid: %v", err)
	}
}
