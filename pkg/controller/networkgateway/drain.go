package networkgateway

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

const (
	// defaultDrain is used when a segment's lease time is "infinite" or unreadable.
	defaultDrain = 12 * time.Hour
	// maxDrain caps any drain. A longer lease than this renews long before the
	// segment would otherwise be cut off.
	maxDrain = 7 * 24 * time.Hour
)

// dnsmasqState is persisted on the ConfigMap between reconciles.
type dnsmasqState struct {
	// Applied is the desired config of each segment at the last reconcile.
	Applied map[string]segmentConfig `json:"applied,omitempty"`
	// Bindings are the validated static bindings rendered last time, per segment.
	// A DHCP drain re-renders its hosts file from these, never from the ConfigMap.
	Bindings map[string][]binding `json:"bindings,omitempty"`
	// Drain lists the segments that still serve something the spec switched off.
	Drain map[string]drainEntry `json:"drain,omitempty"`
}

// drainEntry keeps a switched-off service running until Until. Retained is the
// segment's config from before the switch-off, so the service keeps its old
// settings (zones, pool, options) while it drains.
type drainEntry struct {
	Until    time.Time     `json:"until"`
	DNS      bool          `json:"dns,omitempty"`
	DHCP     bool          `json:"dhcp,omitempty"`
	Retained segmentConfig `json:"retained"`
	// Bindings are the static bindings the segment had when its DHCP drain began.
	Bindings []binding `json:"bindings,omitempty"`
}

// parseState reads status.dnsmasqState; an empty or unreadable one is empty.
func parseState(raw string) dnsmasqState {
	var st dnsmasqState
	_ = json.Unmarshal([]byte(raw), &st)
	return st
}

// sanitized drops everything in the state that is not shaped like what the
// operator writes. The state is operator-only, but it is read back as input:
// a segment must be one the gateway really has, with the network and router
// address that are at that interface now (want), its values must pass the same
// checks as the spec, and a drain ends within maxDrain. An entry that fails is
// dropped whole, so a damaged or stale state costs a drain, never a bad config.
func (st dnsmasqState) sanitized(want map[string]segmentConfig, now time.Time) dnsmasqState {
	out := dnsmasqState{Applied: map[string]segmentConfig{}, Drain: map[string]drainEntry{}, Bindings: map[string][]binding{}}
	current := func(ifName string, seg segmentConfig) bool {
		w, ok := want[ifName]
		return ok && seg.Iface == ifName && seg.Network == w.Network && seg.Address == w.Address
	}
	for ifName, seg := range st.Applied {
		if current(ifName, seg) && validSegment(seg) == nil {
			out.Applied[ifName] = seg
		}
	}
	// Bindings belong to the segment config stored with them.
	for ifName, bs := range st.Bindings {
		if _, kept := out.Applied[ifName]; kept && validBindings(bs) == nil {
			out.Bindings[ifName] = bs
		}
	}
	for ifName, d := range st.Drain {
		if !current(ifName, d.Retained) || validSegment(d.Retained) != nil || validBindings(d.Bindings) != nil {
			continue
		}
		if limit := now.Add(maxDrain); d.Until.After(limit) {
			d.Until = limit
		}
		out.Drain[ifName] = d
	}
	return out
}

// validSegment applies the spec's own checks to a stored segment.
func validSegment(seg segmentConfig) error {
	if err := checkAddr("address", seg.Address); err != nil {
		return err
	}
	if seg.DHCP {
		if err := checkLeaseTime("leaseTime", seg.LeaseTime); err != nil {
			return err
		}
		start, end, ok := strings.Cut(seg.Range, ",")
		if !ok {
			return fmtErr("range %q", seg.Range)
		}
		if err := checkAddr("range.start", start); err != nil {
			return err
		}
		if err := checkAddr("range.end", end); err != nil {
			return err
		}
		if err := validateDHCPDNS("dns", &v1alpha1.DHCPDNSConfig{Nameservers: seg.Nameservers, SearchDomains: seg.SearchDomains, LocalDomain: seg.LocalDomain}); err != nil {
			return err
		}
		if seg.Options != nil {
			if err := validateDHCPOptions("options", seg.Options); err != nil {
				return err
			}
		}
	}
	if d := seg.DNS; d != nil {
		if err := validateDNSServers("dns", d.Upstream, d.Zones); err != nil {
			return err
		}
		if d.Domain != "" {
			if err := checkHostname("dns.domain", d.Domain); err != nil {
				return err
			}
		}
		if d.CacheSize < 0 || d.CacheSize > 10000 {
			return fmtErr("cache size %d", d.CacheSize)
		}
	}
	return nil
}

