package handler

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// VPCSnapshot is the VPC data the topology path engine needs. A background
// loop keeps it fresh; every request reads the latest one.
type VPCSnapshot struct {
	Subnets        map[string]vpc.Subnet        // by ID
	PublicGateways map[string]vpc.PublicGateway // by ID
	FloatingIPs    []vpc.FloatingIP
	PARs           []vpc.PublicAddressRange
	SGRules        map[string][]vpc.SecurityGroupRule // by SG ID
	SGNames        map[string]string                  // SG ID -> name
	VNIsByMAC      map[string]vpc.VNI                 // lower-case MAC; cluster VPC subnets only
	VNIsByID       map[string]vpc.VNI                 // for gateway uplink VNIs
	// ACLs (with their rules), RoutingTables and Routes (by table ID) feed the
	// trace. A failed read leaves them nil and the rest of the snapshot stands.
	ACLs          map[string]vpc.NetworkACL
	RoutingTables map[string]vpc.RoutingTable
	Routes        map[string][]vpc.Route
	FetchedAt     time.Time
}

const (
	// snapshotFetchTimeout bounds one fetch, whatever the VPC client's own
	// retries would allow, so the page gets an answer before the server's
	// write timeout.
	snapshotFetchTimeout = 10 * time.Second
	// warmInterval: how often Run fetches a new snapshot.
	warmInterval = 25 * time.Second
	// pendingWait: the longest a request waits for the first snapshot before
	// it is answered with ErrVPCPending.
	pendingWait = 1500 * time.Millisecond
	// refreshMinAge: a refresh of a snapshot younger than this returns it.
	refreshMinAge = 5 * time.Second
	// errorBackOff: after a failed fetch, requests are answered from the
	// failure (or the last good snapshot) for this long before trying again.
	errorBackOff = 5 * time.Second
	// staleLimit: the oldest snapshot served.
	staleLimit = 5 * time.Minute
)

// ErrVPCPending: no snapshot yet, and the first fetch is still running.
var ErrVPCPending = errors.New(reasonVPCLoading)

// errFetchOverdue: no snapshot, and the fetch in flight has run past its
// deadline (a client that ignores its context). It counts as a failure.
var errFetchOverdue = errors.New("VPC fetch ran past its deadline")

// VPCSnapshotCache holds the latest VPCSnapshot. Run keeps it fresh in the
// background, so a plain Get answers at once. All fetches, from Run or from a
// refresh, go through one shared in-flight call. When a fetch fails, the last
// good snapshot is served while it is younger than staleLimit.
type VPCSnapshotCache struct {
	client vpc.ExtendedClient
	vpcID  string
	now    func() time.Time
	// after starts a timer: its channel fires after d; stop cancels it.
	after func(d time.Duration) (c <-chan time.Time, stop func() bool)
	log   *slog.Logger

	fetchTimeout time.Duration
	pendingWait  time.Duration

	mu        sync.Mutex
	last      *VPCSnapshot
	lastErr   error
	lastErrAt time.Time
	inflight  *snapshotCall
}

// snapshotCall is one fetch in progress; done is closed when it ends.
type snapshotCall struct {
	started time.Time
	done    chan struct{}
	snap    *VPCSnapshot
	err     error
}

func NewVPCSnapshotCache(c vpc.ExtendedClient, vpcID string) *VPCSnapshotCache {
	return &VPCSnapshotCache{
		client: c, vpcID: vpcID, now: time.Now, after: realAfter, log: slog.Default(),
		fetchTimeout: snapshotFetchTimeout, pendingWait: pendingWait,
	}
}

func realAfter(d time.Duration) (<-chan time.Time, func() bool) {
	t := time.NewTimer(d)
	return t.C, t.Stop
}

// Run fetches a snapshot at once, then every warmInterval, until ctx ends. A
// failed fetch keeps the last good snapshot; it is logged once per run of
// failures.
func (c *VPCSnapshotCache) Run(ctx context.Context) {
	failing := false
	for {
		next := c.now().Add(warmInterval)
		c.mu.Lock()
		call := c.callLocked(ctx)
		c.mu.Unlock()
		select {
		case <-call.done:
		case <-ctx.Done():
			return
		}
		switch {
		case call.err != nil && !failing:
			failing = true
			c.log.Warn("VPC snapshot: background fetch failed; serving the last good snapshot", "error", call.err)
		case call.err == nil && failing:
			failing = false
			c.log.Info("VPC snapshot: background fetch recovered")
		}
		tick, stop := c.after(next.Sub(c.now()))
		select {
		case <-tick:
		case <-ctx.Done():
			stop()
			return
		}
	}
}

