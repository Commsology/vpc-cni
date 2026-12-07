package auth

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	authzv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

// Class says who may use a route.
type Class int

const (
	// Platform routes are for platform admins only. It is the zero value, so a
	// route nobody classified is closed to tenant users.
	Platform Class = iota
	// Pending routes are meant for tenants, but their handler does not yet keep
	// a caller to their own tenants. They are closed to tenant users until the
	// handler is scoped and its class is changed to Tenant.
	Pending
	// Tenant routes filter reads to the caller's tenants and check every write
	// against them.
	Tenant
	// TenantRead routes are Tenant routes for reading only: a tenant user may
	// GET them, and any other method is refused.
	TenantRead
)

// TenantAccess is one tenant a caller belongs to, and the caller's role in it.
type TenantAccess struct {
	Name       string
	Role       string // "admin" or "viewer"
	Namespaces []string
	// SecurityGroupIDs are the VPC security groups the tenant may use.
	SecurityGroupIDs []string
}

// TenantInfo is what the BFF knows about a Tenant before it asks who belongs.
type TenantInfo struct {
	Name             string
	Namespaces       []string
	SecurityGroupIDs []string
}

// TenantResolver finds the tenants a caller belongs to. It never takes a name
// from the request: the answer comes from the cluster's own access checks.
type TenantResolver interface {
	Resolve(ctx context.Context, u *UserInfo) ([]TenantAccess, error)
}

// TenantLister lists the Tenants.
type TenantLister interface {
	List(ctx context.Context) ([]TenantInfo, error)
}

// TenantAccessChecker asks whether a user holds a verb on the vpcnetworking
// resource named after one tenant.
type TenantAccessChecker interface {
	AllowedFor(ctx context.Context, u *UserInfo, tenant, verb string) (bool, error)
}

type principalKeyType string

const (
	platformKey principalKeyType = "platform-admin"
	tenantsKey  principalKeyType = "caller-tenants"
)

// WithPlatformAdmin marks a context as a platform admin's. The gate sets it.
func WithPlatformAdmin(ctx context.Context) context.Context {
	return context.WithValue(ctx, platformKey, true)
}

// WithTenants puts a tenant user's tenants in a context. The gate sets it.
func WithTenants(ctx context.Context, ts []TenantAccess) context.Context {
	return context.WithValue(ctx, tenantsKey, ts)
}

// IsPlatformAdmin reports whether the gate found the caller to be a platform
// admin: allowed on vpcnetworking with no resource name.
func IsPlatformAdmin(ctx context.Context) bool {
	v, _ := ctx.Value(platformKey).(bool)
	return v
}

// TenantsFromContext returns the tenants the gate found for a tenant user. It is
// empty for a platform admin.
func TenantsFromContext(ctx context.Context) []TenantAccess {
	v, _ := ctx.Value(tenantsKey).([]TenantAccess)
	return v
}

// CanReadNamespace reports whether any of the tenants owns the namespace.
func CanReadNamespace(ts []TenantAccess, ns string) bool {
	for _, t := range ts {
		for _, n := range t.Namespaces {
			if n == ns {
				return true
			}
		}
	}
	return false
}

// CanWriteInNamespace reports whether the caller is an admin of a tenant that
// owns the namespace.
func CanWriteInNamespace(ts []TenantAccess, ns string) bool {
	for _, t := range ts {
		if t.Role != "admin" {
			continue
		}
		for _, n := range t.Namespaces {
			if n == ns {
				return true
			}
		}
	}
	return false
}

func isAdminSomewhere(ts []TenantAccess) bool {
	for _, t := range ts {
		if t.Role == "admin" {
			return true
		}
	}
	return false
}

// --- route classes ---

type routeClass struct {
	pattern string // a trailing "/" matches the whole subtree
	class   Class
}

