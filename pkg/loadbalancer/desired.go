package loadbalancer

import (
	"regexp"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// Health check defaults, the same as the VPC's own.
const (
	defaultMonitorDelay   = 5
	defaultMonitorTimeout = 2
	defaultMonitorRetries = 2
	defaultRedirectCode   = 301
)

var persistence = map[string]string{"": "", "none": "", "source_ip": "source_ip", "cookie": "http_cookie"}

var proxyProtocol = map[string]string{"": "disabled", "none": "disabled", "v1": "v1", "v2": "v2"}

// Desired turns the spec into VPC pools, listeners and, per listener name,
// the listener's policies. Listeners keep the order of the spec. members
// holds each pool's members by pool name.
func Desired(spec v1alpha1.VPCLoadBalancerSpec, members map[string][]vpc.LBMemberSpec) (pools []vpc.LBPoolSpec, ls []vpc.LBListenerSpec, policies map[string][]vpc.LBPolicySpec) {
	for _, p := range spec.Pools {
		algorithm := p.Algorithm
		if algorithm == "" {
			algorithm = "round_robin"
		}
		mon := vpc.LBMonitorSpec{
			Type: p.Monitor.Type, Port: int64(p.Monitor.Port),
			Delay: orDefault(p.Monitor.IntervalSeconds, defaultMonitorDelay), Timeout: orDefault(p.Monitor.TimeoutSeconds, defaultMonitorTimeout),
			MaxRetries: orDefault(p.Monitor.MaxRetries, defaultMonitorRetries),
		}
		if p.Monitor.Type == "http" || p.Monitor.Type == "https" {
			// The VPC stores "/" when no path is sent.
			mon.URLPath = p.Monitor.Path
			if mon.URLPath == "" {
				mon.URLPath = "/"
			}
		}
		pools = append(pools, vpc.LBPoolSpec{
			Name: p.Name, Protocol: p.Protocol, Algorithm: algorithm,
			Persistence: persistence[p.Persistence], ProxyProtocol: proxyProtocol[p.ProxyProtocol],
			Monitor: mon, Members: members[p.Name],
		})
	}
	policies = map[string][]vpc.LBPolicySpec{}
	for _, l := range spec.Listeners {
		out := vpc.LBListenerSpec{
			Protocol: l.Protocol, Port: int64(l.Port), ConnectionLimit: int64(l.MaxConnections),
			IdleTimeout: int64(l.IdleTimeoutSeconds), DefaultPool: l.Pool,
		}
		if l.TLS != nil {
			out.CertificateCRN = l.TLS.SecretsManagerCRN
		}
		ls = append(ls, out)
		for i, r := range l.Rules {
			policies[l.Name] = append(policies[l.Name], policy(r, int64(i+1)))
		}
	}
	return pools, ls, policies
}

func policy(r v1alpha1.LBRule, priority int64) vpc.LBPolicySpec {
	p := vpc.LBPolicySpec{Name: r.Name, Action: r.Action, Priority: priority}
	switch r.Action {
	case "forward":
		p.TargetPool = r.Pool
	case "redirect":
		p.RedirectURL = r.RedirectURL
		p.RedirectCode = int64(r.RedirectCode)
		if p.RedirectCode == 0 {
			p.RedirectCode = defaultRedirectCode
		}
	}
	if r.Match.Host != "" {
		p.Rules = append(p.Rules, vpc.LBPolicyRuleSpec{Type: "hostname", Condition: "equals", Value: r.Match.Host})
	}
	if r.Match.Path != "" {
		// A path matches as a prefix, as in NSX-T; the VPC has no prefix match.
		p.Rules = append(p.Rules, vpc.LBPolicyRuleSpec{Type: "path", Condition: "matches_regex", Value: "^" + regexp.QuoteMeta(r.Match.Path)})
	}
	if r.Match.Header != "" {
		p.Rules = append(p.Rules, vpc.LBPolicyRuleSpec{Type: "header", Condition: "equals", Field: r.Match.Header, Value: r.Match.HeaderValue})
	}
	return p
}

func orDefault(v int32, d int64) int64 {
	if v == 0 {
		return d
	}
	return int64(v)
}
