package tenant

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func TestParseAccountLimits_Defaults(t *testing.T) {
	got, err := ParseAccountLimits("")
	want := AccountLimits{FloatingIPsPerZone: 40, PublicAddressRangesPerRegion: 5, LoadBalancersPerRegion: 50, SiteVPNsPerZone: 3, SiteVPNsPerRegion: 9, PlatformReservePercent: 10}
	if err != nil || got != want {
		t.Fatalf("ParseAccountLimits(\"\") = %+v, %v; want %+v", got, err, want)
	}
}

func TestParseAccountLimits_Overrides(t *testing.T) {
	got, err := ParseAccountLimits("floatingIPsPerZone=60,platformReservePercent=20")
	want := AccountLimits{FloatingIPsPerZone: 60, PublicAddressRangesPerRegion: 5, LoadBalancersPerRegion: 50, SiteVPNsPerZone: 3, SiteVPNsPerRegion: 9, PlatformReservePercent: 20}
	if err != nil || got != want {
		t.Fatalf("got %+v, %v; want %+v", got, err, want)
	}
}

func TestParseAccountLimits_BadKey(t *testing.T) {
	for _, s := range []string{"floatingIPsPerZon=40", "floatingIPsPerZone=forty", "floatingIPsPerZone", "platformReservePercent=91", "platformReservePercent=-1", "floatingIPsPerZone=-3"} {
		if _, err := ParseAccountLimits(s); err == nil {
			t.Errorf("ParseAccountLimits(%q) should fail so the operator refuses to start", s)
		}
	}
}

