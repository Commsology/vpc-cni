package main

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/healthz"
)

// cacheSyncer is the part of the manager's cache the readiness check asks about.
type cacheSyncer interface {
	WaitForCacheSync(ctx context.Context) bool
}

// readinessCheck reports ready only when the informer caches have synced (the
// reconcilers can see the cluster) and the VPC API answers (they can act on it).
// The VPC answer is kept for ttl, so the frequent readiness calls do not each
// cost an API call.
func readinessCheck(cache cacheSyncer, probeVPC func(context.Context) error, ttl time.Duration, now func() time.Time) healthz.Checker {
	var (
		mu       sync.Mutex
		checked  time.Time
		lastFail error
	)
	return func(_ *http.Request) error {
		syncCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if !cache.WaitForCacheSync(syncCtx) {
			return fmt.Errorf("informer caches have not synced")
		}

		mu.Lock()
		defer mu.Unlock()
		if checked.IsZero() || now().Sub(checked) >= ttl {
			probeCtx, cancelProbe := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancelProbe()
			lastFail = probeVPC(probeCtx)
			checked = now()
		}
		if lastFail != nil {
			return fmt.Errorf("VPC API unreachable: %w", lastFail)
		}
		return nil
	}
}