// Get returns the latest snapshot at once; Run keeps it fresh. refresh fetches
// a new one unless the snapshot is younger than refreshMinAge. With no
// snapshot yet, Get waits up to pendingWait for the fetch in flight, then
// returns ErrVPCPending (or, if a fetch has failed, that error). A fetch that
// has run past its deadline counts as failed, so Get does not report
// "loading" forever. A caller whose
// ctx ends stops waiting; the fetch goes on for the others.
func (c *VPCSnapshotCache) Get(ctx context.Context, refresh bool) (*VPCSnapshot, error) {
	c.mu.Lock()
	now := c.now()
	usable := c.last != nil && now.Sub(c.last.FetchedAt) < staleLimit
	if usable && (!refresh || now.Sub(c.last.FetchedAt) < refreshMinAge) {
		last := c.last
		c.mu.Unlock()
		return last, nil
	}
	if c.lastErr != nil && now.Sub(c.lastErrAt) < errorBackOff {
		snap, err := c.fallbackLocked(now, c.lastErr)
		c.mu.Unlock()
		return snap, err
	}
	call := c.callLocked(context.WithoutCancel(ctx))
	if !usable && now.Sub(call.started) >= c.fetchTimeout {
		c.mu.Unlock()
		return nil, errFetchOverdue
	}
	notYet := ErrVPCPending
	if c.lastErr != nil {
		notYet = c.lastErr
	}
	c.mu.Unlock()

	var timeout <-chan time.Time
	if !usable {
		tick, stop := c.after(c.pendingWait)
		defer stop()
		timeout = tick
	}
	select {
	case <-call.done:
	case <-timeout:
		return nil, notYet
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if call.err == nil {
		return call.snap, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fallbackLocked(c.now(), call.err)
}

// callLocked returns the fetch in flight, or starts one under ctx. c.mu must
// be held.
func (c *VPCSnapshotCache) callLocked(ctx context.Context) *snapshotCall {
	if c.inflight == nil {
		c.inflight = &snapshotCall{started: c.now(), done: make(chan struct{})}
		go c.run(ctx, c.inflight)
	}
	return c.inflight
}

// run does one fetch under its own deadline and records the outcome.
func (c *VPCSnapshotCache) run(ctx context.Context, call *snapshotCall) {
	ctx, cancel := context.WithTimeout(ctx, c.fetchTimeout)
	defer cancel()
	snap, err := c.fetch(ctx)
	c.mu.Lock()
	if err == nil {
		c.last, c.lastErr = snap, nil
	} else {
		c.lastErr, c.lastErrAt = err, c.now()
	}
	c.inflight = nil
	call.snap, call.err = snap, err
	c.mu.Unlock()
	close(call.done)
}

// fallbackLocked answers a failed fetch: the last good snapshot if it is
// younger than staleLimit, else err. c.mu must be held.
func (c *VPCSnapshotCache) fallbackLocked(now time.Time, err error) (*VPCSnapshot, error) {
	if c.last != nil && now.Sub(c.last.FetchedAt) < staleLimit {
		return c.last, nil
	}
	return nil, err
}

// runAll runs fns concurrently and returns the first error, if any.
func runAll(fns []func() error) error {
	errs := make([]error, len(fns))
	var wg sync.WaitGroup
	for i, fn := range fns {
		wg.Add(1)
		go func(i int, fn func() error) {
			defer wg.Done()
			errs[i] = fn()
		}(i, fn)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *VPCSnapshotCache) fetch(ctx context.Context) (*VPCSnapshot, error) {
	// With no VPC ID the list calls would be account-wide.
	if c.vpcID == "" {
		return nil, errors.New("VPC ID is not set")
	}
	// The snapshot is as new as its first read, not its last: a change made
	// while the reads run may be missing.
	started := c.now()
	var (
		subnets []vpc.Subnet
		pgws    []vpc.PublicGateway
		fips    []vpc.FloatingIP
		pars    []vpc.PublicAddressRange
		sgs     []vpc.SecurityGroup
		vnis    []vpc.VNI
	)
	err := runAll([]func() error{
		func() (err error) { subnets, err = c.client.ListSubnets(ctx, c.vpcID); return },
		func() (err error) { pgws, err = c.client.ListPublicGateways(ctx, c.vpcID); return },
		func() (err error) { fips, err = c.client.ListFloatingIPs(ctx); return },
		func() (err error) { pars, err = c.client.ListPublicAddressRanges(ctx, c.vpcID); return },
		func() (err error) { sgs, err = c.client.ListSecurityGroups(ctx, c.vpcID); return },
		func() (err error) { vnis, err = c.client.ListVNIs(ctx); return },
	})
	if err != nil {
		return nil, err
	}

	snap := &VPCSnapshot{
		Subnets:        make(map[string]vpc.Subnet, len(subnets)),
		PublicGateways: make(map[string]vpc.PublicGateway, len(pgws)),
		FloatingIPs:    make([]vpc.FloatingIP, 0, len(fips)),
		PARs:           pars,
		SGRules:        make(map[string][]vpc.SecurityGroupRule, len(sgs)),
		SGNames:        make(map[string]string, len(sgs)),
		VNIsByMAC:      make(map[string]vpc.VNI),
		VNIsByID:       make(map[string]vpc.VNI, len(vnis)),
	}
	for _, s := range subnets {
		snap.Subnets[s.ID] = s
	}
	for _, g := range pgws {
		snap.PublicGateways[g.ID] = g
	}
	for _, v := range vnis {
		// ListVNIs and ListFloatingIPs are account-wide: keep only what is
		// in the cluster VPC, by the same rule as the floating IP list.
		if _, inVPC := snap.Subnets[v.SubnetID]; !inVPC {
			continue
		}
		snap.VNIsByID[v.ID] = v
		if v.MACAddress != "" {
			snap.VNIsByMAC[strings.ToLower(v.MACAddress)] = v
		}
	}
	for _, f := range fips {
		if _, inVPC := snap.VNIsByID[f.Target]; f.Target == "" || inVPC {
			snap.FloatingIPs = append(snap.FloatingIPs, f)
		}
	}
	// ListSecurityGroups already carries each group's rules.
	for _, sg := range sgs {
		snap.SGNames[sg.ID] = sg.Name
		snap.SGRules[sg.ID] = sg.Rules
	}
	snap.ACLs = c.fetchACLs(ctx)
	snap.RoutingTables, snap.Routes = c.fetchRoutes(ctx)
	snap.FetchedAt = started
	return snap, nil
}

// fetchACLs reads every network ACL of the VPC with its rules, or nil.
func (c *VPCSnapshotCache) fetchACLs(ctx context.Context) map[string]vpc.NetworkACL {
	acls, err := c.client.ListNetworkACLs(ctx, c.vpcID)
	if err != nil {
		slog.WarnContext(ctx, "trace data: list network ACLs failed", "error", err)
		return nil
	}
	rules := make([][]vpc.NetworkACLRule, len(acls))
	calls := make([]func() error, len(acls))
	for i := range acls {
		calls[i] = func() (err error) { rules[i], err = c.client.ListNetworkACLRules(ctx, acls[i].ID); return }
	}
	if err := runAll(calls); err != nil {
		slog.WarnContext(ctx, "trace data: list network ACL rules failed", "error", err)
		return nil
	}
	out := make(map[string]vpc.NetworkACL, len(acls))
	for i, a := range acls {
		a.Rules = rules[i]
		out[a.ID] = a
	}
	return out
}

// fetchRoutes reads every routing table of the VPC and its routes, or nil.
func (c *VPCSnapshotCache) fetchRoutes(ctx context.Context) (map[string]vpc.RoutingTable, map[string][]vpc.Route) {
	tables, err := c.client.ListRoutingTables(ctx, c.vpcID)
	if err != nil {
		slog.WarnContext(ctx, "trace data: list routing tables failed", "error", err)
		return nil, nil
	}
	routes := make([][]vpc.Route, len(tables))
	calls := make([]func() error, len(tables))
	for i := range tables {
		calls[i] = func() (err error) { routes[i], err = c.client.ListRoutes(ctx, c.vpcID, tables[i].ID); return }
	}
	if err := runAll(calls); err != nil {
		slog.WarnContext(ctx, "trace data: list routes failed", "error", err)
		return nil, nil
	}
	byID := make(map[string]vpc.RoutingTable, len(tables))
	byTable := make(map[string][]vpc.Route, len(tables))
	for i, t := range tables {
		byID[t.ID] = t
		byTable[t.ID] = routes[i]
	}
	return byID, byTable
}
