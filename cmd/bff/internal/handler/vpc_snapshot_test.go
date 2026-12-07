package handler

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// snapshotMock returns a mock whose list calls each sleep for delay.
func snapshotMock(delay time.Duration) *vpc.MockClient {
	m := vpc.NewMockClient()
	m.ListSubnetsFn = func(ctx context.Context, _ string) ([]vpc.Subnet, error) {
		time.Sleep(delay)
		return []vpc.Subnet{{ID: "sn-1", Name: "sub1"}}, nil
	}
	m.ListPublicGatewaysFn = func(ctx context.Context, _ string) ([]vpc.PublicGateway, error) {
		time.Sleep(delay)
		return []vpc.PublicGateway{{ID: "pgw-1"}}, nil
	}
	m.ListFloatingIPsFn = func(ctx context.Context) ([]vpc.FloatingIP, error) {
		time.Sleep(delay)
		return []vpc.FloatingIP{{ID: "fip-1"}}, nil
	}
	m.ListPublicAddressRangesFn = func(ctx context.Context, _ string) ([]vpc.PublicAddressRange, error) {
		time.Sleep(delay)
		return []vpc.PublicAddressRange{{ID: "par-1"}}, nil
	}
	m.ListSecurityGroupsFn = func(ctx context.Context, _ string) ([]vpc.SecurityGroup, error) {
		time.Sleep(delay)
		return []vpc.SecurityGroup{
			{ID: "sg-1", Name: "one", Rules: []vpc.SecurityGroupRule{{ID: "r-sg-1"}}},
			{ID: "sg-2", Name: "two", Rules: []vpc.SecurityGroupRule{{ID: "r-sg-2"}}},
		}, nil
	}
	m.ListVNIsFn = func(ctx context.Context) ([]vpc.VNI, error) {
		time.Sleep(delay)
		return []vpc.VNI{
			{ID: "vni-1", MACAddress: "FA:16:3E:AA:BB:CC", SubnetID: "sn-1"},
			{ID: "vni-other", MACAddress: "fa:16:3e:00:00:01", SubnetID: "sn-elsewhere"},
		}, nil
	}
	return m
}

// fakeClock is a clock tests move by hand; safe to read from the fetch goroutine.
// Its timers fire when Advance reaches them.
type fakeClock struct {
	mu     sync.Mutex
	t      time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	at time.Time
	ch chan time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{t: time.Unix(1000, 0)} }

func (f *fakeClock) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.t
}

func (f *fakeClock) Advance(d time.Duration) {
	f.mu.Lock()
	f.t = f.t.Add(d)
	kept := f.timers[:0]
	for _, tm := range f.timers {
		if tm.at.After(f.t) {
			kept = append(kept, tm)
			continue
		}
		tm.ch <- f.t
	}
	f.timers = kept
	f.mu.Unlock()
}

// After is the fake for the cache's timer: the channel fires once the clock
// passes d from now; stop removes the timer.
func (f *fakeClock) After(d time.Duration) (<-chan time.Time, func() bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tm := &fakeTimer{at: f.t.Add(d), ch: make(chan time.Time, 1)}
	f.timers = append(f.timers, tm)
	return tm.ch, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		for i, x := range f.timers {
			if x == tm {
				f.timers = append(f.timers[:i], f.timers[i+1:]...)
				return true
			}
		}
		return false
	}
}

func (f *fakeClock) waiting() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.timers)
}

// waitFor polls cond for up to 2s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// useClock points the cache's clock and timers at clock.
func useClock(c *VPCSnapshotCache, clock *fakeClock) {
	c.now, c.after = clock.Now, clock.After
}

