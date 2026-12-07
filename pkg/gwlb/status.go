package gwlb

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
)

// maxRejectedText caps the router's rejection text before it reaches a status.
const maxRejectedText = 300

// MemberHealth is one member as the router serves it.
type MemberHealth struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	Port    int32  `json:"port"`
	Health  string `json:"health"` // ok, faulted or unknown
}

// RouterReport is what the router says about its load balancers: the reason
// its last config was refused, and each load balancer's pools.
type RouterReport struct {
	Rejected string
	LBs      map[string]map[string][]MemberHealth // load balancer → pool → members
}

// ParseRouterLB reads the "lb" part of the router's status snapshot. The text
// can quote a config line, so it is cut to printable characters and capped.
func ParseRouterLB(b []byte) (RouterReport, error) {
	var doc struct {
		LB struct {
			Rejected string `json:"rejected"`
			LBs      map[string]struct {
				Pools map[string][]MemberHealth `json:"pools"`
			} `json:"lbs"`
		} `json:"lb"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return RouterReport{}, fmt.Errorf("parse router load balancer status: %w", err)
	}
	out := RouterReport{Rejected: tame(doc.LB.Rejected), LBs: map[string]map[string][]MemberHealth{}}
	for name, l := range doc.LB.LBs {
		out.LBs[name] = l.Pools
	}
	return out, nil
}

func tame(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) {
			continue
		}
		if b.Len()+len(string(r)) > maxRejectedText {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}