// routeClasses classes every route the BFF registers. A test fails when a
// registered route has no entry. Routes meant for tenants are Pending until
// their handler is scoped; flip one to Tenant only together with the test that
// shows another tenant's items stay out of its answers.
var routeClasses = []routeClass{
	{"/healthz", Platform}, {"/readyz", Platform},

	// Meant for tenants (spec section 3), not yet scoped.
	{"/api/v1/vpcvms", Tenant}, {"/api/v1/vpcvms/", Tenant},
	{"/api/v1/network-gateways", Tenant}, {"/api/v1/network-gateways/", Tenant},
	{"/api/v1/floating-ips", TenantRead}, {"/api/v1/floating-ips/", TenantRead},
	{"/api/v1/pars", Pending}, {"/api/v1/pars/", Pending},
	{"/api/v1/loadbalancers", Tenant}, {"/api/v1/loadbalancers/", Tenant},
	{"/api/v1/site-vpns", Tenant}, {"/api/v1/site-vpns/", Tenant},
	{"/api/v1/security-groups", TenantRead}, {"/api/v1/security-groups/", TenantRead},
	{"/api/v1/cudns", Pending}, {"/api/v1/cudns/", Pending},
	{"/api/v1/udns", Pending}, {"/api/v1/udns/", Pending},
	{"/api/v1/network-types", Pending},
	{"/api/v1/firewall/rules", Tenant}, {"/api/v1/firewall/groups", Tenant}, {"/api/v1/firewall/groups/", Tenant},
	{"/api/v1/firewall/policies", Tenant}, {"/api/v1/firewall/policies/", Tenant},
	{"/api/v1/firewall/effective", Pending}, {"/api/v1/firewall/preview", Pending},
	{"/api/v1/topology/map", Pending}, {"/api/v1/topology/vm-path", Pending},
	{"/api/v1/traceflow", Pending},
	{"/api/v1/namespaces", TenantRead},
	{"/api/v1/tenants", TenantRead}, {"/api/v1/tenants/", TenantRead},
	{"/api/v1/cluster-info", TenantRead},

	// Platform only (spec section 3).
	{"/api/v1/subnets", Platform}, {"/api/v1/subnets/", Platform},
	{"/api/v1/vnis", Platform}, {"/api/v1/vnis/", Platform},
	{"/api/v1/address-prefixes", Platform}, {"/api/v1/address-prefixes/", Platform},
	{"/api/v1/routing-tables", Platform}, {"/api/v1/routing-tables/", Platform},
	{"/api/v1/public-gateways", Platform},
	{"/api/v1/network-acls", Platform}, {"/api/v1/network-acls/", Platform},
	{"/api/v1/vpcs", Platform}, {"/api/v1/vpcs/", Platform},
	{"/api/v1/zones", Platform},
	{"/api/v1/sites", Platform}, {"/api/v1/sites/", Platform},
	{"/api/v1/observability/summary", Platform},
	{"/api/v1/traceflow/probe", Platform},
	{"/api/v1/captures", Platform}, {"/api/v1/captures/", Platform},
	{"/api/v1/flows/", Platform},
}

// ClassOf returns the class of a request path. The longest matching pattern
// wins; a path with no entry is Platform.
func ClassOf(path string) Class {
	if platformOnlySubroute(path) {
		return Platform
	}
	best, bestLen := Platform, -1
	for _, rc := range routeClasses {
		match := rc.pattern == path || (strings.HasSuffix(rc.pattern, "/") && strings.HasPrefix(path, rc.pattern))
		if match && len(rc.pattern) > bestLen {
			best, bestLen = rc.class, len(rc.pattern)
		}
	}
	return best
}

// platformOnlySubroute names the routes under an open subtree that stay with
// the platform: a gateway's DHCP leases are read from its router pod, and
// assigning VPC resources to a tenant is a platform decision.
func platformOnlySubroute(path string) bool {
	if rest, ok := strings.CutPrefix(path, "/api/v1/network-gateways/"); ok {
		seg := strings.Split(strings.Trim(rest, "/"), "/")
		return len(seg) > 1 && seg[1] == "leases"
	}
	if rest, ok := strings.CutPrefix(path, "/api/v1/tenants/"); ok {
		seg := strings.Split(strings.Trim(rest, "/"), "/")
		return seg[0] == "unassigned" || (len(seg) > 1 && seg[1] == "assign")
	}
	return false
}

// HasClass reports whether a registered pattern is covered by an entry in the
// table: an entry of the same text, or a subtree entry (ending in "/") above it.
func HasClass(pattern string) bool {
	for _, rc := range routeClasses {
		if rc.pattern == pattern || (strings.HasSuffix(rc.pattern, "/") && strings.HasPrefix(pattern, rc.pattern)) {
			return true
		}
	}
	return false
}

// --- the resolver ---

type cachedTenants struct {
	tenants []TenantAccess
	expires time.Time
}

type tenantResolver struct {
	lister  TenantLister
	checker TenantAccessChecker
	ttl     time.Duration
	now     func() time.Time

	mu       sync.Mutex
	list     []TenantInfo
	listTill time.Time
	perUser  map[string]cachedTenants
}

// NewTenantResolver returns a resolver that reads the Tenant list and asks one
// access check per tenant, with the tenant as the resource name. The list and
// each user's answer are kept for ttl, so a removed member loses access within
// ttl. Any failure is an error, never an empty answer.
func NewTenantResolver(l TenantLister, c TenantAccessChecker, ttl time.Duration, now func() time.Time) TenantResolver {
	return &tenantResolver{lister: l, checker: c, ttl: ttl, now: now, perUser: map[string]cachedTenants{}}
}

func userKey(u *UserInfo) string {
	groups := append([]string(nil), u.Groups...)
	sort.Strings(groups)
	return u.Name + "\x00" + u.UID + "\x00" + strings.Join(groups, "\x01") + "\x00" + extraKey(u.Extra)
}

