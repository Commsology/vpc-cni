package gwlb

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// Router paths the rendered config names.
const (
	tlsDir   = "/etc/gw-lb-tls"
	runLBDir = "/run/gw/lb"
)

// Rendered is the router's load balancer config.
type Rendered struct {
	HAProxy string // haproxy.cfg; "" when no listener is tcp, http or https
	LBJSON  []byte // lb.json: the VIPs to add and the UDP services
	Certs   []Cert // the TLS Secrets to project into the pod
}

// Cert is one certificate the router reads: the Secret's tls.crt is projected
// at File and its tls.key at File+".key", where HAProxy looks for it.
type Cert struct{ Secret, File string }

type vipJSON struct {
	Iface   string `json:"iface"`
	Address string `json:"address"`
}

type monitorJSON struct {
	Type     string `json:"type"`
	Port     int32  `json:"port"`
	Interval int32  `json:"interval"`
	Timeout  int32  `json:"timeout"`
	Retries  int32  `json:"retries"`
}

type memberJSON struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	Port    int32  `json:"port"`
	Weight  int32  `json:"weight"`
	Backup  bool   `json:"backup"`
}

type udpJSON struct {
	ID        string       `json:"id"`
	LB        string       `json:"lb"`
	Pool      string       `json:"pool"`
	Iface     string       `json:"iface"`
	Address   string       `json:"address"`
	Public    bool         `json:"public"`
	Port      int32        `json:"port"`
	Algorithm string       `json:"algorithm"`
	SNAT      string       `json:"snat"`
	Monitor   monitorJSON  `json:"monitor"`
	Members   []memberJSON `json:"members"`
}

type lbJSON struct {
	VIPs []vipJSON `json:"vips"`
	UDP  []udpJSON `json:"udp"`
}

// Render writes the router config of the admitted load balancers. members is
// keyed by load balancer, then pool. The output depends only on its input, in
// load balancer name order, then spec order.
func Render(admitted []Admitted, members map[string]map[string][]Member) Rendered {
	sorted := append([]Admitted(nil), admitted...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].LB.Name < sorted[j].LB.Name })

	doc := lbJSON{VIPs: []vipJSON{}, UDP: []udpJSON{}}
	seenVIP := map[vipJSON]bool{}
	var hap strings.Builder
	var certs []Cert
	for _, a := range sorted {
		if a.VIP {
			v := vipJSON{Iface: a.Bind.Iface, Address: a.Bind.Address + "/32"}
			if !seenVIP[v] {
				seenVIP[v] = true
				doc.VIPs = append(doc.VIPs, v)
			}
		}
		pools := map[string]v1alpha1.LBPool{}
		for _, p := range a.LB.Spec.Pools {
			pools[p.Name] = p
		}
		used := map[string]bool{}
		for _, l := range a.LB.Spec.Listeners {
			if l.Protocol == "udp" {
				doc.UDP = append(doc.UDP, udpService(a, l, pools[l.Pool], members[a.LB.Name][l.Pool]))
				continue
			}
			c := frontend(&hap, a, l)
			certs = append(certs, c...)
			used[l.Pool] = true
			for _, r := range l.Rules {
				if r.Action == "forward" {
					used[r.Pool] = true
				}
			}
		}
		for _, p := range a.LB.Spec.Pools {
			if used[p.Name] {
				backend(&hap, a.LB, p, members[a.LB.Name][p.Name])
			}
		}
	}
	out := Rendered{Certs: certs}
	if hap.Len() > 0 {
		out.HAProxy = haproxyHead + hap.String()
	}
	out.LBJSON, _ = json.Marshal(doc)
	out.LBJSON = append(out.LBJSON, '\n')
	return out
}

const haproxyHead = `global
    master-worker
    pidfile ` + runLBDir + `/haproxy.pid
    stats socket ` + runLBDir + `/haproxy.sock mode 600 level admin
    maxconn 20000

defaults
    timeout connect 5s
    timeout client 50s
    timeout server 50s
`

func mode(protocol string) string {
	if protocol == "http" || protocol == "https" {
		return "http"
	}
	return "tcp"
}

