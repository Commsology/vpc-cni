package networkgateway

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// dnsmasqInputs builds, per segment, what the spec asks dnsmasq to serve, and
// the bindings of the segments that run DHCP. A segment appears only when DHCP
// or DNS runs on it. Its bindings are the spec's own reservations plus, when
// autoReservations is on, one per bound VM.
func (r *Reconciler) dnsmasqInputs(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) (map[string]segmentConfig, map[string][]binding, []bindingRejection, error) {
	cur := map[string]segmentConfig{}
	var rejected []bindingRejection
	bindings := map[string][]binding{}
	for i, ifName := range workloadIfaces(vng) {
		net := vng.Spec.Networks[i]
		seg := segmentConfigFor(vng, net, ifName, r.DNSServers)
		if seg == nil {
			continue
		}
		cur[ifName] = *seg

		if !seg.DHCP {
			continue
		}
		cfg := resolvedVNGDHCPConfig(vng.Spec.DHCP, net)
		for _, res := range cfg.Reservations {
			bindings[ifName] = append(bindings[ifName], binding{
				MAC: res.MAC, IP: res.IP, Hostname: res.Hostname,
				LeaseTime: res.LeaseTime, Gateway: res.Gateway, DNS: res.DNS, Options: res.Options,
			})
		}
		if !autoReservations(vng) {
			continue
		}
		cidr, routerIP, err := segmentCIDR(net.Address)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("network %q address: %w", net.Name, err)
		}
		good, rej, err := discoverBindings(ctx, r.Client, vng.Namespace, net.Name, cidr, routerIP, cfg.Reservations)
		if err != nil {
			return nil, nil, nil, err
		}
		bindings[ifName] = append(bindings[ifName], good...)
		rejected = append(rejected, rej...)
	}
	if dns := vng.Spec.DNS; dns != nil && dns.RegisterVMs != nil && !*dns.RegisterVMs {
		// dnsmasq answers DNS for every name in a hosts file. To keep VM names
		// out of DNS, leave the names out of the file (the guest's own hostname
		// is then not offered by DHCP either).
		for ifName := range bindings {
			for i := range bindings[ifName] {
				bindings[ifName][i].Hostname = ""
			}
		}
	}
	return cur, bindings, rejected, nil
}

// autoReservations reports whether the gateway binds its VMs. A segment can run
// DHCP with no spec.dhcp block at all, so that block may be nil.
func autoReservations(vng *v1alpha1.VPCNetworkGateway) bool {
	return vng.Spec.DHCP != nil && vng.Spec.DHCP.AutoReservations
}

// servesDHCP reports whether any segment of the gateway serves DHCP itself.
func servesDHCP(vng *v1alpha1.VPCNetworkGateway) bool {
	for i, ifName := range workloadIfaces(vng) {
		if seg := segmentConfigFor(vng, vng.Spec.Networks[i], ifName, nil); seg != nil && seg.DHCP {
			return true
		}
	}
	return false
}

// ensureResult is what ensureDnsmasqConfigMap reports to the reconciler.
type ensureResult struct {
	// Rejected lists the VMs whose binding was refused.
	Rejected []bindingRejection
	// DrainUntil is when the last drain ends; nil when none is running.
	DrainUntil *time.Time
	// State is the new status.dnsmasqState for the caller to store.
	State string
	// Names are the VM names the gateway answers for, to publish to DNS Services.
	Names map[string]string
}

