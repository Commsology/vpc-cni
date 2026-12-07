package main

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
)

const (
	planRefresh = time.Minute
	planTimeout = 30 * time.Second
)

// loadPlan reads the firewall policies, groups and VMs and builds the plan, as
// the operator does. If what the primary networks need cannot be read, it goes
// on with the VPCVirtualMachines' secondary ports only.
func loadPlan(ctx context.Context, c client.Reader) (firewall.Plan, error) {
	var groups v1alpha1.WorkloadGroupList
	if err := c.List(ctx, &groups); err != nil {
		return firewall.Plan{}, fmt.Errorf("list groups: %w", err)
	}
	var policies v1alpha1.FirewallPolicyList
	if err := c.List(ctx, &policies); err != nil {
		return firewall.Plan{}, fmt.Errorf("list policies: %w", err)
	}
	var vms v1alpha1.VPCVirtualMachineList
	if err := c.List(ctx, &vms); err != nil {
		return firewall.Plan{}, fmt.Errorf("list VMs: %w", err)
	}
	var workloads []firewall.Workload
	nets, err := firewall.LoadNetworkObjects(ctx, c)
	if err == nil {
		var loaded firewall.Loaded
		if loaded, err = firewall.LoadWorkloads(ctx, c, vms.Items, nets); err == nil {
			workloads = loaded.Workloads
		}
	}
	if err != nil {
		workloads = firewall.WorkloadsFromVPCVMs(vms.Items)
	}
	return firewall.NewPlan(groups.Items, policies.Items, workloads), nil
}

// planLoader keeps the last good plan. A failed read leaves it in place, so a
// brief API error never makes the export drop the rule.
type planLoader struct {
	load func(context.Context) (firewall.Plan, error)

	mu   sync.RWMutex
	plan firewall.Plan
	ok   bool
	err  string
}

func newPlanLoader(load func(context.Context) (firewall.Plan, error)) *planLoader {
	return &planLoader{load: load}
}

func (p *planLoader) refresh(ctx context.Context) {
	plan, err := p.load(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.err = err.Error()
		return
	}
	p.plan, p.ok, p.err = plan, true, ""
}

func (p *planLoader) get() (firewall.Plan, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.plan, p.ok
}

func (p *planLoader) lastErr() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.err
}

// run refreshes the plan until ctx ends.
func (p *planLoader) run(ctx context.Context) {
	t := time.NewTicker(planRefresh)
	defer t.Stop()
	for {
		rctx, cancel := context.WithTimeout(ctx, planTimeout)
		p.refresh(rctx)
		cancel()
		if e := p.lastErr(); e != "" {
			slog.Warn("reading the firewall policies for the export failed; the last plan stays in use", "error", e)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
