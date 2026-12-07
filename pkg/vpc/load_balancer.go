package vpc

import (
	"context"
	"fmt"

	"github.com/IBM/vpc-go-sdk/vpcv1"
)

// LoadBalancerService covers VPC application load balancers: the load
// balancer, its pools and members, its listeners and their policies.
type LoadBalancerService interface {
	ListLoadBalancers(ctx context.Context) ([]LoadBalancer, error)
	GetLoadBalancer(ctx context.Context, id string) (*LoadBalancer, error)
	CreateLoadBalancer(ctx context.Context, o CreateLoadBalancerOptions) (*LoadBalancer, error)
	DeleteLoadBalancer(ctx context.Context, id string) error
	CreateLoadBalancerPool(ctx context.Context, lbID string, p LBPoolSpec) (*LBPoolRef, error)
	UpdateLoadBalancerPool(ctx context.Context, lbID, poolID string, p LBPoolSpec) error
	DeleteLoadBalancerPool(ctx context.Context, lbID, poolID string) error
	ReplaceLoadBalancerPoolMembers(ctx context.Context, lbID, poolID string, m []LBMemberSpec, weighted bool) error
	ListLoadBalancerPoolMembers(ctx context.Context, lbID, poolID string) ([]LBMemberState, error)
	CreateLoadBalancerListener(ctx context.Context, lbID string, l LBListenerSpec, policies []LBPolicySpec) (*LBListenerRef, error)
	UpdateLoadBalancerListener(ctx context.Context, lbID, listenerID string, l LBListenerSpec) error
	DeleteLoadBalancerListener(ctx context.Context, lbID, listenerID string) error
	CreateLoadBalancerListenerPolicy(ctx context.Context, lbID, listenerID string, p LBPolicySpec) (*LBPolicyRef, error)
	DeleteLoadBalancerListenerPolicy(ctx context.Context, lbID, listenerID, policyID string) error
	AttachLoadBalancerSecurityGroup(ctx context.Context, lbID, sgID string) error
	DetachLoadBalancerSecurityGroup(ctx context.Context, lbID, sgID string) error
}

// LoadBalancer is a VPC load balancer. GetLoadBalancer fills the pool and
// listener specs from the VPC; ListLoadBalancers fills only their IDs and names.
type LoadBalancer struct {
	ID, Name, CRN, Hostname, ProvisioningStatus, OperatingStatus string
	IsPublic                                                     bool
	PrivateIPs, PublicIPs                                        []string
	SubnetIDs                                                    []string
	SecurityGroupIDs                                             []string
	Pools                                                        []LBPoolRef
	Listeners                                                    []LBListenerRef
}

// LBPoolRef is a pool and its spec as the VPC reports it.
type LBPoolRef struct {
	ID, Name string
	Spec     LBPoolSpec
}

// LBListenerRef is a listener, its spec and its policies as the VPC reports them.
type LBListenerRef struct {
	ID       string
	Spec     LBListenerSpec
	Policies []LBPolicyRef
}

// LBPolicyRef is a listener policy and its spec as the VPC reports it.
type LBPolicyRef struct {
	ID   string
	Spec LBPolicySpec
}

// LBPoolSpec is a pool in VPC terms. Persistence is "", source_ip or
// http_cookie; ProxyProtocol is disabled, v1 or v2.
type LBPoolSpec struct {
	Name, Protocol, Algorithm, Persistence, ProxyProtocol string
	Monitor                                               LBMonitorSpec
	Members                                               []LBMemberSpec
}

// LBMonitorSpec is a pool health check. Port 0 means the member port.
type LBMonitorSpec struct {
	Type, URLPath                    string
	Port, Delay, Timeout, MaxRetries int64
}

// LBMemberSpec is one pool member, by address. Weight is sent only for a
// weighted_round_robin pool; the VPC refuses it for other algorithms.
type LBMemberSpec struct {
	Address      string
	Port, Weight int64
}

// LBMemberState is a member and its health: ok, faulted or unknown.
type LBMemberState struct {
	LBMemberSpec
	Health string
}

