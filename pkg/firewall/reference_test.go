package firewall

// The reference evaluator is deliberately naive: it walks the rules in order
// for one packet, as the admin reads the policy. Flatten must agree with it.

func serviceMatches(r Rule, proto string, port int32) bool {
	if len(r.Services) == 0 {
		return true
	}
	for _, s := range r.Services {
		end := s.EndPort
		if end == 0 {
			end = s.Port
		}
		if s.Proto == proto && port >= s.Port && port <= end {
			return true
		}
	}
	return false
}

// decide is first match: the first rule whose peers hold the address and
// whose services hold the protocol and port decides. No match uses the default.
func decide(rules []Rule, defaultAllow bool, ip uint32, proto string, port int32) bool {
	for _, r := range rules {
		if contains(r.Peers, ip) && serviceMatches(r, proto, port) {
			return r.Allow
		}
	}
	return defaultAllow
}

// admits answers the same question from the flattened allow-only form, as OVN
// would: a packet passes when some allow entry holds the address and the port.
func admits(allows []Allow, restricted bool, ip uint32, proto string, port int32) bool {
	if !restricted {
		return true
	}
	for _, a := range allows {
		inPeers := false
		for _, c := range a.Peers {
			set, err := ParseCIDR(c)
			if err != nil {
				panic(err)
			}
			if contains(set, ip) {
				inPeers = true
				break
			}
		}
		if !inPeers {
			continue
		}
		if len(a.Ports) == 0 {
			return true // all protocols and ports, ICMP included
		}
		if proto == protoOther {
			continue // a port list cannot admit a protocol without ports
		}
		for _, p := range a.Ports {
			end := p.EndPort
			if end == 0 {
				end = p.Port
			}
			if p.Proto == proto && port >= p.Port && port <= end {
				return true
			}
		}
	}
	return false
}