func TestParseAccountLimits_NamesTheBadKey(t *testing.T) {
	_, err := ParseAccountLimits("floatingIPsPerZon=40")
	if err == nil || !strings.Contains(err.Error(), "floatingIPsPerZon") {
		t.Fatalf("error should name the key, got %v", err)
	}
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func fips(zone string, n int) []vpc.FloatingIP {
	out := make([]vpc.FloatingIP, n)
	for i := range out {
		out[i] = vpc.FloatingIP{ID: zone, Zone: zone}
	}
	return out
}

func readerWithVPC(m *vpc.MockClient, c *clock) *HeadroomReader {
	// The reader also counts load balancers and VPN gateways; a test that does
	// not care about them gets an account that holds none.
	if m.ListLoadBalancersFn == nil {
		m.ListLoadBalancersFn = func(context.Context) ([]vpc.LoadBalancer, error) { return nil, nil }
	}
	if m.ListVPNGatewaysFn == nil {
		m.ListVPNGatewaysFn = func(context.Context) ([]vpc.VPNGateway, error) { return nil, nil }
	}
	lim, _ := ParseAccountLimits("")
	return &HeadroomReader{VPC: m, Zone: "eu-de-3", Limits: lim, TTL: time.Minute, Now: c.now}
}

func TestHeadroom_SubtractsReserve(t *testing.T) {
	m := vpc.NewMockClient()
	m.ListFloatingIPsFn = func(context.Context) ([]vpc.FloatingIP, error) { return fips("eu-de-3", 30), nil }
	m.ListAllPublicAddressRangesFn = func(context.Context) ([]vpc.PublicAddressRange, error) {
		return []vpc.PublicAddressRange{{ID: "a"}, {ID: "b"}}, nil
	}
	h, err := readerWithVPC(m, &clock{epoch}).Headroom(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if *h.FloatingIPs != 6 || *h.PublicAddressRanges != 2 {
		t.Fatalf("headroom = %d fips, %d ranges; want 6 (40-30-4 reserved) and 2 (5-2-1 reserved)", *h.FloatingIPs, *h.PublicAddressRanges)
	}
	if h.CheckedAt == nil || !h.CheckedAt.Time.Equal(epoch) {
		t.Fatalf("CheckedAt = %v, want the read time", h.CheckedAt)
	}
}

func TestHeadroom_CountsOnlyOwnZone(t *testing.T) {
	m := vpc.NewMockClient()
	m.ListFloatingIPsFn = func(context.Context) ([]vpc.FloatingIP, error) {
		return append(fips("eu-de-2", 20), fips("eu-de-3", 10)...), nil
	}
	m.ListAllPublicAddressRangesFn = func(context.Context) ([]vpc.PublicAddressRange, error) { return nil, nil }
	h, err := readerWithVPC(m, &clock{epoch}).Headroom(context.Background())
	if err != nil || *h.FloatingIPs != 26 {
		t.Fatalf("headroom = %v, %v; want 26 (40-10-4): only this zone counts", h.FloatingIPs, err)
	}
}

func TestHeadroom_CachedFor60s(t *testing.T) {
	m := vpc.NewMockClient()
	m.ListFloatingIPsFn = func(context.Context) ([]vpc.FloatingIP, error) { return nil, nil }
	m.ListAllPublicAddressRangesFn = func(context.Context) ([]vpc.PublicAddressRange, error) { return nil, nil }
	c := &clock{epoch}
	r := readerWithVPC(m, c)
	for i := 0; i < 3; i++ {
		if _, err := r.Headroom(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if n := m.CallCount("ListFloatingIPs"); n != 1 {
		t.Fatalf("%d list calls within the TTL, want 1", n)
	}
	c.t = epoch.Add(61 * time.Second)
	if _, err := r.Headroom(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := m.CallCount("ListFloatingIPs"); n != 2 {
		t.Fatalf("%d list calls after the TTL, want 2", n)
	}
}

func TestHeadroom_NeverNegative(t *testing.T) {
	m := vpc.NewMockClient()
	m.ListFloatingIPsFn = func(context.Context) ([]vpc.FloatingIP, error) { return fips("eu-de-3", 39), nil }
	m.ListAllPublicAddressRangesFn = func(context.Context) ([]vpc.PublicAddressRange, error) {
		return make([]vpc.PublicAddressRange, 7), nil
	}
	h, err := readerWithVPC(m, &clock{epoch}).Headroom(context.Background())
	if err != nil || *h.FloatingIPs != 0 || *h.PublicAddressRanges != 0 {
		t.Fatalf("headroom = %v, %v; an account past its limit has zero left, not a negative number", h, err)
	}
}

func TestHeadroom_ErrorKeepsLast(t *testing.T) {
	m := vpc.NewMockClient()
	fail := false
	m.ListFloatingIPsFn = func(context.Context) ([]vpc.FloatingIP, error) {
		if fail {
			return nil, errors.New("vpc down")
		}
		return fips("eu-de-3", 10), nil
	}
	m.ListAllPublicAddressRangesFn = func(context.Context) ([]vpc.PublicAddressRange, error) { return nil, nil }
	c := &clock{epoch}
	r := readerWithVPC(m, c)
	if _, ok := r.Last(); ok {
		t.Fatal("no headroom has been read yet")
	}
	if _, err := r.Headroom(context.Background()); err != nil {
		t.Fatal(err)
	}
	fail, c.t = true, epoch.Add(2*time.Minute)
	if _, err := r.Headroom(context.Background()); err == nil {
		t.Fatal("a failed read must return the error so tenant creates wait")
	}
	last, ok := r.Last()
	if !ok || *last.FloatingIPs != 26 {
		t.Fatalf("Last = %+v, %v; want the last good value (26)", last, ok)
	}
}

func TestReserveRoundsUp(t *testing.T) {
	if got := reserve(5, 10); got != 1 {
		t.Errorf("reserve(5,10) = %d, want 1", got)
	}
	if got := reserve(40, 10); got != 4 {
		t.Errorf("reserve(40,10) = %d, want 4", got)
	}
	if got := reserve(40, 0); got != 0 {
		t.Errorf("reserve(40,0) = %d, want 0", got)
	}
}
