package main

import (
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"reflect"
	"sort"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
)

// Finding is one difference between the two sites. Fail is false for a warning.
type Finding struct {
	Fail                        bool
	Kind, Namespace, Name, What string
}

func (f Finding) String() string {
	level := "WARN"
	if f.Fail {
		level = "FAIL"
	}
	obj := f.Name
	if f.Namespace != "" {
		obj = f.Namespace + "/" + f.Name
	}
	return fmt.Sprintf("%s %s %s: %s", level, f.Kind, obj, f.What)
}

// Load reads a multi-document YAML file, such as `kubectl kustomize` output.
func Load(path string) ([]*unstructured.Unstructured, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	dec := utilyaml.NewYAMLOrJSONDecoder(f, 4096)
	var out []*unstructured.Unstructured
	for {
		obj := map[string]any{}
		if err := dec.Decode(&obj); err != nil {
			if errors.Is(err, io.EOF) {
				return out, nil
			}
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if len(obj) > 0 {
			out = append(out, &unstructured.Unstructured{Object: obj})
		}
	}
}

const (
	kindCUDN = "ClusterUserDefinedNetwork"
	kindGW   = "VPCNetworkGateway"
	kindVM   = "VPCVirtualMachine"
	kindSite = "VPCSite"
)

type key struct{ kind, ns, name string }

type render struct {
	site  string
	objs  map[key]*unstructured.Unstructured
	sites []*unstructured.Unstructured
}

func index(site string, objs []*unstructured.Unstructured) render {
	r := render{site: site, objs: map[key]*unstructured.Unstructured{}}
	for _, o := range objs {
		if o.GetKind() == kindSite {
			r.sites = append(r.sites, o)
			continue
		}
		r.objs[key{o.GetKind(), o.GetNamespace(), o.GetName()}] = o
	}
	return r
}

// localNet reports whether the render has a CUDN of this name with the
// Localnet topology. A name that is not found counts as not LocalNet, so its
// address must stay the same: the stricter rule.
func (r render) localNet(name string) bool {
	o, ok := r.objs[key{kindCUDN, "", name}]
	if !ok {
		return false
	}
	t, _, _ := unstructured.NestedString(o.Object, "spec", "network", "topology")
	return t == "Localnet"
}

// Check compares two rendered overlays and returns what must not differ
// between sites a and b.
func Check(a, b string, objsA, objsB []*unstructured.Unstructured) []Finding {
	ra, rb := index(a, objsA), index(b, objsB)
	var fs []Finding
	add := func(fail bool, k key, format string, args ...any) {
		fs = append(fs, Finding{Fail: fail, Kind: k.kind, Namespace: k.ns, Name: k.name, What: fmt.Sprintf(format, args...)})
	}
	for k, oa := range ra.objs {
		ob, ok := rb.objs[k]
		if !ok {
			add(false, k, "only in %s", a)
			continue
		}
		switch k.kind {
		case kindCUDN:
			checkCUDN(add, k, a, b, oa, ob)
		case kindGW:
			checkGateway(add, k, ra, rb, oa, ob)
		case kindVM:
			checkVM(add, k, ra, rb, oa, ob)
		}
	}
	for k := range rb.objs {
		if _, ok := ra.objs[k]; !ok {
			add(false, k, "only in %s", b)
		}
	}
	fs = append(fs, checkSites(ra, rb)...)
	sort.SliceStable(fs, func(i, j int) bool {
		x, y := fs[i], fs[j]
		if x.Kind != y.Kind {
			return x.Kind < y.Kind
		}
		if x.Namespace != y.Namespace {
			return x.Namespace < y.Namespace
		}
		return x.Name < y.Name
	})
	return fs
}

type addFn func(fail bool, k key, format string, args ...any)

func checkCUDN(add addFn, k key, a, b string, oa, ob *unstructured.Unstructured) {
	field := func(o *unstructured.Unstructured, path ...string) any {
		v, _, _ := unstructured.NestedFieldNoCopy(o.Object, path...)
		return v
	}
	same := func(what string, va, vb any) {
		if !reflect.DeepEqual(va, vb) {
			add(true, k, "%s differs (%s: %v, %s: %v)", what, a, va, b, vb)
		}
	}
	same("topology", field(oa, "spec", "network", "topology"), field(ob, "spec", "network", "topology"))
	va, vb := field(oa, "spec", "network", "localnet", "vlan", "access", "id"), field(ob, "spec", "network", "localnet", "vlan", "access", "id")
	aa, ab := oa.GetAnnotations()["vpc.rovs.ibm.com/vlan-id"], ob.GetAnnotations()["vpc.rovs.ibm.com/vlan-id"]
	if !reflect.DeepEqual(va, vb) || aa != ab {
		add(true, k, "VLAN differs (%s: %v / %q, %s: %v / %q)", a, va, aa, b, vb, ab)
	}
	same("cidr annotation", oa.GetAnnotations()["vpc.rovs.ibm.com/cidr"], ob.GetAnnotations()["vpc.rovs.ibm.com/cidr"])
	same("Layer2 subnets", field(oa, "spec", "network", "layer2", "subnets"), field(ob, "spec", "network", "layer2", "subnets"))
}

// byName indexes a list of maps, such as spec.networks, by their name field.
func byName(o *unstructured.Unstructured, path ...string) (map[string]map[string]any, []string) {
	list, _, _ := unstructured.NestedSlice(o.Object, path...)
	m := map[string]map[string]any{}
	var order []string
	for _, item := range list {
		if n, ok := item.(map[string]any); ok {
			name, _ := n["name"].(string)
			m[name] = n
			order = append(order, name)
		}
	}
	return m, order
}

func checkGateway(add addFn, k key, ra, rb render, oa, ob *unstructured.Unstructured) {
	na, order := byName(oa, "spec", "networks")
	nb, _ := byName(ob, "spec", "networks")
	for _, name := range order {
		x, y := na[name], nb[name]
		if y == nil {
			add(true, k, "network %s is only in %s", name, ra.site)
			continue
		}
		if ra.localNet(name) {
			continue // a LocalNet address may differ by site
		}
		if x["address"] != y["address"] {
			add(true, k, "address of network %s differs (%s: %v, %s: %v); guests use it as their gateway", name, ra.site, x["address"], rb.site, y["address"])
		}
	}
}

func checkVM(add addFn, k key, ra, rb render, oa, ob *unstructured.Unstructured) {
	na, order := byName(oa, "spec", "networks")
	nb, _ := byName(ob, "spec", "networks")
	for _, name := range order {
		x, y := na[name], nb[name]
		if y == nil {
			add(true, k, "network %s is only in %s", name, ra.site)
			continue
		}
		if !reflect.DeepEqual(x["ipConfig"], y["ipConfig"]) {
			add(true, k, "ipConfig of network %s differs (%s: %v, %s: %v)", name, ra.site, x["ipConfig"], rb.site, y["ipConfig"])
			continue
		}
		cudn, _ := x["cudnRef"].(string)
		if ra.localNet(cudn) {
			mode := ""
			if ip, ok := x["ipConfig"].(map[string]any); ok {
				mode, _ = ip["mode"].(string)
			}
			if mode != "static" {
				add(true, k, "network %s uses an automatic address on LocalNet network %s; use mode static", name, cudn)
			}
		}
	}
}

func checkSites(ra, rb render) []Finding {
	var fs []Finding
	fail := func(fail bool, name, format string, args ...any) {
		fs = append(fs, Finding{Fail: fail, Kind: kindSite, Name: name, What: fmt.Sprintf(format, args...)})
	}
	if len(ra.sites) != 1 || len(rb.sites) != 1 {
		fail(true, "", "each render needs exactly one VPCSite (%s: %d, %s: %d)", ra.site, len(ra.sites), rb.site, len(rb.sites))
		return fs
	}
	sa, sb := ra.sites[0], rb.sites[0]
	str := func(o *unstructured.Unstructured, path ...string) string {
		v, _, _ := unstructured.NestedString(o.Object, path...)
		return v
	}
	na, nb := str(sa, "spec", "name"), str(sb, "spec", "name")
	if na == nb {
		fail(true, na, "both renders name the site %q", na)
	}
	if str(sa, "spec", "link", "transitGatewayID") != str(sb, "spec", "link", "transitGatewayID") {
		fail(true, na, "transitGatewayID differs between %s and %s", na, nb)
	}
	if str(sa, "spec", "link", "connectionID") != str(sb, "spec", "link", "peerConnectionID") ||
		str(sb, "spec", "link", "connectionID") != str(sa, "spec", "link", "peerConnectionID") {
		fail(true, na, "connection IDs do not mirror: each site's connectionID must be the other's peerConnectionID")
	}
	pa, _, _ := unstructured.NestedStringSlice(sa.Object, "spec", "link", "sharedPrefixes")
	pb, _, _ := unstructured.NestedStringSlice(sb.Object, "spec", "link", "sharedPrefixes")
	if !sameSet(pa, pb) {
		fail(true, na, "sharedPrefixes differ (%s: %v, %s: %v)", na, pa, nb, pb)
	}
	ea, _, _ := unstructured.NestedInt64(sa.Object, "spec", "epoch")
	eb, _, _ := unstructured.NestedInt64(sb.Object, "spec", "epoch")
	if ea != eb {
		fail(true, na, "epoch differs (%s: %d, %s: %d); raise both together", na, ea, nb, eb)
	}
	switch stA, stB := str(sa, "spec", "state"), str(sb, "spec", "state"); {
	case stA == "Active" && stB == "Active":
		fail(true, na, "both sites are Active; set one to Standby")
	case stA == "Standby" && stB == "Standby":
		fail(false, na, "both sites are Standby; no site announces the shared ranges")
	}
	// A LocalNet range held at both sites and missing from sharedPrefixes
	// would be announced by both, and the Transit Gateway would split traffic.
	for k, oa := range ra.objs {
		ob, ok := rb.objs[k]
		if k.kind != kindCUDN || !ok || !ra.localNet(k.name) {
			continue
		}
		cidr := oa.GetAnnotations()["vpc.rovs.ibm.com/cidr"]
		if cidr == "" || ob.GetAnnotations()["vpc.rovs.ibm.com/cidr"] == "" {
			fs = append(fs, Finding{Fail: true, Kind: kindCUDN, Name: k.name,
				What: "is held at both sites but has no vpc.rovs.ibm.com/cidr annotation; add it so its range can be checked against sharedPrefixes"})
			continue
		}
		if cidr != ob.GetAnnotations()["vpc.rovs.ibm.com/cidr"] || covered(cidr, pa) {
			continue
		}
		fs = append(fs, Finding{Fail: true, Kind: kindCUDN, Name: k.name,
			What: fmt.Sprintf("%s is held at both sites but is not in sharedPrefixes; both sites would announce it", cidr)})
	}
	return fs
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[string]int{}
	for _, x := range a {
		seen[x]++
	}
	for _, x := range b {
		seen[x]--
	}
	for _, n := range seen {
		if n != 0 {
			return false
		}
	}
	return true
}

// covered reports whether cidr lies inside one of the prefixes.
func covered(cidr string, prefixes []string) bool {
	c, err := netip.ParsePrefix(cidr)
	if err != nil {
		return false
	}
	for _, p := range prefixes {
		pp, err := netip.ParsePrefix(p)
		if err == nil && pp.Bits() <= c.Bits() && pp.Contains(c.Addr()) {
			return true
		}
	}
	return false
}
