// Package firewall turns WorkloadGroups and FirewallPolicies into the
// allow-only rules that OVN can enforce. It has no cluster access: everything
// here is a pure function of its inputs.
package firewall

import (
	"fmt"
	"math/bits"
	"net"
	"sort"
	"strings"
)

type interval struct{ lo, hi uint32 }

// IPSet is a set of IPv4 addresses, kept as sorted, disjoint, non-adjacent
// intervals. The zero value is the empty set.
type IPSet struct{ iv []interval }

// ParseCIDR returns the addresses of an IPv4 CIDR. Host bits are masked off,
// as NetworkPolicy does.
func ParseCIDR(s string) (IPSet, error) {
	_, n, err := net.ParseCIDR(s)
	if err != nil || strings.Contains(s, ":") || n.IP.To4() == nil {
		return IPSet{}, fmt.Errorf("%q is not an IPv4 CIDR", s)
	}
	ones, _ := n.Mask.Size()
	lo := ipToUint(n.IP.To4())
	size := uint64(1) << (32 - ones)
	return IPSet{iv: []interval{{lo, uint32(uint64(lo) + size - 1)}}}, nil
}

// Full is every IPv4 address.
func Full() IPSet { return IPSet{iv: []interval{{0, ^uint32(0)}}} }

func ipToUint(ip net.IP) uint32 {
	return uint32(ip[0])<<24 | uint32(ip[1])<<16 | uint32(ip[2])<<8 | uint32(ip[3])
}

func normalize(iv []interval) []interval {
	if len(iv) == 0 {
		return nil
	}
	sort.Slice(iv, func(i, j int) bool { return iv[i].lo < iv[j].lo })
	out := []interval{iv[0]}
	for _, x := range iv[1:] {
		last := &out[len(out)-1]
		// Merge when overlapping or touching. The uint64 sum avoids a wrap at 255.255.255.255.
		if uint64(x.lo) <= uint64(last.hi)+1 {
			if x.hi > last.hi {
				last.hi = x.hi
			}
			continue
		}
		out = append(out, x)
	}
	return out
}

// Union returns the addresses in either set.
func (a IPSet) Union(b IPSet) IPSet {
	all := make([]interval, 0, len(a.iv)+len(b.iv))
	all = append(all, a.iv...)
	all = append(all, b.iv...)
	return IPSet{iv: normalize(all)}
}

// Subtract returns the addresses of a that are not in b.
func (a IPSet) Subtract(b IPSet) IPSet {
	var out []interval
	j := 0
	for _, x := range a.iv {
		lo := uint64(x.lo)
		hi := uint64(x.hi)
		for j < len(b.iv) && uint64(b.iv[j].hi) < lo {
			j++
		}
		k := j
		for lo <= hi && k < len(b.iv) && uint64(b.iv[k].lo) <= hi {
			if uint64(b.iv[k].lo) > lo {
				out = append(out, interval{uint32(lo), b.iv[k].lo - 1})
			}
			lo = uint64(b.iv[k].hi) + 1
			k++
		}
		if lo <= hi {
			out = append(out, interval{uint32(lo), uint32(hi)})
		}
	}
	return IPSet{iv: out}
}

// Intersect returns the addresses in both sets.
func (a IPSet) Intersect(b IPSet) IPSet {
	var out []interval
	i, j := 0, 0
	for i < len(a.iv) && j < len(b.iv) {
		lo, hi := a.iv[i].lo, a.iv[i].hi
		if b.iv[j].lo > lo {
			lo = b.iv[j].lo
		}
		if b.iv[j].hi < hi {
			hi = b.iv[j].hi
		}
		if lo <= hi {
			out = append(out, interval{lo, hi})
		}
		if a.iv[i].hi < b.iv[j].hi {
			i++
		} else {
			j++
		}
	}
	return IPSet{iv: out}
}

// Empty reports whether the set has no addresses.
func (a IPSet) Empty() bool { return len(a.iv) == 0 }

// Equal reports whether both sets hold the same addresses.
func (a IPSet) Equal(b IPSet) bool {
	if len(a.iv) != len(b.iv) {
		return false
	}
	for i := range a.iv {
		if a.iv[i] != b.iv[i] {
			return false
		}
	}
	return true
}

// CIDRs returns the smallest list of CIDRs that covers the set exactly, in
// address order.
func (a IPSet) CIDRs() []string {
	var out []string
	for _, x := range a.iv {
		lo, hi := uint64(x.lo), uint64(x.hi)
		for lo <= hi {
			// The largest aligned block that starts at lo and ends at or before hi.
			size := uint64(1) << 32
			if lo != 0 {
				size = uint64(1) << bits.TrailingZeros64(lo)
			}
			for lo+size-1 > hi {
				size >>= 1
			}
			out = append(out, fmt.Sprintf("%d.%d.%d.%d/%d", byte(lo>>24), byte(lo>>16), byte(lo>>8), byte(lo), 32-bits.TrailingZeros64(size)))
			lo += size
		}
	}
	return out
}

// contains reports whether the address is in the set.
func contains(s IPSet, ip uint32) bool {
	for _, x := range s.iv {
		if ip >= x.lo && ip <= x.hi {
			return true
		}
	}
	return false
}
