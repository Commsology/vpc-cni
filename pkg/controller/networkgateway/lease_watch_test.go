package networkgateway

import (
	"context"
	"errors"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const (
	lwNS   = "operator-ns"
	lwName = "rovs-vpc-cni-lite.vpc.rovs.ibm.com"
)

type lwClock struct{ now time.Time }

func (c *lwClock) Now() time.Time { return c.now }

func lwLease(holder string, renew time.Time) *coordinationv1.Lease {
	mt := metav1.NewMicroTime(renew)
	return &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Namespace: lwNS, Name: lwName},
		Spec:       coordinationv1.LeaseSpec{HolderIdentity: &holder, RenewTime: &mt},
	}
}

func lwSetup(t *testing.T, objs ...client.Object) (*leaseWatch, *lwClock, client.Client) {
	t.Helper()
	s := runtime.NewScheme()
	if err := coordinationv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
	clk := &lwClock{now: time.Unix(1000, 0)}
	return newLeaseWatch(c, lwNS, lwName, clk.Now, defaultLeaseStaleAfter), clk, c
}

func TestLeaseWatch_FirstObservationNotStale(t *testing.T) {
	w, clk, _ := lwSetup(t, lwLease("a", time.Unix(1, 0)))
	if w.Stale(context.Background()) {
		t.Fatal("first observation must not be stale")
	}
	clk.now = clk.now.Add(time.Second)
	if w.Stale(context.Background()) {
		t.Fatal("1s without change must not be stale")
	}
}

func TestLeaseWatch_StaleAfterThresholdWithoutChange(t *testing.T) {
	w, clk, _ := lwSetup(t, lwLease("a", time.Unix(1, 0)))
	w.Stale(context.Background())
	clk.now = clk.now.Add(defaultLeaseStaleAfter + time.Millisecond)
	if !w.Stale(context.Background()) {
		t.Fatal("expected stale after threshold with no change")
	}
}

func TestLeaseWatch_RenewResetsTimer(t *testing.T) {
	w, clk, c := lwSetup(t, lwLease("a", time.Unix(1, 0)))
	ctx := context.Background()
	w.Stale(ctx)
	clk.now = clk.now.Add(2 * time.Second)
	l := &coordinationv1.Lease{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: lwNS, Name: lwName}, l); err != nil {
		t.Fatal(err)
	}
	mt := metav1.NewMicroTime(time.Unix(2, 0))
	l.Spec.RenewTime = &mt
	if err := c.Update(ctx, l); err != nil {
		t.Fatal(err)
	}
	if w.Stale(ctx) {
		t.Fatal("renewed lease must be fresh")
	}
	clk.now = clk.now.Add(2 * time.Second)
	if w.Stale(ctx) {
		t.Fatal("2s after the renew must still be fresh")
	}
	clk.now = clk.now.Add(time.Second)
	if !w.Stale(ctx) {
		t.Fatal("3s after the renew with no change must be stale")
	}
}

func TestLeaseWatch_ClockSkewIgnored(t *testing.T) {
	for _, renew := range []time.Time{time.Unix(1000, 0).Add(-24 * time.Hour), time.Unix(1000, 0).Add(24 * time.Hour)} {
		w, clk, c := lwSetup(t, lwLease("a", renew))
		ctx := context.Background()
		if w.Stale(ctx) {
			t.Fatal("skewed first observation must not be stale")
		}
		for i := 1; i <= 3; i++ {
			clk.now = clk.now.Add(time.Second)
			l := &coordinationv1.Lease{}
			if err := c.Get(ctx, client.ObjectKey{Namespace: lwNS, Name: lwName}, l); err != nil {
				t.Fatal(err)
			}
			mt := metav1.NewMicroTime(renew.Add(time.Duration(i) * time.Second))
			l.Spec.RenewTime = &mt
			if err := c.Update(ctx, l); err != nil {
				t.Fatal(err)
			}
			if w.Stale(ctx) {
				t.Fatalf("changing lease with skewed timestamps must be fresh (renew %v)", renew)
			}
		}
	}
}

// A fresh replica that has never seen the Lease must not treat its absence as a
// dead leader: there may be no holder yet.
func TestLeaseWatch_MissingLeaseNotStaleUntilSeen(t *testing.T) {
	w, clk, _ := lwSetup(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if w.Stale(ctx) {
			t.Fatal("a Lease never observed must not be stale")
		}
		clk.now = clk.now.Add(10 * time.Second)
	}
}

// Once a Lease has been seen, its disappearance is stale.
func TestLeaseWatch_MissingLeaseStaleAfterSeen(t *testing.T) {
	w, clk, c := lwSetup(t, lwLease("leader", time.Now()))
	ctx := context.Background()
	if w.Stale(ctx) {
		t.Fatal("first sight of a Lease is fresh")
	}
	l := &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Namespace: lwNS, Name: lwName}}
	if err := c.Delete(ctx, l); err != nil {
		t.Fatal(err)
	}
	clk.now = clk.now.Add(time.Second)
	if !w.Stale(ctx) {
		t.Fatal("a Lease seen once and now missing must be stale")
	}
}

func TestLeaseWatch_GetErrorNotStale(t *testing.T) {
	s := runtime.NewScheme()
	_ = coordinationv1.AddToScheme(s)
	c := fake.NewClientBuilder().WithScheme(s).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return errors.New("boom")
		},
	}).Build()
	clk := &lwClock{now: time.Unix(1000, 0)}
	w := newLeaseWatch(c, lwNS, lwName, clk.Now, defaultLeaseStaleAfter)
	w.Stale(context.Background())
	clk.now = clk.now.Add(time.Hour)
	if w.Stale(context.Background()) {
		t.Fatal("a GET error must not read as stale")
	}
}

func TestLeaseWatch_Holder(t *testing.T) {
	w, _, _ := lwSetup(t, lwLease("pod-a", time.Unix(1, 0)))
	if got := w.Holder(context.Background()); got != "pod-a" {
		t.Fatalf("holder = %q", got)
	}
	w2, _, _ := lwSetup(t)
	if got := w2.Holder(context.Background()); got != "" {
		t.Fatalf("missing lease holder = %q", got)
	}
}