// validBindings applies the reservation checks to stored bindings.
func validBindings(bs []binding) error {
	for _, b := range bs {
		if err := checkReservation("binding", v1alpha1.DHCPStaticReservation{
			MAC: b.MAC, IP: b.IP, Hostname: b.Hostname,
			LeaseTime: b.LeaseTime, Gateway: b.Gateway, DNS: b.DNS, Options: b.Options,
		}); err != nil {
			return err
		}
	}
	return nil
}

func fmtErr(format string, args ...any) error { return fmt.Errorf(format, args...) }

// planDrain decides what dnsmasq must serve now. cur is what the spec asks for
// per segment. A service that was on last time and is off now keeps running for
// one lease time; a service switched back on cancels its drain. It returns the
// effective config per segment and the state to store.
//
// The drain exists so a guest that holds an address or a resolver from this
// gateway does not lose it the moment an admin switches the service off: it
// keeps working until its lease renews and it learns the new settings.
func planDrain(prev dnsmasqState, cur map[string]segmentConfig, curBindings map[string][]binding, now time.Time) (map[string]segmentConfig, dnsmasqState) {
	next := dnsmasqState{Applied: cur, Bindings: curBindings, Drain: map[string]drainEntry{}}

	// Carry forward drains that are still running.
	for ifName, d := range prev.Drain {
		if !now.Before(d.Until) {
			continue
		}
		c, has := cur[ifName]
		if d.DNS && has && c.DNS != nil {
			d.DNS = false
		}
		if d.DHCP && has && c.DHCP {
			d.DHCP = false
		}
		if d.DNS || d.DHCP {
			next.Drain[ifName] = d
		}
	}

	// Start a drain for each service that was on and is now off.
	for ifName, old := range prev.Applied {
		c, has := cur[ifName]
		dnsGone := old.DNS != nil && (!has || c.DNS == nil)
		dhcpGone := old.DHCP && (!has || !c.DHCP)
		if !dnsGone && !dhcpGone {
			continue
		}
		d, running := next.Drain[ifName]
		if !running {
			d = drainEntry{Retained: old}
		}
		if dnsGone && !d.DNS {
			d.Retained.DNS = old.DNS
		}
		if dhcpGone && !d.DHCP {
			keepDHCP(&d.Retained, old)
			d.Bindings = prev.Bindings[ifName]
		}
		d.DNS = d.DNS || dnsGone
		d.DHCP = d.DHCP || dhcpGone
		until := now.Add(leaseDuration(old.LeaseTime))
		if limit := now.Add(maxDrain); until.After(limit) {
			until = limit
		}
		if until.After(d.Until) {
			d.Until = until
		}
		next.Drain[ifName] = d
	}

	eff := make(map[string]segmentConfig, len(cur))
	for ifName, c := range cur {
		eff[ifName] = c
	}
	for ifName, d := range next.Drain {
		seg, has := eff[ifName]
		if !has {
			seg = segmentConfig{Iface: d.Retained.Iface, Network: d.Retained.Network, Address: d.Retained.Address}
		}
		if d.DNS {
			seg.DNS = d.Retained.DNS
		}
		if d.DHCP {
			keepDHCP(&seg, d.Retained)
		}
		eff[ifName] = seg
	}
	return eff, next
}

// keepDHCP copies the DHCP part of a config from src to dst.
func keepDHCP(dst *segmentConfig, src segmentConfig) {
	dst.DHCP = true
	dst.Range = src.Range
	dst.LeaseTime = src.LeaseTime
	dst.Nameservers = src.Nameservers
	dst.SearchDomains = src.SearchDomains
	dst.LocalDomain = src.LocalDomain
	dst.Options = src.Options
}

// drainEnd is the latest end among the drains, or nil when none is running.
func drainEnd(st dnsmasqState) *time.Time {
	var end *time.Time
	for _, d := range st.Drain {
		if end == nil || d.Until.After(*end) {
			u := d.Until
			end = &u
		}
	}
	return end
}

// leaseDuration reads a dnsmasq lease time: seconds, or a number with an
// m, h, d or w suffix. "infinite" and anything unreadable give defaultDrain.
func leaseDuration(s string) time.Duration {
	s = strings.TrimSpace(s)
	if s == "" || s == "infinite" {
		return defaultDrain
	}
	unit := time.Second
	if last := s[len(s)-1]; last < '0' || last > '9' {
		switch last {
		case 'm':
			unit = time.Minute
		case 'h':
			unit = time.Hour
		case 'd':
			unit = 24 * time.Hour
		case 'w':
			unit = 7 * 24 * time.Hour
		default:
			return defaultDrain
		}
		s = s[:len(s)-1]
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return defaultDrain
	}
	return time.Duration(n) * unit
}

// sortedKeys returns map keys in order, so the ConfigMap does not churn.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
