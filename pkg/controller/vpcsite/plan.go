// Package vpcsite reconciles VPCSite: which site of a prod and DR pair
// announces the shared VM ranges on the Transit Gateway.
package vpcsite

import (
	"fmt"
	"net/netip"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/transitgateway"
)

// Side is the connection a step changes.
type Side string

const (
	Own  Side = "own"
	Peer Side = "peer"
)

// StepKind is what a step does.
type StepKind string

const (
	AddDeny       StepKind = "AddDeny"
	RemoveDeny    StepKind = "RemoveDeny"
	RequestReport StepKind = "RequestReport"
	Wait          StepKind = "Wait"
)

// Step is one change, or a wait.
type Step struct {
	Kind   StepKind
	Side   Side
	Prefix string
	// FilterID is, for RemoveDeny, the filter to delete and, for AddDeny, the
	// filter to place the new one before ("" = last).
	FilterID string
	// Reason says, for Wait, what the site waits for.
	Reason string
}

// LinkView is everything PlanLink decides from.
type LinkView struct {
	State     string
	Prefixes  []string
	Own, Peer []transitgateway.PrefixFilter
	// PeerDeniedAt is when this site last added a deny to the peer.
	PeerDeniedAt *time.Time
	// PeerDeniedThisEpoch is true once this site denied the peer for the
	// current epoch; it does not deny the peer again in that epoch.
	PeerDeniedThisEpoch bool
	// Report is the route report this site requested, nil when none.
	Report      *transitgateway.RouteReport
	RequestedAt *time.Time
	PeerConnID  string
	Force       bool
	Now         time.Time
}

const (
	// ReportDelay: a route report requested sooner after a filter change can
	// still list the old route (seen live, T14a run 2).
	ReportDelay = 75 * time.Second
	// ReportTimeout: a report pending this long is given up and requested again.
	ReportTimeout = 10 * time.Minute
)

// denyFor returns the filter that denies prefix: action deny, the prefix
// itself, le 32. Other filters for the prefix are not ours. Filters are
// evaluated in order, so a deny behind an earlier filter that matches the
// prefix does nothing and is not returned.
func denyFor(filters []transitgateway.PrefixFilter, prefix string) *transitgateway.PrefixFilter {
	for i := range filters {
		f := filters[i]
		if f.Action == "deny" && f.Prefix == prefix && f.LE != nil && *f.LE == 32 {
			return &filters[i]
		}
		if matches(f, prefix) {
			return nil
		}
	}
	return nil
}

// matches reports whether filter f applies to a route for prefix: f's range
// holds the prefix, and the prefix length is f's own length when f has no ge
// or le, else within [ge (default f's length), le (default 32)].
func matches(f transitgateway.PrefixFilter, prefix string) bool {
	fp, err1 := netip.ParsePrefix(f.Prefix)
	p, err2 := netip.ParsePrefix(prefix)
	if err1 != nil || err2 != nil || !fp.Contains(p.Addr()) || p.Bits() < fp.Bits() {
		return false
	}
	if f.GE == nil && f.LE == nil {
		return p.Bits() == fp.Bits()
	}
	lo, hi := int64(fp.Bits()), int64(32)
	if f.GE != nil {
		lo = *f.GE
	}
	if f.LE != nil {
		hi = *f.LE
	}
	return int64(p.Bits()) >= lo && int64(p.Bits()) <= hi
}

// first is the ID to place a new filter before, so that it is evaluated first.
func first(filters []transitgateway.PrefixFilter) string {
	if len(filters) == 0 {
		return ""
	}
	return filters[0].ID
}

// PlanLink returns the next steps, in order; an empty slice means converged.
//
// Standby denies each shared prefix on its own connection. Active is break
// before make: it denies each prefix on the peer once per epoch, then removes
// its own deny only after a route report, requested at least ReportDelay after
// the peer deny, no longer lists the prefix under the peer. If both sites are
// Active, only the site whose own deny is older than the peer's opens; the
// other waits, so the two never both announce. Force skips the report and the
// age check, for a peer that cannot be changed.
func PlanLink(v LinkView) []Step {
	var steps []Step
	if v.State != "Active" {
		for _, p := range v.Prefixes {
			if denyFor(v.Own, p) == nil {
				steps = append(steps, Step{Kind: AddDeny, Side: Own, Prefix: p, FilterID: first(v.Own)})
			}
		}
		return steps
	}

	if !v.PeerDeniedThisEpoch {
		for _, p := range v.Prefixes {
			if denyFor(v.Peer, p) == nil {
				steps = append(steps, Step{Kind: AddDeny, Side: Peer, Prefix: p, FilterID: first(v.Peer)})
			}
		}
	}
	if len(steps) > 0 && !v.Force {
		return steps
	}

	var open []Step
	for _, p := range v.Prefixes {
		own := denyFor(v.Own, p)
		if own == nil {
			continue
		}
		if !v.Force {
			peer := denyFor(v.Peer, p)
			if peer == nil {
				return []Step{{Kind: Wait, Reason: fmt.Sprintf("the other site's connection does not deny %s; opening this site would let both sites announce it", p)}}
			}
			if own.CreatedAt.IsZero() || peer.CreatedAt.IsZero() {
				return []Step{{Kind: Wait, Reason: fmt.Sprintf("the gateway gave no creation time for the filters on %s, so it is not known which site denied first; set one site to Standby, or use force", p)}}
			}
			if !own.CreatedAt.Before(peer.CreatedAt) {
				return []Step{{Kind: Wait, Reason: fmt.Sprintf("both sites are Active: the other site holds %s; set one site to Standby", p)}}
			}
		}
		open = append(open, Step{Kind: RemoveDeny, Side: Own, Prefix: p, FilterID: own.ID})
	}
	if len(open) == 0 || v.Force {
		return append(steps, open...)
	}
	if gate := reportGate(v); gate != nil {
		return []Step{*gate}
	}
	return open
}

// reportGate returns the step that must come before this site opens, or nil
// when a clean report allows it.
func reportGate(v LinkView) *Step {
	var earliest time.Time
	if v.PeerDeniedAt != nil {
		earliest = v.PeerDeniedAt.Add(ReportDelay)
	}
	if v.Now.Before(earliest) {
		return &Step{Kind: Wait, Reason: fmt.Sprintf("waiting until %s to request a route report", earliest.UTC().Format(time.RFC3339))}
	}
	if v.Report == nil || v.RequestedAt == nil || v.RequestedAt.Before(earliest) {
		return &Step{Kind: RequestReport}
	}
	if v.Report.Status != "complete" {
		if v.Now.Sub(*v.RequestedAt) > ReportTimeout {
			return &Step{Kind: RequestReport}
		}
		return &Step{Kind: Wait, Reason: "waiting for the Transit Gateway route report"}
	}
	announced := map[string]bool{}
	for _, p := range v.Report.Routes[v.PeerConnID] {
		announced[p] = true
	}
	for _, p := range v.Prefixes {
		if !announced[p] {
			continue
		}
		if next := v.RequestedAt.Add(ReportDelay); v.Now.Before(next) {
			return &Step{Kind: Wait, Reason: fmt.Sprintf("the other site still announces %s; asking the gateway again at %s", p, next.UTC().Format(time.RFC3339))}
		}
		return &Step{Kind: RequestReport}
	}
	return nil
}