// LBListenerSpec is a listener. DefaultPool is a pool name.
type LBListenerSpec struct {
	Protocol                           string
	Port, ConnectionLimit, IdleTimeout int64
	DefaultPool                        string
	CertificateCRN                     string
}

// LBPolicySpec is an L7 policy: forward (TargetPool is a pool name),
// redirect or reject.
type LBPolicySpec struct {
	Name, Action string
	Priority     int64
	TargetPool   string
	RedirectURL  string
	RedirectCode int64
	Rules        []LBPolicyRuleSpec
}

// LBPolicyRuleSpec is one match of a policy. Type is hostname, path or
// header; Field is the header name; Condition is equals, contains or
// matches_regex.
type LBPolicyRuleSpec struct {
	Type, Condition, Field, Value string
}

// CreateLoadBalancerOptions makes a load balancer with its pools, members
// and listeners in one call. No profile is sent: the VPC default is the
// application load balancer.
type CreateLoadBalancerOptions struct {
	Name, ResourceGroupID       string
	Public                      bool
	SubnetIDs, SecurityGroupIDs []string
	Pools                       []LBPoolSpec
	Listeners                   []LBListenerSpec
	Tags                        []string
}

// lbCall takes the rate limiter for one VPC call.
func (c *vpcClient) lbCall(ctx context.Context, f func() error) error {
	if err := c.limiter.Acquire(ctx); err != nil {
		return err
	}
	defer c.limiter.Release()
	return f()
}

