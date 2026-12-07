package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// countHandler counts log records at warn level or above.
type countHandler struct{ n atomic.Int32 }

func (h *countHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *countHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn {
		h.n.Add(1)
	}
	return nil
}
func (h *countHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *countHandler) WithGroup(string) slog.Handler      { return h }

// startWarmer runs c.Run until the test ends; done closes when Run returns.
func startWarmer(t *testing.T, c *VPCSnapshotCache) (cancel func(), done <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	d := make(chan struct{})
	go func() { c.Run(ctx); close(d) }()
	t.Cleanup(func() { cancel(); <-d })
	return cancel, d
}

func TestVPCSnapshotWarmer_FetchesAtOnceThenEvery25s(t *testing.T) {
	m := snapshotMock(0)
	c := NewVPCSnapshotCache(m, "vpc-1")
	clock := newFakeClock()
	useClock(c, clock)
	startWarmer(t, c)

	waitFor(t, "the first fetch", func() bool { return clock.waiting() == 1 })
	assertListCalls(t, m, 1)

	clock.Advance(25*time.Second - time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	assertListCalls(t, m, 1)

	clock.Advance(time.Millisecond)
	waitFor(t, "the second fetch", func() bool { return m.CallCount("ListSubnets") == 2 && clock.waiting() == 1 })
	clock.Advance(25 * time.Second)
	waitFor(t, "the third fetch", func() bool { return m.CallCount("ListSubnets") == 3 && clock.waiting() == 1 })
	assertListCalls(t, m, 3)
}

func TestVPCSnapshotWarmer_KeepsTheLastGoodSnapshotAndLogsOncePerFailureStreak(t *testing.T) {
	m := snapshotMock(0)
	var fail atomic.Bool
	ok := m.ListSubnetsFn
	m.ListSubnetsFn = func(ctx context.Context, id string) ([]vpc.Subnet, error) {
		if fail.Load() {
			return nil, errors.New("boom")
		}
		return ok(ctx, id)
	}
	c := NewVPCSnapshotCache(m, "vpc-1")
	clock := newFakeClock()
	useClock(c, clock)
	logs := &countHandler{}
	c.log = slog.New(logs)
	startWarmer(t, c)

	tick := func(want int) {
		t.Helper()
		clock.Advance(25 * time.Second)
		waitFor(t, "a warm fetch", func() bool { return m.CallCount("ListSubnets") == want && clock.waiting() == 1 })
	}
	waitFor(t, "the first fetch", func() bool { return clock.waiting() == 1 })
	good, err := c.Get(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}

	fail.Store(true)
	tick(2)
	tick(3)
	tick(4)
	if got, err := c.Get(context.Background(), false); err != nil || got != good {
		t.Errorf("after failed warm fetches: got %p, %v; want the last good %p", got, err, good)
	}
	if n := logs.n.Load(); n != 1 {
		t.Errorf("logged %d failures for one streak, want 1", n)
	}

	fail.Store(false)
	tick(5)
	fail.Store(true)
	tick(6)
	if n := logs.n.Load(); n != 2 {
		t.Errorf("logged %d failures for two streaks, want 2", n)
	}

	// The 5-minute stale cap still applies to what a failing warmer keeps.
	for i := 7; i <= 18; i++ {
		tick(i)
	}
	if got, err := c.Get(context.Background(), false); err == nil || got != nil {
		t.Errorf("a snapshot older than 5 minutes must not be served: got %p, %v", got, err)
	}
}

func TestVPCSnapshot_ColdGetWaitsAtMost1500msThenIsPending(t *testing.T) {
	m := snapshotMock(0)
	started, release := make(chan struct{}, 10), make(chan struct{})
	blockSubnets(m, started, release)
	c := NewVPCSnapshotCache(m, "vpc-1")
	clock := newFakeClock()
	useClock(c, clock)

	type result struct {
		snap *VPCSnapshot
		err  error
	}
	res := make(chan result, 1)
	go func() { s, err := c.Get(context.Background(), false); res <- result{s, err} }()
	<-started
	waitFor(t, "the cold Get to wait", func() bool { return clock.waiting() == 1 })

	clock.Advance(1500*time.Millisecond - time.Millisecond)
	select {
	case r := <-res:
		t.Fatalf("Get returned before 1.5s: %+v", r)
	case <-time.After(20 * time.Millisecond):
	}
	clock.Advance(time.Millisecond)
	r := <-res
	if r.snap != nil || !errors.Is(r.err, ErrVPCPending) {
		t.Fatalf("cold Get after 1.5s = %p, %v; want nil, ErrVPCPending", r.snap, r.err)
	}

	close(release)
	waitFor(t, "the fetch to finish", func() bool {
		s, err := c.Get(context.Background(), false)
		return err == nil && s != nil
	})
	if got := m.CallCount("ListSubnets"); got != 1 {
		t.Errorf("ListSubnets called %d times, want 1: the pending Get must not cancel or repeat the fetch", got)
	}
}

func TestVPCSnapshot_ColdGetAfterAFailureReportsTheErrorNotPending(t *testing.T) {
	m := snapshotMock(0)
	var block atomic.Bool
	release := make(chan struct{})
	m.ListSubnetsFn = func(ctx context.Context, _ string) ([]vpc.Subnet, error) {
		if block.Load() {
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return nil, errors.New("boom")
	}
	c := NewVPCSnapshotCache(m, "vpc-1")
	clock := newFakeClock()
	useClock(c, clock)
	if _, err := c.Get(context.Background(), false); err == nil || errors.Is(err, ErrVPCPending) {
		t.Fatalf("first failed fetch: err = %v, want the fetch error", err)
	}

	clock.Advance(6 * time.Second)
	block.Store(true)
	res := make(chan error, 1)
	go func() { _, err := c.Get(context.Background(), false); res <- err }()
	waitFor(t, "the Get to wait", func() bool { return clock.waiting() == 1 })
	clock.Advance(1500 * time.Millisecond)
	if err := <-res; err == nil || errors.Is(err, ErrVPCPending) {
		t.Errorf("err = %v, want the earlier fetch error, not pending", err)
	}
	close(release)
}

func TestVPCSnapshotWarmer_SharesOneFetchWithARefresh(t *testing.T) {
	m := snapshotMock(0)
	started, release := make(chan struct{}, 10), make(chan struct{}, 10)
	blockSubnets(m, started, release)
	c := NewVPCSnapshotCache(m, "vpc-1")
	clock := newFakeClock()
	useClock(c, clock)
	startWarmer(t, c)

	// A refresh while the warmer's fetch is in flight joins it.
	<-started
	res := make(chan error, 1)
	go func() { _, err := c.Get(context.Background(), true); res <- err }()
	waitFor(t, "the refresh to wait", func() bool { return clock.waiting() == 1 })
	release <- struct{}{}
	if err := <-res; err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the warmer to sleep", func() bool { return clock.waiting() == 1 })
	if got := m.CallCount("ListSubnets"); got != 1 {
		t.Fatalf("ListSubnets called %d times, want 1", got)
	}

	// A warm tick while a refresh is in flight joins it.
	clock.Advance(6 * time.Second)
	go func() { _, err := c.Get(context.Background(), true); res <- err }()
	<-started
	clock.Advance(19 * time.Second)
	waitFor(t, "the warmer to wake", func() bool { return clock.waiting() == 0 })
	time.Sleep(20 * time.Millisecond)
	release <- struct{}{}
	if err := <-res; err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the warmer to sleep again", func() bool { return clock.waiting() == 1 })
	if got := m.CallCount("ListSubnets"); got != 2 {
		t.Errorf("ListSubnets called %d times, want 2: the warm tick must join the refresh", got)
	}
}

func TestVPCSnapshotWarmer_StopsOnCancelWithoutLeaking(t *testing.T) {
	before := runtime.NumGoroutine()

	// Cancel while a fetch is in flight.
	m := snapshotMock(0)
	started, release := make(chan struct{}, 10), make(chan struct{})
	blockSubnets(m, started, release)
	c := NewVPCSnapshotCache(m, "vpc-1")
	clock := newFakeClock()
	useClock(c, clock)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	<-started
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return after cancel during a fetch")
	}

	// Cancel while waiting for the next tick.
	c2 := NewVPCSnapshotCache(snapshotMock(0), "vpc-1")
	clock2 := newFakeClock()
	useClock(c2, clock2)
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan struct{})
	go func() { c2.Run(ctx2); close(done2) }()
	waitFor(t, "the warmer to sleep", func() bool { return clock2.waiting() == 1 })
	cancel2()
	select {
	case <-done2:
	case <-time.After(time.Second):
		t.Fatal("Run did not return after cancel while sleeping")
	}
	if n := clock2.waiting(); n != 0 {
		t.Errorf("%d timers left after Run returned, want 0", n)
	}

	waitFor(t, "goroutines to end", func() bool { return runtime.NumGoroutine() <= before })
}