// ensureDnsmasqConfigMap creates or updates the ConfigMap the router pod mounts.
// The supervisor in the pod applies a change: a new binding is read without a
// restart, a changed setting restarts dnsmasq only. The pod is never recreated
// for either, because neither is part of the pod spec. The pod validates the
// new file with dnsmasq --test and keeps the old one if it is refused.
//
// A service the spec switched off keeps running for one lease time (see
// planDrain). When nothing is left to serve, the ConfigMap is emptied, not
// deleted: the supervisor stops dnsmasq when its config disappears, and the
// ConfigMap is owned by the gateway, which the operator may not delete it for.
// A gateway that never had DHCP or DNS gets no ConfigMap at all.
func (r *Reconciler) ensureDnsmasqConfigMap(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) (ensureResult, error) {
	cur, bindings, rejected, err := r.dnsmasqInputs(ctx, vng)
	if err != nil {
		return ensureResult{}, err
	}

	name := types.NamespacedName{Name: configMapName(vng), Namespace: vng.Namespace}
	existing := &corev1.ConfigMap{}
	getErr := r.Get(ctx, name, existing)
	exists := getErr == nil
	if getErr != nil && !errors.IsNotFound(getErr) {
		return ensureResult{Rejected: rejected}, fmt.Errorf("get ConfigMap %s: %w", name.Name, getErr)
	}
	// Namespace editors can create and edit ConfigMaps. One the gateway does not
	// control is not ours to fill, and what it holds is not ours to trust.
	if exists && !metav1.IsControlledBy(existing, vng) {
		return ensureResult{Rejected: rejected}, fmt.Errorf("ConfigMap %s exists and is not controlled by this gateway; delete or rename it", name.Name)
	}

	// Stored state is per interface, and an interface is a position in
	// spec.networks. It is kept only while the same network, with the same
	// router address, is still at that interface.
	valid := map[string]segmentConfig{}
	for i, ifName := range workloadIfaces(vng) {
		net := vng.Spec.Networks[i]
		valid[ifName] = segmentConfig{Network: networkKey(net), Address: routerAddress(net)}
	}
	prev := parseState(vng.Status.DnsmasqState).sanitized(valid, r.now())
	eff, next := planDrain(prev, cur, bindings, r.now())
	state, err := json.Marshal(next)
	if err != nil {
		return ensureResult{Rejected: rejected}, fmt.Errorf("encode dnsmasq state: %w", err)
	}
	res := ensureResult{Rejected: rejected, DrainUntil: drainEnd(next), State: string(state), Names: publishedNames(bindings)}
	if len(eff) == 0 && !exists {
		return res, nil
	}

	// A segment draining DHCP no longer has bindings in the spec. Its guests
	// still hold their static addresses, so serve the bindings stored when the
	// drain began.
	for ifName, d := range next.Drain {
		if d.DHCP && !cur[ifName].DHCP {
			bindings[ifName] = d.Bindings
		}
	}
	desired := renderConfigMap(vng, orderedSegments(vng, eff), bindings)

	if !exists {
		if err := r.Create(ctx, desired); err != nil {
			return res, fmt.Errorf("create ConfigMap %s: %w", name.Name, err)
		}
		return res, nil
	}
	if equalData(existing.Data, desired.Data) {
		return res, nil
	}
	existing.Data = desired.Data
	if err := r.Update(ctx, existing); err != nil {
		return res, fmt.Errorf("update ConfigMap %s: %w", name.Name, err)
	}
	ctrl.LoggerFrom(ctx).Info("Updated dnsmasq ConfigMap", "configmap", name.Name)
	return res, nil
}

// orderedSegments lists the effective segments in spec order, then any that
// only exist because they are draining, so the ConfigMap content is stable.
func orderedSegments(vng *v1alpha1.VPCNetworkGateway, eff map[string]segmentConfig) []segmentConfig {
	var out []segmentConfig
	seen := map[string]bool{}
	for _, ifName := range workloadIfaces(vng) {
		if seg, ok := eff[ifName]; ok {
			out = append(out, seg)
			seen[ifName] = true
		}
	}
	for _, ifName := range sortedKeys(eff) {
		if !seen[ifName] {
			out = append(out, eff[ifName])
		}
	}
	return out
}

// equalData compares ConfigMap data, treating nil and empty alike.
func equalData(a, b map[string]string) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return reflect.DeepEqual(a, b)
}

// bindingRejectionMessage is the text of the BindingRejected condition.
func bindingRejectionMessage(rejected []bindingRejection) string {
	parts := make([]string, len(rejected))
	for i, rj := range rejected {
		parts[i] = fmt.Sprintf("VM %s: %s", rj.VM, rj.Reason)
	}
	return strings.Join(parts, "; ")
}

// gatewaysForVM maps a VPCVirtualMachine event to the gateways in its
// namespace that bind VMs, so a VM that just got an address is bound at once.
func (r *Reconciler) gatewaysForVM(ctx context.Context, obj client.Object) []reconcile.Request {
	gws := &v1alpha1.VPCNetworkGatewayList{}
	if err := r.List(ctx, gws, client.InNamespace(obj.GetNamespace())); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "list gateways for VM event", "vm", obj.GetName())
		return nil
	}
	var reqs []reconcile.Request
	for _, gw := range gws.Items {
		if autoReservations(&gw) && servesDHCP(&gw) {
			reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Name: gw.Name, Namespace: gw.Namespace}})
		}
	}
	return reqs
}