// extraKey flattens the token's extra values (its scopes) in a fixed order, so
// two tokens of one user with different scopes never share a cache entry.
func extraKey(extra map[string][]string) string {
	keys := make([]string, 0, len(extra))
	for k := range extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	entries := make([]string, 0, len(keys))
	for _, k := range keys {
		vals := append([]string(nil), extra[k]...)
		sort.Strings(vals)
		entries = append(entries, k+"\x02"+strings.Join(vals, "\x01"))
	}
	return strings.Join(entries, "\x03")
}

func (r *tenantResolver) Resolve(ctx context.Context, u *UserInfo) ([]TenantAccess, error) {
	key := userKey(u)
	now := r.now()

	r.mu.Lock()
	if c, ok := r.perUser[key]; ok && now.Before(c.expires) {
		r.mu.Unlock()
		return c.tenants, nil
	}
	list, listTill := r.list, r.listTill
	r.mu.Unlock()

	if list == nil || !now.Before(listTill) {
		var err error
		if list, err = r.lister.List(ctx); err != nil {
			return nil, fmt.Errorf("list tenants: %w", err)
		}
		r.mu.Lock()
		r.list, r.listTill = list, now.Add(r.ttl)
		r.mu.Unlock()
	}

	var out []TenantAccess
	for _, t := range list {
		get, err := r.checker.AllowedFor(ctx, u, t.Name, "get")
		if err != nil {
			return nil, err
		}
		if !get {
			continue
		}
		update, err := r.checker.AllowedFor(ctx, u, t.Name, "update")
		if err != nil {
			return nil, err
		}
		role := "viewer"
		if update {
			role = "admin"
		}
		out = append(out, TenantAccess{
			Name: t.Name, Role: role,
			Namespaces:       append([]string(nil), t.Namespaces...),
			SecurityGroupIDs: append([]string(nil), t.SecurityGroupIDs...),
		})
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	for k, c := range r.perUser {
		if !now.Before(c.expires) {
			delete(r.perUser, k)
		}
	}
	r.perUser[key] = cachedTenants{tenants: out, expires: now.Add(r.ttl)}
	return out, nil
}

// --- the cluster-backed pieces ---

type accessChecker struct{ cs kubernetes.Interface }

// NewTenantAccessChecker returns a checker backed by SubjectAccessReview. The
// review carries the caller's UID and token scopes, as the platform check does.
func NewTenantAccessChecker(cs kubernetes.Interface) TenantAccessChecker {
	return &accessChecker{cs: cs}
}

func (a *accessChecker) AllowedFor(ctx context.Context, u *UserInfo, tenant, verb string) (bool, error) {
	res, err := a.cs.AuthorizationV1().SubjectAccessReviews().Create(ctx, &authzv1.SubjectAccessReview{
		Spec: authzv1.SubjectAccessReviewSpec{
			User: u.Name, Groups: u.Groups, UID: u.UID, Extra: u.ReviewExtra(),
			ResourceAttributes: &authzv1.ResourceAttributes{
				Group: "vpc.rovs.ibm.com", Resource: "vpcnetworking", Verb: verb, Name: tenant,
			},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		return false, fmt.Errorf("subject access review for tenant %s: %w", tenant, err)
	}
	return res.Status.Allowed, nil
}

type dynamicLister struct{ dyn dynamic.Interface }

// NewTenantLister lists Tenants with the BFF's own client. The list is only used
// to know which tenant names to ask about; a caller never sees a tenant they are
// not a member of.
func NewTenantLister(dyn dynamic.Interface) TenantLister { return &dynamicLister{dyn: dyn} }

var tenantGVR = schema.GroupVersionResource{Group: "vpc.rovs.ibm.com", Version: "v1alpha1", Resource: "tenants"}

func (d *dynamicLister) List(ctx context.Context) ([]TenantInfo, error) {
	l, err := d.dyn.Resource(tenantGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]TenantInfo, 0, len(l.Items))
	for _, it := range l.Items {
		ns, _, _ := nestedStrings(it.Object, "spec", "namespaces")
		sgs, _, _ := nestedStrings(it.Object, "spec", "allow", "securityGroupIDs")
		out = append(out, TenantInfo{Name: it.GetName(), Namespaces: ns, SecurityGroupIDs: sgs})
	}
	return out, nil
}

func nestedStrings(obj map[string]interface{}, path ...string) ([]string, bool, error) {
	cur := interface{}(obj)
	for _, p := range path {
		m, ok := cur.(map[string]interface{})
		if !ok {
			return nil, false, nil
		}
		if cur, ok = m[p]; !ok {
			return nil, false, nil
		}
	}
	arr, ok := cur.([]interface{})
	if !ok {
		return nil, false, nil
	}
	out := make([]string, 0, len(arr))
	for _, v := range arr {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out, true, nil
}