// The background loop and Get may race; -race checks the shared state.
func TestVPCSnapshotWarmer_ConcurrentGetsDuringWarmingAreSafe(t *testing.T) {
	c := NewVPCSnapshotCache(snapshotMock(time.Millisecond), "vpc-1")
	startWarmer(t, c)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(refresh bool) {
			defer wg.Done()
			_, _ = c.Get(context.Background(), refresh)
		}(i%2 == 0)
	}
	wg.Wait()
}

func TestSetupRoutes_StartsTheVPCWarmerForTheServerLifetime(t *testing.T) {
	m := snapshotMock(0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	SetupRoutesWithClusterInfo(ctx, http.NewServeMux(), m, nil, nil, ClusterInfo{Mode: "unmanaged", VPCID: testVPC})
	waitFor(t, "a warm fetch with no request", func() bool { return m.CallCount("ListSubnets") >= 1 })
}

func TestVPCSnapshot_ColdGetIsUnavailableOnceTheFetchOverrunsItsDeadline(t *testing.T) {
	m := snapshotMock(0)
	release := make(chan struct{})
	defer close(release)
	// This client ignores its context, so the fetch outlives its deadline.
	m.ListSubnetsFn = func(context.Context, string) ([]vpc.Subnet, error) {
		<-release
		return nil, nil
	}
	c := NewVPCSnapshotCache(m, "vpc-1")
	clock := newFakeClock()
	useClock(c, clock)

	res := make(chan error, 1)
	go func() { _, err := c.Get(context.Background(), false); res <- err }()
	waitFor(t, "the cold Get to wait", func() bool { return clock.waiting() == 1 })
	clock.Advance(1500 * time.Millisecond)
	if err := <-res; !errors.Is(err, ErrVPCPending) {
		t.Fatalf("within the deadline: err = %v, want ErrVPCPending", err)
	}

	clock.Advance(snapshotFetchTimeout - 1500*time.Millisecond)
	snap, err := c.Get(context.Background(), false)
	if snap != nil || err == nil || errors.Is(err, ErrVPCPending) {
		t.Fatalf("past the 10s deadline: got %p, %v; want an error that is not pending", snap, err)
	}
	if n := clock.waiting(); n != 0 {
		t.Errorf("an overdue fetch must be answered at once; %d timers waiting", n)
	}
	if p := BuildVMPath(VMInfo{Name: "vm"}, &ClusterSnapshot{}, nil, err); p.VPCError != "VPC data unavailable" || p.VPCPending {
		t.Errorf("path for an overdue fetch: vpcError %q, vpcPending %v", p.VPCError, p.VPCPending)
	}
	if got := m.CallCount("ListSubnets"); got != 1 {
		t.Errorf("ListSubnets called %d times, want 1", got)
	}
}
