package networkgateway

import (
	"context"
	"sync"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// defaultLeaseStaleAfter is how long the leader Lease may stay unchanged before
// a non-leader replica treats the leader as gone. It is deliberately shorter
// than the 8 s Lease duration, so a backup can act before the Lease expires.
// That is safe because a backup's writes are guarded by the status
// compare-and-swap and the epoch checks, so a leader that is merely slow cannot
// be overridden twice. A read error counts as not stale.
const defaultLeaseStaleAfter = 2500 * time.Millisecond

// leaseWatch lets a non-leader replica see whether the leader has stopped
// renewing the operator leader-election Lease. Like client-go leader election
// it times changes on the local clock and never compares the Lease's own
// timestamps with local time, so clock skew between nodes does not matter.
type leaseWatch struct {
	reader    client.Reader
	key       types.NamespacedName
	now       func() time.Time
	threshold time.Duration

	mu         sync.Mutex
	seen       bool
	renewTime  string
	version    string
	lastChange time.Time
}

func newLeaseWatch(r client.Reader, namespace, name string, now func() time.Time, threshold time.Duration) *leaseWatch {
	return &leaseWatch{
		reader:    r,
		key:       types.NamespacedName{Namespace: namespace, Name: name},
		now:       now,
		threshold: threshold,
	}
}

// Stale reports whether the Lease has not changed for longer than the
// threshold. A missing Lease is stale only once this replica has seen the Lease
// at least once. A read error returns false: an unknown
// state is not acted on. The first observation starts the timer.
func (w *leaseWatch) Stale(ctx context.Context) bool {
	var l coordinationv1.Lease
	if err := w.reader.Get(ctx, w.key, &l); err != nil {
		if !apierrors.IsNotFound(err) {
			return false
		}
		// A Lease this replica has never seen may simply have no holder yet;
		// only one that was there and has gone counts as stale.
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.seen
	}
	renew := ""
	if l.Spec.RenewTime != nil {
		renew = l.Spec.RenewTime.UTC().Format(time.RFC3339Nano)
	}
	now := w.now()

	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.seen || renew != w.renewTime || l.ResourceVersion != w.version {
		w.seen = true
		w.renewTime = renew
		w.version = l.ResourceVersion
		w.lastChange = now
		return false
	}
	return now.Sub(w.lastChange) > w.threshold
}

// Holder returns the Lease holderIdentity, or "" when the Lease is missing,
// unheld or cannot be read.
func (w *leaseWatch) Holder(ctx context.Context) string {
	var l coordinationv1.Lease
	if err := w.reader.Get(ctx, w.key, &l); err != nil || l.Spec.HolderIdentity == nil {
		return ""
	}
	return *l.Spec.HolderIdentity
}
