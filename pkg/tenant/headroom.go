package tenant

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// AccountLimits are the shared VPC account limits the operator cannot read from
// the API, set by the operator's admin. PlatformReservePercent is the share of
// each limit held back for platform namespaces.
type AccountLimits struct {
	FloatingIPsPerZone           int32
	PublicAddressRangesPerRegion int32
	LoadBalancersPerRegion       int32
	SiteVPNsPerZone              int32
	SiteVPNsPerRegion            int32
	PlatformReservePercent       int32
}

// ParseAccountLimits reads "key=value,key=value". An empty string gives the
// defaults. An unknown key or a bad number is an error that names the key.
func ParseAccountLimits(s string) (AccountLimits, error) {
	l := AccountLimits{FloatingIPsPerZone: 40, PublicAddressRangesPerRegion: 5, LoadBalancersPerRegion: 50, SiteVPNsPerZone: 3, SiteVPNsPerRegion: 9, PlatformReservePercent: 10}
	if strings.TrimSpace(s) == "" {
		return l, nil
	}
	for _, kv := range strings.Split(s, ",") {
		key, val, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if !ok {
			return l, fmt.Errorf("account limit %q: want key=value", kv)
		}
		n, err := strconv.ParseInt(strings.TrimSpace(val), 10, 32)
		if err != nil || n < 0 {
			return l, fmt.Errorf("account limit %q: %q is not a whole number of zero or more", key, val)
		}
		switch key {
		case "floatingIPsPerZone":
			l.FloatingIPsPerZone = int32(n)
		case "publicAddressRangesPerRegion":
			l.PublicAddressRangesPerRegion = int32(n)
		case "loadBalancersPerRegion":
			l.LoadBalancersPerRegion = int32(n)
		case "siteVPNsPerZone":
			l.SiteVPNsPerZone = int32(n)
		case "siteVPNsPerRegion":
			l.SiteVPNsPerRegion = int32(n)
		case "platformReservePercent":
			if n > 90 {
				return l, fmt.Errorf("account limit %q: %d is above 90", key, n)
			}
			l.PlatformReservePercent = int32(n)
		default:
			return l, fmt.Errorf("account limit %q: unknown key", key)
		}
	}
	return l, nil
}

// reserve is the part of limit held back for the platform, rounded up.
func reserve(limit, percent int32) int32 {
	return (limit*percent + 99) / 100
}

// HeadroomReader works out how much of each shared account limit a tenant
// create may still take. It counts every floating IP in the zone and every
// public address range, load balancer and VPN gateway in the region, whoever made them, and holds back the
// platform reserve. It implements HeadroomSource.
type HeadroomReader struct {
	VPC    vpc.Client
	Zone   string
	Limits AccountLimits
	TTL    time.Duration
	Now    func() time.Time

	mu   sync.Mutex
	last v1alpha1.AccountHeadroom
	ok   bool
}

// Headroom returns the cached value while it is fresh. If a read fails it
// returns the error and keeps the last good value for Last.
func (h *HeadroomReader) Headroom(ctx context.Context) (v1alpha1.AccountHeadroom, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.Now()
	if h.ok && now.Sub(h.last.CheckedAt.Time) < h.TTL {
		return h.last, nil
	}
	fips, err := h.VPC.ListFloatingIPs(ctx)
	if err != nil {
		return v1alpha1.AccountHeadroom{}, fmt.Errorf("list floating IPs: %w", err)
	}
	ranges, err := h.VPC.ListAllPublicAddressRanges(ctx)
	if err != nil {
		return v1alpha1.AccountHeadroom{}, fmt.Errorf("list public address ranges: %w", err)
	}
	lbs, err := h.VPC.ListLoadBalancers(ctx)
	if err != nil {
		return v1alpha1.AccountHeadroom{}, fmt.Errorf("list load balancers: %w", err)
	}
	vpns, err := h.VPC.ListVPNGateways(ctx)
	if err != nil {
		return v1alpha1.AccountHeadroom{}, fmt.Errorf("list VPN gateways: %w", err)
	}
	inZone := int32(0)
	for _, f := range fips {
		if f.Zone == h.Zone {
			inZone++
		}
	}
	vpnInZone := int32(0)
	for _, g := range vpns {
		if g.Zone == h.Zone {
			vpnInZone++
		}
	}
	left := func(limit, used int32) *int32 {
		n := max(limit-reserve(limit, h.Limits.PlatformReservePercent)-used, 0)
		return &n
	}
	at := metav1.NewTime(now)
	// A VPN gateway is limited per zone and per region; the lower one is what is left.
	vpnLeft := left(h.Limits.SiteVPNsPerZone, vpnInZone)
	if region := left(h.Limits.SiteVPNsPerRegion, int32(len(vpns))); *region < *vpnLeft {
		vpnLeft = region
	}
	h.last = v1alpha1.AccountHeadroom{
		FloatingIPs:         left(h.Limits.FloatingIPsPerZone, inZone),
		PublicAddressRanges: left(h.Limits.PublicAddressRangesPerRegion, int32(len(ranges))),
		LoadBalancers:       left(h.Limits.LoadBalancersPerRegion, int32(len(lbs))),
		SiteVPNs:            vpnLeft,
		CheckedAt:           &at,
	}
	h.ok = true
	return h.last, nil
}

// Last returns the last good headroom, for the status writer to show while the
// VPC API is down.
func (h *HeadroomReader) Last() (v1alpha1.AccountHeadroom, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.last, h.ok
}
