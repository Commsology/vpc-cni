package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/traceflow"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/transitgateway"
)

const (
	// transitTTL: how long a read of a Transit Gateway serves traces before
	// the next one starts. A route report is made for each read, so this is
	// kept long.
	transitTTL = 5 * time.Minute
	// transitErrorBackOff: after a failed read, the next try waits this long.
	transitErrorBackOff = 30 * time.Second
	// transitReadTimeout bounds one read, including the wait for the route report.
	transitReadTimeout = 5 * time.Minute
	// transitPollEvery is how often an unfinished route report is asked for again.
	transitPollEvery = 2 * time.Second
)

// TransitSite is one Transit Gateway link of this VPC: the gateway, this
// VPC's connection and the other site's connection.
type TransitSite struct{ GatewayID, OwnConn, PeerConn string }

// TransitSource reads the Transit Gateways this VPC is linked to, for traces.
// It only reads, except that it asks the gateway for a route report (the
// report is the only way to learn which prefixes a connection announces). A
// trace never waits for the gateway: it gets the last read, or a note saying
// why there is none.
type TransitSource struct {
	tgw   transitgateway.Client
	sites func(ctx context.Context) ([]TransitSite, error)
	// prefixes lists a VPC's address prefixes; nil = the route report alone.
	prefixes func(ctx context.Context, vpcID string) ([]string, error)

	ttl   time.Duration
	now   func() time.Time
	start func(func())
	sleep func(time.Duration)

	mu      sync.Mutex
	entries map[string]*transitEntry
}

// transitEntry is what is known of one gateway.
type transitEntry struct {
	view       *traceflow.TGWView
	at         time.Time
	refreshing bool
	err        error
	errAt      time.Time
}

// NewTransitSource returns a source. sites lists the links to read.
func NewTransitSource(tgw transitgateway.Client, sites func(ctx context.Context) ([]TransitSite, error)) *TransitSource {
	return &TransitSource{
		tgw: tgw, sites: sites, ttl: transitTTL, now: time.Now,
		start: func(f func()) { go f() }, sleep: time.Sleep,
		entries: map[string]*transitEntry{},
	}
}

// WithPrefixes lets the source add a VPC connection's address prefixes to what
// the route report lists. A report leaves out every prefix a filter denies, and
// has been seen to list nothing for a VPC connection that carries traffic, so
// the report alone cannot say what a VPC announces; its own prefixes can, and
// the filters then judge them.
func (s *TransitSource) WithPrefixes(f func(ctx context.Context, vpcID string) ([]string, error)) *TransitSource {
	s.prefixes = f
	return s
}

// Read returns the gateways to trace through. When there are none, note says
// why, in words a trace hop can carry.
func (s *TransitSource) Read(ctx context.Context) ([]traceflow.TGWView, string) {
	sites, err := s.sites(ctx)
	if err != nil {
		return nil, "not checked: the VPC sites could not be read, so no Transit Gateway is known"
	}
	conns := map[string]map[string]bool{} // gateway -> connection -> own
	var order []string
	for _, st := range sites {
		if st.GatewayID == "" {
			continue
		}
		if conns[st.GatewayID] == nil {
			conns[st.GatewayID] = map[string]bool{}
			order = append(order, st.GatewayID)
		}
		conns[st.GatewayID][st.OwnConn] = true
		if _, seen := conns[st.GatewayID][st.PeerConn]; !seen && st.PeerConn != "" {
			conns[st.GatewayID][st.PeerConn] = false
		}
	}
	if len(order) == 0 {
		return nil, "no Transit Gateway is linked to this VPC (no VPCSite names one), so the path beyond is not checked"
	}
	sort.Strings(order)
	var views []traceflow.TGWView
	var notes []string
	for _, gw := range order {
		v, note := s.gateway(gw, conns[gw])
		if v != nil {
			views = append(views, *v)
		} else {
			notes = append(notes, note)
		}
	}
	if len(views) > 0 {
		return views, ""
	}
	return nil, notes[0]
}

// gateway returns the last good read of one gateway, and starts a new read
// when it is old and none is running.
func (s *TransitSource) gateway(gw string, conns map[string]bool) (*traceflow.TGWView, string) {
	s.mu.Lock()
	e := s.entries[gw]
	if e == nil {
		e = &transitEntry{}
		s.entries[gw] = e
	}
	now := s.now()
	due := e.view == nil || now.Sub(e.at) >= s.ttl
	if e.err != nil && now.Sub(e.errAt) < transitErrorBackOff {
		due = false
	}
	startRead := due && !e.refreshing
	if startRead {
		e.refreshing = true
	}
	view, err := e.view, e.err
	s.mu.Unlock()
	if startRead {
		s.start(func() { s.refresh(gw, conns) })
		if view == nil {
			s.mu.Lock()
			view, err = e.view, e.err
			s.mu.Unlock()
		}
	}
	switch {
	case view != nil:
		return view, ""
	case err == nil:
		return nil, "not checked: the Transit Gateway data is still loading; run the trace again in a minute"
	case isForbidden(err):
		return nil, "not checked: no permission to read the Transit Gateway (the BFF's service ID needs the Viewer role on Transit Gateway)"
	default:
		return nil, "not checked: the Transit Gateway could not be read"
	}
}

