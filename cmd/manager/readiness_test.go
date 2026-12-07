package main

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

type fakeCache struct{ synced bool }

func (f fakeCache) WaitForCacheSync(context.Context) bool { return f.synced }

func readyFixture(synced bool, probe func(context.Context) error) (func(*http.Request) error, *time.Time) {
	now := time.Unix(1_000_000, 0)
	check := readinessCheck(fakeCache{synced}, probe, 30*time.Second, func() time.Time { return now })
	return check, &now
}

func TestReadiness_NotReadyUntilCachesAreSynced(t *testing.T) {
	check, _ := readyFixture(false, func(context.Context) error { return nil })
	if err := check(nil); err == nil {
		t.Fatal("ready with caches not synced")
	}
}

func TestReadiness_NotReadyWhenTheVPCAPICannotBeReached(t *testing.T) {
	check, _ := readyFixture(true, func(context.Context) error { return errors.New("dial timeout") })
	if err := check(nil); err == nil {
		t.Fatal("ready with the VPC API unreachable")
	}
}

func TestReadiness_ReadyWhenCachesAreSyncedAndTheVPCAnswers(t *testing.T) {
	check, _ := readyFixture(true, func(context.Context) error { return nil })
	if err := check(nil); err != nil {
		t.Fatalf("not ready: %v", err)
	}
}

// The probe result is kept for a while, so the cluster's frequent readiness
// calls do not each cost a VPC API call.
func TestReadiness_ProbesTheVPCOncePerInterval(t *testing.T) {
	probes := 0
	check, now := readyFixture(true, func(context.Context) error { probes++; return nil })
	for i := 0; i < 5; i++ {
		_ = check(nil)
	}
	if probes != 1 {
		t.Fatalf("probes = %d within the interval, want 1", probes)
	}
	*now = now.Add(31 * time.Second)
	_ = check(nil)
	if probes != 2 {
		t.Fatalf("probes = %d after the interval, want 2", probes)
	}
}