// frontend writes one listener and returns the certificate it needs.
func frontend(b *strings.Builder, a Admitted, l v1alpha1.LBListener) []Cert {
	fmt.Fprintf(b, "\nfrontend fe:%s:%s\n    mode %s\n", a.LB.Name, l.Name, mode(l.Protocol))
	bind := fmt.Sprintf("%s:%d", a.Bind.Address, l.Port)
	var certs []Cert
	if l.Protocol == "https" {
		c := Cert{Secret: l.TLS.SecretRef, File: a.LB.Name + "_" + l.Name + ".pem"}
		certs = append(certs, c)
		bind += " ssl crt " + tlsDir + "/" + c.File
	}
	fmt.Fprintf(b, "    bind %s\n", bind)
	if l.MaxConnections > 0 {
		fmt.Fprintf(b, "    maxconn %d\n", l.MaxConnections)
	}
	if l.IdleTimeoutSeconds > 0 {
		fmt.Fprintf(b, "    timeout client %ds\n", l.IdleTimeoutSeconds)
	}
	for i, r := range l.Rules {
		var conds []string
		if h := r.Match.Host; h != "" {
			// The port a client may add ("name:port") is not part of the name;
			// a wildcard "*.example.com" matches any name ending ".example.com".
			if strings.HasPrefix(h, "*.") {
				conds = append(conds, "req.hdr(host),field(1,:) -m end -i "+h[1:])
			} else {
				conds = append(conds, "req.hdr(host),field(1,:) -i "+h)
			}
		}
		if r.Match.Path != "" {
			conds = append(conds, "path_beg "+r.Match.Path)
		}
		if r.Match.Header != "" {
			c := "hdr_cnt(" + r.Match.Header + ") gt 0"
			if r.Match.HeaderValue != "" {
				c = "hdr(" + r.Match.Header + ") -m str " + r.Match.HeaderValue
			}
			conds = append(conds, c)
		}
		// Every condition must match: one acl per condition, all named in the if.
		var names []string
		for j, c := range conds {
			n := fmt.Sprintf("r%d_%d", i, j)
			names = append(names, n)
			fmt.Fprintf(b, "    acl %s %s\n", n, c)
		}
		// HAProxy runs every http-request rule before any use_backend, whatever
		// the order they are written in. So the first rule that matches records
		// its index, and each action runs only on its own index: the first match
		// decides, as on a VPC load balancer.
		fmt.Fprintf(b, "    http-request set-var(txn.lb_rule) int(%d) if !{ var(txn.lb_rule) -m found } %s\n", i, strings.Join(names, " "))
	}
	// The http-request actions first, then use_backend, the order HAProxy runs them in.
	for i, r := range l.Rules {
		mine := fmt.Sprintf("{ var(txn.lb_rule) -m int %d }", i)
		switch r.Action {
		case "reject":
			fmt.Fprintf(b, "    http-request deny deny_status 403 if %s\n", mine)
		case "redirect":
			code := r.RedirectCode
			if code == 0 {
				code = 302
			}
			fmt.Fprintf(b, "    http-request redirect location %s code %d if %s\n", r.RedirectURL, code, mine)
		}
	}
	for i, r := range l.Rules {
		if r.Action == "forward" {
			fmt.Fprintf(b, "    use_backend be:%s:%s if { var(txn.lb_rule) -m int %d }\n", a.LB.Name, r.Pool, i)
		}
	}
	fmt.Fprintf(b, "    default_backend be:%s:%s\n", a.LB.Name, l.Pool)
	return certs
}

func monitorTiming(m v1alpha1.LBMonitor) (interval, timeout, retries int32) {
	interval, timeout, retries = m.IntervalSeconds, m.TimeoutSeconds, m.MaxRetries
	if interval == 0 {
		interval = 5
	}
	if timeout == 0 {
		timeout = 2
	}
	if retries == 0 {
		retries = 2
	}
	return
}