// blockSubnets makes ListSubnets wait until release is closed or its context
// ends, and signals started on each call.
func blockSubnets(m *vpc.MockClient, started chan<- struct{}, release <-chan struct{}) {
	ok := m.ListSubnetsFn
	m.ListSubnetsFn = func(ctx context.Context, id string) ([]vpc.Subnet, error) {
		started <- struct{}{}
		select {
		case <-release:
			return ok(ctx, id)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

var snapshotListCalls = []string{"ListSubnets", "ListPublicGateways", "ListFloatingIPs",
	"ListPublicAddressRanges", "ListSecurityGroups", "ListVNIs"}

func assertListCalls(t *testing.T, m *vpc.MockClient, want int) {
	t.Helper()
	for _, name := range snapshotListCalls {
		if got := m.CallCount(name); got != want {
			t.Errorf("%s called %d times, want %d", name, got, want)
		}
	}
}

func TestVPCSnapshot_FetchesInParallel(t *testing.T) {
	m := snapshotMock(100 * time.Millisecond)
	c := NewVPCSnapshotCache(m, "vpc-1")
	start := time.Now()
	snap, err := c.Get(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d >= 300*time.Millisecond {
		t.Errorf("first Get took %v, want < 300ms (serial would be >= 700ms)", d)
	}
	if snap.SGRules["sg-1"][0].ID != "r-sg-1" || snap.SGRules["sg-2"][0].ID != "r-sg-2" {
		t.Errorf("rules not taken from the security group list: %+v", snap.SGRules)
	}
	if got := m.CallCount("ListSecurityGroupRules"); got != 0 {
		t.Errorf("ListSecurityGroupRules called %d times, want 0: the group list already carries the rules", got)
	}
	if snap.SGNames["sg-2"] != "two" || len(snap.PARs) != 1 || len(snap.FloatingIPs) != 1 ||
		len(snap.PublicGateways) != 1 || snap.Subnets["sn-1"].Name != "sub1" {
		t.Errorf("unexpected snapshot: %+v", snap)
	}
}

func TestVPCSnapshot_SecondCallWithinTTLIsCached(t *testing.T) {
	m := snapshotMock(0)
	c := NewVPCSnapshotCache(m, "vpc-1")
	a, _ := c.Get(context.Background(), false)
	b, err := c.Get(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Error("expected same cached snapshot")
	}
	assertListCalls(t, m, 1)
}

func TestVPCSnapshot_RefreshBypassesCache(t *testing.T) {
	m := snapshotMock(0)
	c := NewVPCSnapshotCache(m, "vpc-1")
	clock := newFakeClock()
	c.now = clock.Now
	_, _ = c.Get(context.Background(), false)
	clock.Advance(6 * time.Second)
	if _, err := c.Get(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	assertListCalls(t, m, 2)
}

func TestVPCSnapshot_GetServesAnOldSnapshotWithoutFetching(t *testing.T) {
	m := snapshotMock(0)
	c := NewVPCSnapshotCache(m, "vpc-1")
	clock := newFakeClock()
	useClock(c, clock)
	first, _ := c.Get(context.Background(), false)
	clock.Advance(4*time.Minute + 59*time.Second)
	got, err := c.Get(context.Background(), false)
	if err != nil || got != first {
		t.Fatalf("got %p, %v; want the cached %p at once", got, err, first)
	}
	assertListCalls(t, m, 1)
}

func TestVPCSnapshot_ErrorIsReturnedAndNotCached(t *testing.T) {
	m := snapshotMock(0)
	fail := true
	ok := m.ListSubnetsFn
	m.ListSubnetsFn = func(ctx context.Context, id string) ([]vpc.Subnet, error) {
		if fail {
			return nil, errors.New("boom")
		}
		return ok(ctx, id)
	}
	c := NewVPCSnapshotCache(m, "vpc-1")
	clock := newFakeClock()
	c.now = clock.Now
	if _, err := c.Get(context.Background(), false); err == nil {
		t.Fatal("expected error")
	}
	fail = false
	clock.Advance(6 * time.Second)
	if _, err := c.Get(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if got := m.CallCount("ListSubnets"); got != 2 {
		t.Errorf("ListSubnets called %d times, want 2", got)
	}
}

func TestVPCSnapshot_IndexesVNIsByLowerCaseMACAndByID(t *testing.T) {
	c := NewVPCSnapshotCache(snapshotMock(0), "vpc-1")
	snap, err := c.Get(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := snap.VNIsByMAC["fa:16:3e:aa:bb:cc"]; !ok || v.ID != "vni-1" {
		t.Errorf("VNIsByMAC missing lower-cased entry: %+v", snap.VNIsByMAC)
	}
	if _, ok := snap.VNIsByMAC["fa:16:3e:00:00:01"]; ok {
		t.Error("VNI from a subnet outside the VPC must be excluded from VNIsByMAC")
	}
	if snap.VNIsByID["vni-1"].MACAddress == "" {
		t.Errorf("VNIsByID missing vni-1: %+v", snap.VNIsByID)
	}
}

func TestVPCSnapshot_ScopesVNIsAndFIPsToTheClusterVPC(t *testing.T) {
	m := snapshotMock(0)
	m.ListFloatingIPsFn = func(context.Context) ([]vpc.FloatingIP, error) {
		return []vpc.FloatingIP{
			{ID: "fip-in", Address: "1.1.1.1", Target: "vni-1"},
			{ID: "fip-out", Address: "9.9.9.9", Target: "vni-other"},
			{ID: "fip-unbound", Address: "2.2.2.2"},
		}, nil
	}
	snap, err := NewVPCSnapshotCache(m, "vpc-1").Get(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := snap.VNIsByID["vni-other"]; ok {
		t.Error("VNI on a subnet outside the VPC must be excluded from VNIsByID")
	}
	if _, ok := snap.VNIsByID["vni-1"]; !ok {
		t.Error("in-VPC VNI missing from VNIsByID")
	}
	var ids []string
	for _, f := range snap.FloatingIPs {
		ids = append(ids, f.ID)
	}
	if len(ids) != 2 || ids[0] != "fip-in" || ids[1] != "fip-unbound" {
		t.Errorf("FloatingIPs = %v, want [fip-in fip-unbound]", ids)
	}
}

func TestVPCSnapshot_FetchRunsUnderItsOwnDeadline(t *testing.T) {
	if got := NewVPCSnapshotCache(snapshotMock(0), "vpc-1").fetchTimeout; got != 10*time.Second {
		t.Errorf("fetch deadline = %v, want 10s", got)
	}
	m := snapshotMock(0)
	started, release := make(chan struct{}, 1), make(chan struct{})
	blockSubnets(m, started, release)
	c := NewVPCSnapshotCache(m, "vpc-1")
	c.fetchTimeout = 20 * time.Millisecond
	begin := time.Now()
	if _, err := c.Get(context.Background(), false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
	if d := time.Since(begin); d > time.Second {
		t.Errorf("Get took %v with a 20ms fetch deadline", d)
	}
}

func TestVPCSnapshot_ConcurrentMissesShareOneFetch(t *testing.T) {
	m := snapshotMock(0)
	started, release := make(chan struct{}, 10), make(chan struct{})
	blockSubnets(m, started, release)
	c := NewVPCSnapshotCache(m, "vpc-1")
	const callers = 5
	snaps := make([]*VPCSnapshot, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			snaps[i], _ = c.Get(context.Background(), false)
		}(i)
	}
	<-started
	time.Sleep(50 * time.Millisecond) // let the other callers arrive
	close(release)
	wg.Wait()
	if got := m.CallCount("ListSubnets"); got != 1 {
		t.Errorf("ListSubnets called %d times, want 1", got)
	}
	for i, s := range snaps {
		if s == nil || s != snaps[0] {
			t.Errorf("caller %d got %p, want the shared snapshot %p", i, s, snaps[0])
		}
	}
}

func TestVPCSnapshot_CancelledRequestDoesNotCancelTheSharedFetch(t *testing.T) {
	m := snapshotMock(0)
	started, release := make(chan struct{}, 10), make(chan struct{})
	blockSubnets(m, started, release)
	c := NewVPCSnapshotCache(m, "vpc-1")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := c.Get(ctx, false); done <- err }()
	<-started
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled caller err = %v, want context.Canceled", err)
	}
	close(release)
	if _, err := c.Get(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if got := m.CallCount("ListSubnets"); got != 1 {
		t.Errorf("ListSubnets called %d times, want 1: the fetch must outlive the cancelled request", got)
	}
}

func TestVPCSnapshot_ErrorServesTheLastGoodSnapshot(t *testing.T) {
	m := snapshotMock(0)
	fail := false
	ok := m.ListSubnetsFn
	m.ListSubnetsFn = func(ctx context.Context, id string) ([]vpc.Subnet, error) {
		if fail {
			return nil, errors.New("boom")
		}
		return ok(ctx, id)
	}
	c := NewVPCSnapshotCache(m, "vpc-1")
	clock := newFakeClock()
	c.now = clock.Now
	good, err := c.Get(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	fail = true
	clock.Advance(31 * time.Second)
	got, err := c.Get(context.Background(), false)
	if err != nil || got != good {
		t.Fatalf("after an error: got %p, %v; want the last good snapshot %p", got, err, good)
	}
	clock.Advance(5 * time.Minute)
	if got, err := c.Get(context.Background(), false); err == nil || got != nil {
		t.Errorf("a snapshot older than 5 minutes must not be served: got %p, %v", got, err)
	}
}

func TestVPCSnapshot_ErrorIsHeldForAShortBackOff(t *testing.T) {
	m := snapshotMock(0)
	m.ListSubnetsFn = func(context.Context, string) ([]vpc.Subnet, error) { return nil, errors.New("boom") }
	c := NewVPCSnapshotCache(m, "vpc-1")
	clock := newFakeClock()
	c.now = clock.Now
	for _, refresh := range []bool{false, false, true} {
		if _, err := c.Get(context.Background(), refresh); err == nil {
			t.Fatal("expected error")
		}
	}
	if got := m.CallCount("ListSubnets"); got != 1 {
		t.Errorf("within the back-off: ListSubnets called %d times, want 1", got)
	}
	clock.Advance(6 * time.Second)
	_, _ = c.Get(context.Background(), false)
	if got := m.CallCount("ListSubnets"); got != 2 {
		t.Errorf("after the back-off: ListSubnets called %d times, want 2", got)
	}
}

func TestVPCSnapshot_RefreshOfAFreshSnapshotIsThrottled(t *testing.T) {
	m := snapshotMock(0)
	c := NewVPCSnapshotCache(m, "vpc-1")
	clock := newFakeClock()
	c.now = clock.Now
	first, _ := c.Get(context.Background(), false)
	clock.Advance(4 * time.Second)
	if got, err := c.Get(context.Background(), true); err != nil || got != first {
		t.Errorf("refresh of a 4s-old snapshot: got %p, %v; want the cached %p", got, err, first)
	}
	assertListCalls(t, m, 1)
	clock.Advance(2 * time.Second)
	if _, err := c.Get(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	assertListCalls(t, m, 2)
}

func TestVPCSnapshot_RefusesToFetchWithoutAVPCID(t *testing.T) {
	m := snapshotMock(0)
	if _, err := NewVPCSnapshotCache(m, "").Get(context.Background(), false); err == nil {
		t.Fatal("expected an error with no VPC ID")
	}
	assertListCalls(t, m, 0)
}

// The snapshot time is when the reads started: a change made while a read
// runs may be missing, so a later stamp would claim data the snapshot lacks
// (T19 run 4, case 8: a subnet's new routing table was missing).
func TestVPCSnapshot_FetchedAtIsWhenTheReadStarted(t *testing.T) {
	m := snapshotMock(0)
	clock := newFakeClock()
	start := clock.Now()
	m.ListRoutingTablesFn = func(context.Context, string) ([]vpc.RoutingTable, error) {
		clock.Advance(3 * time.Second)
		return nil, nil
	}
	c := NewVPCSnapshotCache(m, "vpc-1")
	c.now = clock.Now
	snap, err := c.Get(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.FetchedAt.Equal(start) {
		t.Errorf("FetchedAt %v, want the start of the read %v", snap.FetchedAt, start)
	}
}
