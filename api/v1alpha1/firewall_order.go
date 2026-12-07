package v1alpha1

import "sort"

// OrderedRules is the order the router applies the rules in: lowest priority
// first, list order for a tie. The router, the trace and the console all use it.
func (f *GatewayFirewall) OrderedRules() []FirewallRule {
	rules := append([]FirewallRule(nil), f.Rules...)
	sort.SliceStable(rules, func(i, j int) bool { return rules[i].Priority < rules[j].Priority })
	return rules
}