func (c *vpcClient) ListLoadBalancers(ctx context.Context) ([]LoadBalancer, error) {
	var out []LoadBalancer
	opts := &vpcv1.ListLoadBalancersOptions{}
	for {
		var page *vpcv1.LoadBalancerCollection
		err := c.lbCall(ctx, func() (err error) {
			page, _, err = c.service.ListLoadBalancersWithContext(ctx, opts)
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("VPC API ListLoadBalancers: %w", err)
		}
		for i := range page.LoadBalancers {
			out = append(out, lbFromSDK(&page.LoadBalancers[i]))
		}
		if page.Next == nil {
			return out, nil
		}
		start := nextPageStart(page.Next.Href)
		if start == nil {
			return out, nil
		}
		opts.Start = start
	}
}

func (c *vpcClient) GetLoadBalancer(ctx context.Context, id string) (*LoadBalancer, error) {
	var res *vpcv1.LoadBalancer
	err := c.lbCall(ctx, func() (err error) {
		res, _, err = c.service.GetLoadBalancerWithContext(ctx, &vpcv1.GetLoadBalancerOptions{ID: &id})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API GetLoadBalancer(%s): %w", id, err)
	}
	lb := lbFromSDK(res)
	if lb.Pools, err = c.readPools(ctx, id); err != nil {
		return nil, err
	}
	if lb.Listeners, err = c.readListeners(ctx, id); err != nil {
		return nil, err
	}
	return &lb, nil
}

func (c *vpcClient) readPools(ctx context.Context, lbID string) ([]LBPoolRef, error) {
	var res *vpcv1.LoadBalancerPoolCollection
	err := c.lbCall(ctx, func() (err error) {
		res, _, err = c.service.ListLoadBalancerPoolsWithContext(ctx, &vpcv1.ListLoadBalancerPoolsOptions{LoadBalancerID: &lbID})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API ListLoadBalancerPools(%s): %w", lbID, err)
	}
	var out []LBPoolRef
	for _, p := range res.Pools {
		spec := LBPoolSpec{
			Name: derefString(p.Name), Protocol: derefString(p.Protocol), Algorithm: derefString(p.Algorithm),
			ProxyProtocol: derefString(p.ProxyProtocol),
		}
		if p.SessionPersistence != nil {
			spec.Persistence = derefString(p.SessionPersistence.Type)
		}
		if hm, ok := p.HealthMonitor.(*vpcv1.LoadBalancerPoolHealthMonitor); ok {
			spec.Monitor = LBMonitorSpec{
				Type: derefString(hm.Type), URLPath: derefString(hm.URLPath), Port: derefInt64(hm.Port),
				Delay: derefInt64(hm.Delay), Timeout: derefInt64(hm.Timeout), MaxRetries: derefInt64(hm.MaxRetries),
			}
		}
		states, err := c.ListLoadBalancerPoolMembers(ctx, lbID, derefString(p.ID))
		if err != nil {
			return nil, err
		}
		for _, s := range states {
			spec.Members = append(spec.Members, s.LBMemberSpec)
		}
		out = append(out, LBPoolRef{ID: derefString(p.ID), Name: spec.Name, Spec: spec})
	}
	return out, nil
}

func (c *vpcClient) readListeners(ctx context.Context, lbID string) ([]LBListenerRef, error) {
	var res *vpcv1.LoadBalancerListenerCollection
	err := c.lbCall(ctx, func() (err error) {
		res, _, err = c.service.ListLoadBalancerListenersWithContext(ctx, &vpcv1.ListLoadBalancerListenersOptions{LoadBalancerID: &lbID})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API ListLoadBalancerListeners(%s): %w", lbID, err)
	}
	var out []LBListenerRef
	for _, l := range res.Listeners {
		ref := LBListenerRef{ID: derefString(l.ID), Spec: LBListenerSpec{
			Protocol: derefString(l.Protocol), Port: derefInt64(l.Port),
			ConnectionLimit: derefInt64(l.ConnectionLimit), IdleTimeout: derefInt64(l.IdleConnectionTimeout),
		}}
		if l.DefaultPool != nil {
			ref.Spec.DefaultPool = derefString(l.DefaultPool.Name)
		}
		if l.CertificateInstance != nil {
			ref.Spec.CertificateCRN = derefString(l.CertificateInstance.CRN)
		}
		if len(l.Policies) > 0 {
			if ref.Policies, err = c.readPolicies(ctx, lbID, ref.ID); err != nil {
				return nil, err
			}
		}
		out = append(out, ref)
	}
	return out, nil
}

func (c *vpcClient) readPolicies(ctx context.Context, lbID, listenerID string) ([]LBPolicyRef, error) {
	var res *vpcv1.LoadBalancerListenerPolicyCollection
	err := c.lbCall(ctx, func() (err error) {
		res, _, err = c.service.ListLoadBalancerListenerPoliciesWithContext(ctx,
			&vpcv1.ListLoadBalancerListenerPoliciesOptions{LoadBalancerID: &lbID, ListenerID: &listenerID})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API ListLoadBalancerListenerPolicies(%s): %w", listenerID, err)
	}
	var out []LBPolicyRef
	for _, p := range res.Policies {
		spec := LBPolicySpec{Name: derefString(p.Name), Action: derefString(p.Action), Priority: derefInt64(p.Priority)}
		if t, ok := p.Target.(*vpcv1.LoadBalancerListenerPolicyTarget); ok {
			switch spec.Action {
			case "forward":
				spec.TargetPool = derefString(t.Name)
			case "redirect":
				spec.RedirectURL = derefString(t.URL)
				spec.RedirectCode = derefInt64(t.HTTPStatusCode)
			}
		}
		policyID := derefString(p.ID)
		var rules *vpcv1.LoadBalancerListenerPolicyRuleCollection
		err := c.lbCall(ctx, func() (err error) {
			rules, _, err = c.service.ListLoadBalancerListenerPolicyRulesWithContext(ctx,
				&vpcv1.ListLoadBalancerListenerPolicyRulesOptions{LoadBalancerID: &lbID, ListenerID: &listenerID, PolicyID: &policyID})
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("VPC API ListLoadBalancerListenerPolicyRules(%s): %w", policyID, err)
		}
		for _, r := range rules.Rules {
			spec.Rules = append(spec.Rules, LBPolicyRuleSpec{
				Type: derefString(r.Type), Condition: derefString(r.Condition), Field: derefString(r.Field), Value: derefString(r.Value),
			})
		}
		out = append(out, LBPolicyRef{ID: policyID, Spec: spec})
	}
	return out, nil
}

func (c *vpcClient) CreateLoadBalancer(ctx context.Context, o CreateLoadBalancerOptions) (*LoadBalancer, error) {
	create := &vpcv1.CreateLoadBalancerOptions{IsPublic: &o.Public, Name: &o.Name}
	for _, id := range o.SubnetIDs {
		create.Subnets = append(create.Subnets, &vpcv1.SubnetIdentityByID{ID: &id})
	}
	for _, id := range o.SecurityGroupIDs {
		create.SecurityGroups = append(create.SecurityGroups, &vpcv1.SecurityGroupIdentityByID{ID: &id})
	}
	if o.ResourceGroupID != "" {
		create.ResourceGroup = &vpcv1.ResourceGroupIdentityByID{ID: &o.ResourceGroupID}
	}
	for _, p := range o.Pools {
		create.Pools = append(create.Pools, vpcv1.LoadBalancerPoolPrototypeLoadBalancerContext{
			Name: &p.Name, Protocol: &p.Protocol, Algorithm: &p.Algorithm, ProxyProtocol: nonEmpty(p.ProxyProtocol),
			HealthMonitor: monitorPrototype(p.Monitor), Members: memberPrototypes(p.Members, weighted(p)),
			SessionPersistence: persistencePrototype(p.Persistence),
		})
	}
	for _, l := range o.Listeners {
		proto := vpcv1.LoadBalancerListenerPrototypeLoadBalancerContext{
			Protocol: &l.Protocol, Port: &l.Port, ConnectionLimit: nonZero(l.ConnectionLimit),
			IdleConnectionTimeout: nonZero(l.IdleTimeout),
			DefaultPool:           &vpcv1.LoadBalancerPoolIdentityByName{Name: &l.DefaultPool},
		}
		if l.CertificateCRN != "" {
			proto.CertificateInstance = &vpcv1.CertificateInstanceIdentityByCRN{CRN: &l.CertificateCRN}
		}
		create.Listeners = append(create.Listeners, proto)
	}
	var res *vpcv1.LoadBalancer
	err := c.lbCall(ctx, func() (err error) {
		res, _, err = c.service.CreateLoadBalancerWithContext(ctx, create)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API CreateLoadBalancer(%s): %w", o.Name, err)
	}
	c.tagResource(ctx, derefString(res.CRN), o.Tags)
	lb := lbFromSDK(res)
	return &lb, nil
}

func (c *vpcClient) DeleteLoadBalancer(ctx context.Context, id string) error {
	err := c.lbCall(ctx, func() error {
		_, err := c.service.DeleteLoadBalancerWithContext(ctx, &vpcv1.DeleteLoadBalancerOptions{ID: &id})
		return err
	})
	if err != nil {
		return fmt.Errorf("VPC API DeleteLoadBalancer(%s): %w", id, err)
	}
	return nil
}

func (c *vpcClient) CreateLoadBalancerPool(ctx context.Context, lbID string, p LBPoolSpec) (*LBPoolRef, error) {
	opts := &vpcv1.CreateLoadBalancerPoolOptions{
		LoadBalancerID: &lbID, Name: &p.Name, Protocol: &p.Protocol, Algorithm: &p.Algorithm,
		ProxyProtocol: nonEmpty(p.ProxyProtocol), HealthMonitor: monitorPrototype(p.Monitor),
		Members: memberPrototypes(p.Members, weighted(p)), SessionPersistence: persistencePrototype(p.Persistence),
	}
	var res *vpcv1.LoadBalancerPool
	err := c.lbCall(ctx, func() (err error) {
		res, _, err = c.service.CreateLoadBalancerPoolWithContext(ctx, opts)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API CreateLoadBalancerPool(%s): %w", p.Name, err)
	}
	return &LBPoolRef{ID: derefString(res.ID), Name: p.Name, Spec: p}, nil
}

func (c *vpcClient) UpdateLoadBalancerPool(ctx context.Context, lbID, poolID string, p LBPoolSpec) error {
	patch := &vpcv1.LoadBalancerPoolPatch{
		Algorithm: &p.Algorithm, Protocol: &p.Protocol, ProxyProtocol: nonEmpty(p.ProxyProtocol),
		HealthMonitor: &vpcv1.LoadBalancerPoolHealthMonitorPatch{
			Type: &p.Monitor.Type, Delay: &p.Monitor.Delay, Timeout: &p.Monitor.Timeout, MaxRetries: &p.Monitor.MaxRetries,
			Port: nonZero(p.Monitor.Port), URLPath: nonEmpty(p.Monitor.URLPath),
		},
	}
	if p.Persistence != "" {
		patch.SessionPersistence = &vpcv1.LoadBalancerPoolSessionPersistencePatch{Type: &p.Persistence}
	}
	body, err := patch.AsPatch()
	if err != nil {
		return fmt.Errorf("VPC API UpdateLoadBalancerPool(%s): %w", poolID, err)
	}
	if p.Persistence == "" {
		// A nil session_persistence in the patch removes it.
		body["session_persistence"] = nil
	}
	err = c.lbCall(ctx, func() error {
		_, _, err := c.service.UpdateLoadBalancerPoolWithContext(ctx, &vpcv1.UpdateLoadBalancerPoolOptions{
			LoadBalancerID: &lbID, ID: &poolID, LoadBalancerPoolPatch: body,
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("VPC API UpdateLoadBalancerPool(%s): %w", poolID, err)
	}
	return nil
}

func (c *vpcClient) DeleteLoadBalancerPool(ctx context.Context, lbID, poolID string) error {
	err := c.lbCall(ctx, func() error {
		_, err := c.service.DeleteLoadBalancerPoolWithContext(ctx, &vpcv1.DeleteLoadBalancerPoolOptions{LoadBalancerID: &lbID, ID: &poolID})
		return err
	})
	if err != nil {
		return fmt.Errorf("VPC API DeleteLoadBalancerPool(%s): %w", poolID, err)
	}
	return nil
}

func (c *vpcClient) ReplaceLoadBalancerPoolMembers(ctx context.Context, lbID, poolID string, m []LBMemberSpec, weighted bool) error {
	members := memberPrototypes(m, weighted)
	if members == nil {
		members = []vpcv1.LoadBalancerPoolMemberPrototype{}
	}
	err := c.lbCall(ctx, func() error {
		_, _, err := c.service.ReplaceLoadBalancerPoolMembersWithContext(ctx, &vpcv1.ReplaceLoadBalancerPoolMembersOptions{
			LoadBalancerID: &lbID, PoolID: &poolID, Members: members,
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("VPC API ReplaceLoadBalancerPoolMembers(%s): %w", poolID, err)
	}
	return nil
}

func (c *vpcClient) ListLoadBalancerPoolMembers(ctx context.Context, lbID, poolID string) ([]LBMemberState, error) {
	var res *vpcv1.LoadBalancerPoolMemberCollection
	err := c.lbCall(ctx, func() (err error) {
		res, _, err = c.service.ListLoadBalancerPoolMembersWithContext(ctx,
			&vpcv1.ListLoadBalancerPoolMembersOptions{LoadBalancerID: &lbID, PoolID: &poolID})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API ListLoadBalancerPoolMembers(%s): %w", poolID, err)
	}
	var out []LBMemberState
	for _, m := range res.Members {
		s := LBMemberState{LBMemberSpec: LBMemberSpec{Port: derefInt64(m.Port), Weight: derefInt64(m.Weight)}, Health: derefString(m.Health)}
		if t, ok := m.Target.(*vpcv1.LoadBalancerPoolMemberTarget); ok {
			s.Address = derefString(t.Address)
		}
		out = append(out, s)
	}
	return out, nil
}

// poolIDs maps the load balancer's pool names to their IDs. Listeners and
// policies name pools by ID outside the create call.
func (c *vpcClient) poolIDs(ctx context.Context, lbID string) (map[string]string, error) {
	var res *vpcv1.LoadBalancerPoolCollection
	err := c.lbCall(ctx, func() (err error) {
		res, _, err = c.service.ListLoadBalancerPoolsWithContext(ctx, &vpcv1.ListLoadBalancerPoolsOptions{LoadBalancerID: &lbID})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API ListLoadBalancerPools(%s): %w", lbID, err)
	}
	ids := map[string]string{}
	for _, p := range res.Pools {
		ids[derefString(p.Name)] = derefString(p.ID)
	}
	return ids, nil
}

func poolID(ids map[string]string, name string) (string, error) {
	id, ok := ids[name]
	if !ok {
		return "", fmt.Errorf("pool %q does not exist on the load balancer", name)
	}
	return id, nil
}

// CreateLoadBalancerListener makes a listener with its policies in one call,
// so a reject policy is in force from the listener's first packet.
func (c *vpcClient) CreateLoadBalancerListener(ctx context.Context, lbID string, l LBListenerSpec, policies []LBPolicySpec) (*LBListenerRef, error) {
	ids, err := c.poolIDs(ctx, lbID)
	if err != nil {
		return nil, err
	}
	pid, err := poolID(ids, l.DefaultPool)
	if err != nil {
		return nil, fmt.Errorf("VPC API CreateLoadBalancerListener(%d): %w", l.Port, err)
	}
	opts := &vpcv1.CreateLoadBalancerListenerOptions{
		LoadBalancerID: &lbID, Protocol: &l.Protocol, Port: &l.Port,
		ConnectionLimit: nonZero(l.ConnectionLimit), IdleConnectionTimeout: nonZero(l.IdleTimeout),
		DefaultPool: &vpcv1.LoadBalancerPoolIdentityLoadBalancerPoolIdentityByID{ID: &pid},
	}
	if l.CertificateCRN != "" {
		opts.CertificateInstance = &vpcv1.CertificateInstanceIdentityByCRN{CRN: &l.CertificateCRN}
	}
	var refs []LBPolicyRef
	for _, pol := range policies {
		proto, err := policyPrototype(pol, ids)
		if err != nil {
			return nil, fmt.Errorf("VPC API CreateLoadBalancerListener(%d): %w", l.Port, err)
		}
		opts.Policies = append(opts.Policies, proto)
		refs = append(refs, LBPolicyRef{Spec: pol})
	}
	var res *vpcv1.LoadBalancerListener
	err = c.lbCall(ctx, func() (err error) {
		res, _, err = c.service.CreateLoadBalancerListenerWithContext(ctx, opts)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API CreateLoadBalancerListener(%d): %w", l.Port, err)
	}
	return &LBListenerRef{ID: derefString(res.ID), Spec: l, Policies: refs}, nil
}

func (c *vpcClient) UpdateLoadBalancerListener(ctx context.Context, lbID, listenerID string, l LBListenerSpec) error {
	ids, err := c.poolIDs(ctx, lbID)
	if err != nil {
		return err
	}
	pid, err := poolID(ids, l.DefaultPool)
	if err != nil {
		return fmt.Errorf("VPC API UpdateLoadBalancerListener(%s): %w", listenerID, err)
	}
	patch := &vpcv1.LoadBalancerListenerPatch{
		Protocol: &l.Protocol, Port: &l.Port, ConnectionLimit: nonZero(l.ConnectionLimit),
		IdleConnectionTimeout: nonZero(l.IdleTimeout),
		DefaultPool:           &vpcv1.LoadBalancerListenerDefaultPoolPatch{ID: &pid},
	}
	if l.CertificateCRN != "" {
		patch.CertificateInstance = &vpcv1.CertificateInstanceIdentityByCRN{CRN: &l.CertificateCRN}
	}
	body, err := patch.AsPatch()
	if err != nil {
		return fmt.Errorf("VPC API UpdateLoadBalancerListener(%s): %w", listenerID, err)
	}
	err = c.lbCall(ctx, func() error {
		_, _, err := c.service.UpdateLoadBalancerListenerWithContext(ctx, &vpcv1.UpdateLoadBalancerListenerOptions{
			LoadBalancerID: &lbID, ID: &listenerID, LoadBalancerListenerPatch: body,
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("VPC API UpdateLoadBalancerListener(%s): %w", listenerID, err)
	}
	return nil
}

func (c *vpcClient) DeleteLoadBalancerListener(ctx context.Context, lbID, listenerID string) error {
	err := c.lbCall(ctx, func() error {
		_, err := c.service.DeleteLoadBalancerListenerWithContext(ctx,
			&vpcv1.DeleteLoadBalancerListenerOptions{LoadBalancerID: &lbID, ID: &listenerID})
		return err
	})
	if err != nil {
		return fmt.Errorf("VPC API DeleteLoadBalancerListener(%s): %w", listenerID, err)
	}
	return nil
}

// CreateLoadBalancerListenerPolicy adds one policy to a listener. A forward
// policy names its pool by ID, so the pools are read first.
func (c *vpcClient) CreateLoadBalancerListenerPolicy(ctx context.Context, lbID, listenerID string, pol LBPolicySpec) (*LBPolicyRef, error) {
	var ids map[string]string
	if pol.Action == "forward" {
		var err error
		if ids, err = c.poolIDs(ctx, lbID); err != nil {
			return nil, err
		}
	}
	proto, err := policyPrototype(pol, ids)
	if err != nil {
		return nil, fmt.Errorf("VPC API CreateLoadBalancerListenerPolicy(%s): %w", pol.Name, err)
	}
	opts := &vpcv1.CreateLoadBalancerListenerPolicyOptions{
		LoadBalancerID: &lbID, ListenerID: &listenerID, Name: proto.Name, Action: proto.Action,
		Priority: proto.Priority, Rules: proto.Rules, Target: proto.Target,
	}
	var res *vpcv1.LoadBalancerListenerPolicy
	err = c.lbCall(ctx, func() (err error) {
		res, _, err = c.service.CreateLoadBalancerListenerPolicyWithContext(ctx, opts)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("VPC API CreateLoadBalancerListenerPolicy(%s): %w", pol.Name, err)
	}
	return &LBPolicyRef{ID: derefString(res.ID), Spec: pol}, nil
}

// policyPrototype builds one policy. ids maps pool names to IDs, for a
// forward policy.
func policyPrototype(pol LBPolicySpec, ids map[string]string) (vpcv1.LoadBalancerListenerPolicyPrototype, error) {
	proto := vpcv1.LoadBalancerListenerPolicyPrototype{Name: nonEmpty(pol.Name), Action: &pol.Action, Priority: &pol.Priority}
	switch pol.Action {
	case "forward":
		pid, err := poolID(ids, pol.TargetPool)
		if err != nil {
			return proto, err
		}
		proto.Target = &vpcv1.LoadBalancerListenerPolicyTargetPrototypeLoadBalancerPoolIdentityLoadBalancerPoolIdentityLoadBalancerPoolIdentityByID{ID: &pid}
	case "redirect":
		proto.Target = &vpcv1.LoadBalancerListenerPolicyTargetPrototypeLoadBalancerListenerPolicyRedirectURLPrototype{
			URL: &pol.RedirectURL, HTTPStatusCode: &pol.RedirectCode,
		}
	}
	for _, r := range pol.Rules {
		proto.Rules = append(proto.Rules, vpcv1.LoadBalancerListenerPolicyRulePrototype{
			Type: &r.Type, Condition: &r.Condition, Value: &r.Value, Field: nonEmpty(r.Field),
		})
	}
	return proto, nil
}

func (c *vpcClient) DeleteLoadBalancerListenerPolicy(ctx context.Context, lbID, listenerID, policyID string) error {
	err := c.lbCall(ctx, func() error {
		_, err := c.service.DeleteLoadBalancerListenerPolicyWithContext(ctx,
			&vpcv1.DeleteLoadBalancerListenerPolicyOptions{LoadBalancerID: &lbID, ListenerID: &listenerID, ID: &policyID})
		return err
	})
	if err != nil {
		return fmt.Errorf("VPC API DeleteLoadBalancerListenerPolicy(%s): %w", policyID, err)
	}
	return nil
}

// AttachLoadBalancerSecurityGroup makes the load balancer a target of the group.
func (c *vpcClient) AttachLoadBalancerSecurityGroup(ctx context.Context, lbID, sgID string) error {
	err := c.lbCall(ctx, func() error {
		_, _, err := c.service.CreateSecurityGroupTargetBindingWithContext(ctx,
			&vpcv1.CreateSecurityGroupTargetBindingOptions{SecurityGroupID: &sgID, ID: &lbID})
		return err
	})
	if err != nil {
		return fmt.Errorf("VPC API CreateSecurityGroupTargetBinding(%s, %s): %w", sgID, lbID, err)
	}
	return nil
}

// DetachLoadBalancerSecurityGroup removes the load balancer from the group's targets.
func (c *vpcClient) DetachLoadBalancerSecurityGroup(ctx context.Context, lbID, sgID string) error {
	err := c.lbCall(ctx, func() error {
		_, err := c.service.DeleteSecurityGroupTargetBindingWithContext(ctx,
			&vpcv1.DeleteSecurityGroupTargetBindingOptions{SecurityGroupID: &sgID, ID: &lbID})
		return err
	})
	if err != nil {
		return fmt.Errorf("VPC API DeleteSecurityGroupTargetBinding(%s, %s): %w", sgID, lbID, err)
	}
	return nil
}

func lbFromSDK(lb *vpcv1.LoadBalancer) LoadBalancer {
	out := LoadBalancer{
		ID: derefString(lb.ID), Name: derefString(lb.Name), CRN: derefString(lb.CRN), Hostname: derefString(lb.Hostname),
		ProvisioningStatus: derefString(lb.ProvisioningStatus), OperatingStatus: derefString(lb.OperatingStatus),
	}
	if lb.IsPublic != nil {
		out.IsPublic = *lb.IsPublic
	}
	for _, ip := range lb.PrivateIps {
		out.PrivateIPs = append(out.PrivateIPs, derefString(ip.Address))
	}
	for _, ip := range lb.PublicIps {
		out.PublicIPs = append(out.PublicIPs, derefString(ip.Address))
	}
	for _, s := range lb.Subnets {
		out.SubnetIDs = append(out.SubnetIDs, derefString(s.ID))
	}
	for _, g := range lb.SecurityGroups {
		out.SecurityGroupIDs = append(out.SecurityGroupIDs, derefString(g.ID))
	}
	for _, p := range lb.Pools {
		out.Pools = append(out.Pools, LBPoolRef{ID: derefString(p.ID), Name: derefString(p.Name)})
	}
	for _, l := range lb.Listeners {
		out.Listeners = append(out.Listeners, LBListenerRef{ID: derefString(l.ID)})
	}
	return out
}

func monitorPrototype(m LBMonitorSpec) *vpcv1.LoadBalancerPoolHealthMonitorPrototype {
	return &vpcv1.LoadBalancerPoolHealthMonitorPrototype{
		Type: &m.Type, Delay: &m.Delay, Timeout: &m.Timeout, MaxRetries: &m.MaxRetries,
		Port: nonZero(m.Port), URLPath: nonEmpty(m.URLPath),
	}
}

func memberPrototypes(ms []LBMemberSpec, weighted bool) []vpcv1.LoadBalancerPoolMemberPrototype {
	var out []vpcv1.LoadBalancerPoolMemberPrototype
	for _, m := range ms {
		proto := vpcv1.LoadBalancerPoolMemberPrototype{
			Port: &m.Port, Target: &vpcv1.LoadBalancerPoolMemberTargetPrototypeIP{Address: &m.Address},
		}
		if weighted {
			proto.Weight = &m.Weight
		}
		out = append(out, proto)
	}
	return out
}

func weighted(p LBPoolSpec) bool { return p.Algorithm == "weighted_round_robin" }

func persistencePrototype(t string) *vpcv1.LoadBalancerPoolSessionPersistencePrototype {
	if t == "" {
		return nil
	}
	return &vpcv1.LoadBalancerPoolSessionPersistencePrototype{Type: &t}
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func nonZero(v int64) *int64 {
	if v == 0 {
		return nil
	}
	return &v
}