func isForbidden(err error) bool {
	var apiErr *transitgateway.APIError
	return errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusForbidden || apiErr.StatusCode == http.StatusUnauthorized)
}

func (s *TransitSource) refresh(gw string, conns map[string]bool) {
	ctx, cancel := context.WithTimeout(context.Background(), transitReadTimeout)
	defer cancel()
	view, err := s.read(ctx, gw, conns)
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[gw]
	e.refreshing = false
	if err != nil {
		e.err, e.errAt = err, s.now()
		slog.Warn("trace: Transit Gateway read failed", "gateway", gw, "error", err)
		return
	}
	e.view, e.at, e.err = view, s.now(), nil
}

func (s *TransitSource) read(ctx context.Context, gw string, conns map[string]bool) (*traceflow.TGWView, error) {
	g, err := s.tgw.GetGateway(ctx, gw)
	if err != nil {
		return nil, err
	}
	view := &traceflow.TGWView{ID: g.ID, Name: g.Name}
	vpcPrefixes := map[string][]string{}
	vpcErr := map[string]error{}
	vpcConn := map[string]bool{}
	ids := make([]string, 0, len(conns))
	for id := range conns {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { // own connection first, then by ID
		if conns[ids[i]] != conns[ids[j]] {
			return conns[ids[i]]
		}
		return ids[i] < ids[j]
	})
	for _, id := range ids {
		c, err := s.tgw.GetConnection(ctx, gw, id)
		if err != nil {
			return nil, err
		}
		fs, err := s.tgw.ListPrefixFilters(ctx, gw, id)
		if err != nil {
			return nil, err
		}
		tc := traceflow.TGWConnection{ID: c.ID, Name: c.Name, Default: c.DefaultFilter, Own: conns[id]}
		if vpcID := s.vpcOf(c); vpcID != "" {
			vpcPrefixes[id], vpcErr[id] = s.vpcPrefixes(ctx, vpcID)
		}
		if c.NetworkType == "vpc" {
			vpcConn[id] = true
		}
		for _, f := range fs {
			tc.Filters = append(tc.Filters, traceflow.TGWFilter{Action: f.Action, Prefix: f.Prefix, GE: f.GE, LE: f.LE})
		}
		view.Connections = append(view.Connections, tc)
	}
	rep, err := s.tgw.CreateRouteReport(ctx, gw)
	if err != nil {
		return nil, err
	}
	for rep.Status != "complete" {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("route report %s not complete: %w", rep.ID, ctx.Err())
		default:
		}
		s.sleep(transitPollEvery)
		if rep, err = s.tgw.GetRouteReport(ctx, gw, rep.ID); err != nil {
			return nil, err
		}
	}
	for i := range view.Connections {
		id := view.Connections[i].ID
		view.Connections[i].Announced = joinPrefixes(rep.Routes[id], vpcPrefixes[id])
		if len(view.Connections[i].Announced) == 0 && vpcConn[id] {
			view.Connections[i].AnnounceNote = silentVPCNote(vpcErr[id])
		}
	}
	return view, nil
}

// vpcOf returns the ID of the VPC a connection joins, or "" when it is not a
// VPC connection or prefixes are not being read. A VPC's CRN ends in
// "::vpc:<id>".
func (s *TransitSource) vpcOf(c *transitgateway.Connection) string {
	if s.prefixes == nil || c.NetworkType != "vpc" {
		return ""
	}
	_, id, ok := strings.Cut(c.NetworkID, "::vpc:")
	if !ok {
		return ""
	}
	return id
}

// vpcPrefixes reads a VPC's address prefixes. A failure only costs the extra
// prefixes: the route report still stands.
func (s *TransitSource) vpcPrefixes(ctx context.Context, vpcID string) ([]string, error) {
	ps, err := s.prefixes(ctx, vpcID)
	if err != nil {
		slog.Warn("trace: VPC address prefixes could not be read", "vpc", vpcID, "error", err)
		return nil, err
	}
	return ps, nil
}

// silentVPCNote says why nothing is known of what a VPC connection announces.
func silentVPCNote(prefixErr error) string {
	if prefixErr != nil {
		return "its route report lists no routes and its VPC's address prefixes could not be read (the BFF's service ID needs read access to that VPC)"
	}
	return "its route report lists no routes"
}

// joinPrefixes returns a then b, each prefix once.
func joinPrefixes(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range append(append([]string{}, a...), b...) {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}
