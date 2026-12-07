package firewall

import (
	"encoding/json"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// loggingRank orders the OVN log levels, most severe first. A higher rank logs more.
var loggingRank = map[string]int{"alert": 1, "warning": 2, "notice": 3, "info": 4, "debug": 5}

// NamespaceLogging returns, for each namespace that holds a VM an active
// policy with spec.logging applies to, the value of the OVN acl-logging
// annotation to put on that Namespace. OVN reads the annotation on the
// Namespace only, so logging is per namespace: every VM in it is logged.
// When policies disagree the more verbose level wins for each verdict.
// It expects validated policies.
func NamespaceLogging(policies []v1alpha1.FirewallPolicy, groups map[string]Resolved) map[string]string {
	type levels struct{ allow, deny string }
	byNS := map[string]*levels{}
	louder := func(cur, next string) string {
		if loggingRank[next] > loggingRank[cur] {
			return next
		}
		return cur
	}
	for _, p := range policies {
		if p.Spec.Suspended || p.Spec.Logging == nil {
			continue
		}
		for _, g := range p.Spec.AppliedTo {
			for _, m := range groups[g].Members {
				l := byNS[m.Namespace]
				if l == nil {
					l = &levels{}
					byNS[m.Namespace] = l
				}
				l.allow = louder(l.allow, p.Spec.Logging.Allow)
				l.deny = louder(l.deny, p.Spec.Logging.Deny)
			}
		}
	}
	out := map[string]string{}
	for ns, l := range byNS {
		if l.allow == "" && l.deny == "" {
			continue
		}
		v := map[string]string{}
		if l.allow != "" {
			v["allow"] = l.allow
		}
		if l.deny != "" {
			v["deny"] = l.deny
		}
		raw, _ := json.Marshal(v)
		out[ns] = string(raw)
	}
	return out
}