func backend(b *strings.Builder, lb v1alpha1.VPCLoadBalancer, p v1alpha1.LBPool, ms []Member) {
	fmt.Fprintf(b, "\nbackend be:%s:%s\n    mode %s\n", lb.Name, p.Name, mode(p.Protocol))
	switch {
	case p.Persistence == "source_ip":
		b.WriteString("    balance source\n")
	case p.Algorithm == "least_connections":
		b.WriteString("    balance leastconn\n")
	default:
		b.WriteString("    balance roundrobin\n")
	}
	cookie := p.Persistence == "cookie" && mode(p.Protocol) == "http"
	if cookie {
		b.WriteString("    cookie GWLB insert indirect nocache\n")
	}
	interval, timeout, retries := monitorTiming(p.Monitor)
	fmt.Fprintf(b, "    timeout check %ds\n", timeout)
	if p.Monitor.Type == "http" || p.Monitor.Type == "https" {
		path := p.Monitor.Path
		if path == "" {
			path = "/"
		}
		b.WriteString("    option httpchk\n")
		fmt.Fprintf(b, "    http-check send meth GET uri %s\n", path)
		fmt.Fprintf(b, "    http-check expect rstatus %s\n", expectRegex(p.Monitor.ExpectedCodes))
	}
	if lb.Spec.SourceNAT == "transparent" {
		b.WriteString("    source 0.0.0.0 usesrc clientip\n")
	}
	for _, m := range ms {
		line := fmt.Sprintf("    server %s %s:%d", m.Name, m.Address, m.Port)
		if algorithmWeighted(p) {
			line += fmt.Sprintf(" weight %d", m.Weight)
		}
		line += fmt.Sprintf(" check inter %ds fall %d rise %d", interval, retries, retries)
		if p.Monitor.Port != 0 {
			line += fmt.Sprintf(" port %d", p.Monitor.Port)
		}
		if p.Monitor.Type == "https" {
			line += " check-ssl"
		}
		if p.Protocol == "https" || p.Monitor.Type == "https" {
			line += " ssl verify none"
		}
		if cookie {
			line += " cookie " + m.Name
		}
		switch p.ProxyProtocol {
		case "v1":
			line += " send-proxy"
		case "v2":
			line += " send-proxy-v2"
		}
		if m.Backup {
			line += " backup"
		}
		b.WriteString(line + "\n")
	}
}

func algorithmWeighted(p v1alpha1.LBPool) bool { return p.Algorithm == "weighted_round_robin" }

func udpService(a Admitted, l v1alpha1.LBListener, p v1alpha1.LBPool, ms []Member) udpJSON {
	alg := "round_robin"
	switch {
	case p.Persistence == "source_ip":
		alg = "source_ip"
	case algorithmWeighted(p):
		alg = "weighted"
	}
	snat := a.LB.Spec.SourceNAT
	if snat == "" {
		snat = "automap"
	}
	interval, timeout, retries := monitorTiming(p.Monitor)
	port := p.Monitor.Port
	if port == 0 {
		port = p.Members.Port
	}
	out := udpJSON{
		ID: a.LB.Name + ":" + l.Name, LB: a.LB.Name, Pool: p.Name, Iface: a.Bind.Iface, Address: a.Bind.Address,
		Public: a.Bind.Public, Port: l.Port, Algorithm: alg, SNAT: snat,
		Monitor: monitorJSON{Type: p.Monitor.Type, Port: port, Interval: interval, Timeout: timeout, Retries: retries},
		Members: []memberJSON{},
	}
	for _, m := range ms {
		out.Members = append(out.Members, memberJSON(m))
	}
	return out
}

// expectRegex turns expected codes such as "200-299,301" into an anchored
// regular expression, a full decade or hundred written as one class. Empty
// means 200-399.
func expectRegex(codes string) string {
	if codes == "" {
		codes = "200-399"
	}
	set := map[int]bool{}
	for _, part := range strings.Split(codes, ",") {
		lo, hi := part, part
		if i := strings.Index(part, "-"); i > 0 {
			lo, hi = part[:i], part[i+1:]
		}
		l, _ := strconv.Atoi(lo)
		h, _ := strconv.Atoi(hi)
		for c := l; c <= h; c++ {
			set[c] = true
		}
	}
	var alts []string
	for hundred := 100; hundred < 600; hundred += 100 {
		if all(set, hundred, 100) {
			alts = append(alts, fmt.Sprintf("%d[0-9][0-9]", hundred/100))
			continue
		}
		for decade := hundred; decade < hundred+100; decade += 10 {
			if all(set, decade, 10) {
				alts = append(alts, fmt.Sprintf("%d[0-9]", decade/10))
				continue
			}
			for c := decade; c < decade+10; c++ {
				if set[c] {
					alts = append(alts, strconv.Itoa(c))
				}
			}
		}
	}
	return "^(" + strings.Join(alts, "|") + ")$"
}

func all(set map[int]bool, from, n int) bool {
	for c := from; c < from+n; c++ {
		if !set[c] {
			return false
		}
	}
	return true
}
