package networkgateway

import (
	"context"
	stderrors "errors"
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"sync"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/idcheck"
	fw "github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/gwlb"
	lbpkg "github.com/IBM/rovs-vpc-cni-lite/pkg/loadbalancer"
)

// lbWorld is what a gateway's load balancers are admitted and filled from.
type lbWorld struct {
	lbs    []v1alpha1.VPCLoadBalancer
	kinds  map[string]string
	loaded fw.Loaded
	vvms   []v1alpha1.VPCVirtualMachine
	leases map[string][]gwlb.Lease // network → leases
	inUse  map[string]string       // "<network>/<address>" → who holds it
	// foreign maps a VM address to the namespaces whose VMs hold it, and
	// subnets a LocalNet network to the subnet its cluster admin set, both
	// for the static-member check.
	foreign map[string]map[string]bool
	subnets map[string]netip.Prefix
}

// loadLBWorld reads the load balancers of the gateway's namespace, the
// networks, every workload, and the leases the router reported per interface
// (hosts, from its status snapshot; nil when it could not be read).
func loadLBWorld(ctx context.Context, c client.Reader, gw *v1alpha1.VPCNetworkGateway, hosts map[string][][2]string) (lbWorld, error) {
	var w lbWorld
	lbs := &v1alpha1.VPCLoadBalancerList{}
	if err := c.List(ctx, lbs, client.InNamespace(gw.Namespace)); err != nil {
		return w, fmt.Errorf("list load balancers: %w", err)
	}
	w.lbs = lbs.Items
	nets, err := fw.LoadNetworkObjects(ctx, c)
	if err != nil {
		return w, err
	}
	w.kinds = nets.Kinds()
	// CUDNs are cluster-scoped: only a cluster admin writes their subnet.
	w.subnets = map[string]netip.Prefix{}
	for _, c := range nets.CUDNs {
		if p, err := netip.ParsePrefix(c.GetAnnotations()[annotations.CIDR]); err == nil && w.kinds[c.GetName()] == "LocalNet" {
			w.subnets[c.GetName()] = p.Masked()
		}
	}
	vvms := &v1alpha1.VPCVirtualMachineList{}
	if err := c.List(ctx, vvms); err != nil {
		return w, fmt.Errorf("list VPCVirtualMachines: %w", err)
	}
	w.vvms = vvms.Items
	if w.loaded, err = fw.LoadWorkloads(ctx, c, vvms.Items, nets); err != nil {
		return w, err
	}
	w.leases = leasesOf(gw, hosts)
	w.inUse = map[string]string{}
	for network, ls := range w.leases {
		for _, l := range ls {
			w.inUse[network+"/"+l.IP] = "the DHCP lease of " + l.MAC
		}
	}
	w.foreign = map[string]map[string]bool{}
	for _, wl := range w.loaded.Workloads {
		for _, p := range wl.Ports {
			if p.IP == "" {
				continue
			}
			w.inUse[p.Network+"/"+p.IP] = "VM " + wl.Namespace + "/" + wl.Name
			if a, err := netip.ParseAddr(p.IP); err == nil {
				k := a.String()
				if w.foreign[k] == nil {
					w.foreign[k] = map[string]bool{}
				}
				w.foreign[k][wl.Namespace] = true
			}
		}
	}
	return w, nil
}

// AdmitLoadBalancers says which load balancers the gateway serves and why the
// others are refused. routerStatus is the router's status snapshot (its
// leases), or nil. secrets reads Secrets: it must be an uncached reader, as the
// operator may get Secrets but not list them. The load balancer controller
// calls it, so its refusals are the gateway's. staticCIDRs are the admin's
// ranges for static members.
func AdmitLoadBalancers(ctx context.Context, c, secrets client.Reader, gw *v1alpha1.VPCNetworkGateway, routerStatus []byte, staticCIDRs []string) ([]gwlb.Admitted, map[string]string, error) {
	w, err := loadLBWorld(ctx, c, gw, hostsOf(routerStatus))
	if err != nil {
		return nil, nil, err
	}
	return admitAll(ctx, secrets, gw, w, staticCIDRs)
}

// admitAll is gwlb.Admit over the world, after leaving out the load balancers
// whose certificate Secret is missing or not a TLS Secret (the router mounts
// those Secrets, so a bad one must never reach it) or whose static members are
// not the gateway's to reach (gwlb.CheckStatic).
func admitAll(ctx context.Context, secrets client.Reader, gw *v1alpha1.VPCNetworkGateway, w lbWorld, staticCIDRs []string) ([]gwlb.Admitted, map[string]string, error) {
	var admin []netip.Prefix
	for _, c := range staticCIDRs {
		if p, err := netip.ParsePrefix(c); err == nil {
			admin = append(admin, p.Masked())
		}
	}
	refusedEarly := map[string]string{}
	var ok []v1alpha1.VPCLoadBalancer
	for _, l := range w.lbs {
		if l.Spec.Placement.Gateway == gw.Name {
			msg, err := CheckTLSSecrets(ctx, secrets, &l)
			if err != nil {
				return nil, nil, err
			}
			if msg != "" {
				refusedEarly[l.Name] = msg
				continue
			}
			if err := gwlb.CheckStatic(gw, l, admin, w.subnets, w.foreign); err != nil {
				refusedEarly[l.Name] = err.Error()
				continue
			}
		}
		ok = append(ok, l)
	}
	admitted, refused := gwlb.Admit(gw, ok, w.kinds, w.inUse)
	for name, msg := range refusedEarly {
		refused[name] = msg
	}
	return admitted, refused, nil
}

// CheckTLSSecrets requires each https listener's Secret in the load
// balancer's namespace, of type kubernetes.io/tls. It returns the refusal, or
// "" when all are there. c must be an uncached reader (see AdmitLoadBalancers).
func CheckTLSSecrets(ctx context.Context, c client.Reader, lb *v1alpha1.VPCLoadBalancer) (string, error) {
	for i, l := range lb.Spec.Listeners {
		if l.TLS == nil || l.TLS.SecretRef == "" {
			continue
		}
		s := &corev1.Secret{}
		if err := c.Get(ctx, types.NamespacedName{Namespace: lb.Namespace, Name: l.TLS.SecretRef}, s); err != nil {
			if errors.IsNotFound(err) {
				return fmt.Sprintf("listeners[%d].tls.secretRef: Secret %s is not in namespace %s", i, l.TLS.SecretRef, lb.Namespace), nil
			}
			return "", err
		}
		if s.Type != corev1.SecretTypeTLS {
			return fmt.Sprintf("listeners[%d].tls.secretRef: Secret %s is not of type kubernetes.io/tls", i, l.TLS.SecretRef), nil
		}
	}
	return "", nil
}

// leasesOf turns the hosts per router interface into leases per gateway network.
func leasesOf(gw *v1alpha1.VPCNetworkGateway, hosts map[string][][2]string) map[string][]gwlb.Lease {
	out := map[string][]gwlb.Lease{}
	for i, iface := range gwlb.Ifaces(gw) {
		network := gw.Spec.Networks[i].Name
		for _, h := range hosts[iface] {
			out[network] = append(out[network], gwlb.Lease{MAC: h[0], IP: h[1]})
		}
	}
	return out
}

// LeasedWorkloads are the running VMs of the gateway's namespace on its
// networks with no IPAM, at the address the gateway's DHCP leased them, trusted
// as the router's config trusts them (gwlb.PoolMembers). routerStatus is the
// router's status snapshot; nil leases nothing. The console's member preview
// uses it, so it shows the members the router will get.
func LeasedWorkloads(ctx context.Context, c client.Reader, gw *v1alpha1.VPCNetworkGateway, routerStatus []byte) ([]fw.Workload, error) {
	leases := leasesOf(gw, hostsOf(routerStatus))
	if len(leases) == 0 {
		return nil, nil
	}
	vms, err := fw.ListKubeVirt(ctx, c, "VirtualMachineList")
	if err != nil {
		return nil, err
	}
	vmis, err := fw.ListKubeVirt(ctx, c, "VirtualMachineInstanceList")
	if err != nil {
		return nil, err
	}
	nadNetwork, err := layer2Attachments(ctx, c, gw, vmis)
	if err != nil {
		return nil, err
	}
	return gwlb.LeaseWorkloads(gw.Namespace, gwlb.L2Interfaces(vms, vmis, nadNetwork), leases), nil
}

// hostsOf reads the leases per interface from a router status snapshot.
func hostsOf(raw []byte) map[string][][2]string {
	if raw == nil {
		return nil
	}
	snap, err := parseSnapshot(raw)
	if err != nil {
		return nil
	}
	out := map[string][][2]string{}
	for iface, s := range snap {
		out[iface] = s.Hosts
	}
	return out
}

// ensureLBConfig writes the router's load balancer config into the ConfigMap
// <gateway>-lb, which the gateway owns. It always exists, so the router's mount
// never changes with the load balancers. It returns the certificate Secrets the
// router must mount, and keeps them for the desired pod.
func (r *Reconciler) ensureLBConfig(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) ([]gwlb.Cert, error) {
	// With no load balancer naming the gateway there is nothing to read: the
	// config is empty, whatever else fails to load.
	lbs := &v1alpha1.VPCLoadBalancerList{}
	if err := r.List(ctx, lbs, client.InNamespace(gw.Namespace)); err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(lbs.Items, func(l v1alpha1.VPCLoadBalancer) bool {
		return l.Spec.Placement.Gateway == gw.Name && lbpkg.IsGateway(l.Spec)
	}) {
		out := gwlb.Render(nil, nil)
		if err := r.writeLBConfigMap(ctx, gw, out); err != nil {
			return nil, err
		}
		r.setLBCerts(gw, nil)
		return nil, nil
	}
	var hosts map[string][][2]string
	if snap, ok := r.readSnapshot(ctx, gw, false); ok {
		hosts = map[string][][2]string{}
		for iface, s := range snap {
			hosts[iface] = s.Hosts
		}
	}
	w, err := loadLBWorld(ctx, r.Client, gw, hosts)
	if err != nil {
		return nil, err
	}
	admitted, _, err := admitAll(ctx, r.secretReader(), gw, w, r.StaticMemberCIDRs)
	if err != nil {
		return nil, err
	}

	nadNetwork, err := layer2Attachments(ctx, r.Client, gw, w.loaded.VMIs)
	if err != nil {
		return nil, err
	}
	l2 := gwlb.L2Interfaces(w.loaded.VMs, w.loaded.VMIs, nadNetwork)
	deleting := map[string]bool{}
	for _, vm := range w.vvms {
		if vm.Namespace == gw.Namespace && !vm.DeletionTimestamp.IsZero() {
			deleting[vm.Name] = true
		}
	}
	members := map[string]map[string][]gwlb.Member{}
	for _, a := range admitted {
		members[a.LB.Name] = map[string][]gwlb.Member{}
		for _, p := range a.LB.Spec.Pools {
			members[a.LB.Name][p.Name] = gwlb.PoolMembers(a.LB, p, w.loaded.Workloads, l2, w.leases, deleting)
		}
	}
	out := gwlb.Render(admitted, members)
	if err := r.writeLBConfigMap(ctx, gw, out); err != nil {
		return nil, err
	}
	r.setLBCerts(gw, out.Certs)
	return out.Certs, nil
}

// layer2Attachments maps "<namespace>/<attachment>" to the gateway network it
// belongs to, for the gateway's networks with no IPAM, in every namespace that
// runs a VM. An attachment counts only when a real network that serves the
// namespace controls it (networkServes): a team can make one with any name.
func layer2Attachments(ctx context.Context, c client.Reader, gw *v1alpha1.VPCNetworkGateway, vmis []unstructured.Unstructured) (map[string]string, error) {
	namespaces := map[string]bool{}
	for _, vmi := range vmis {
		namespaces[vmi.GetNamespace()] = true
	}
	out := map[string]string{}
	for ns := range namespaces {
		for _, n := range gw.Spec.Networks {
			if n.Kind == "UserDefinedNetwork" && n.Namespace != "" && n.Namespace != ns {
				continue
			}
			err := networkServes(ctx, c, ns, n.Name, n.Kind)
			switch {
			case err == nil:
				out[ns+"/"+n.Name] = n.Name
			case idcheck.IsRefused(err):
			default:
				return nil, err
			}
		}
	}
	return out, nil
}

func (r *Reconciler) writeLBConfigMap(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, out gwlb.Rendered) error {
	want := map[string]string{"haproxy.cfg": out.HAProxy, "lb.json": string(out.LBJSON)}
	name := types.NamespacedName{Name: lbConfigMapName(gw), Namespace: gw.Namespace}
	cm := &corev1.ConfigMap{}
	err := r.Get(ctx, name, cm)
	switch {
	case errors.IsNotFound(err):
		cm = &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name.Name, Namespace: name.Namespace,
			Labels: map[string]string{"app.kubernetes.io/managed-by": "rovs-vpc-cni-lite"}}, Data: want}
		if err := ctrl.SetControllerReference(gw, cm, r.Scheme); err != nil {
			return err
		}
		return r.Create(ctx, cm)
	case err != nil:
		return fmt.Errorf("get ConfigMap %s: %w", name.Name, err)
	}
	// Namespace editors can write ConfigMaps. One the gateway does not control
	// is not ours to fill, and the router must not run what it holds.
	if !metav1.IsControlledBy(cm, gw) {
		return fmt.Errorf("%w: ConfigMap %s exists and is not controlled by this gateway; delete or rename it", errLBConfigNotOurs, name.Name)
	}
	if mapsEqual(cm.Data, want) {
		return nil
	}
	cm.Data = want
	return r.Update(ctx, cm)
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// errLBConfigNotOurs marks a ConfigMap of the router's name that the gateway
// does not control: the router must not start while it is there.
var errLBConfigNotOurs = stderrors.New("the load balancer config is not the gateway's")

// lbCerts holds, per gateway, the certificates the last config named, so the
// desired pod mounts them.
var lbCerts sync.Map // types.UID → []gwlb.Cert

func (r *Reconciler) setLBCerts(gw *v1alpha1.VPCNetworkGateway, certs []gwlb.Cert) {
	lbCerts.Store(gw.UID, append([]gwlb.Cert(nil), certs...))
}

func (r *Reconciler) lbCertsOf(gw *v1alpha1.VPCNetworkGateway) []gwlb.Cert {
	v, ok := lbCerts.Load(gw.UID)
	if !ok {
		return nil
	}
	return v.([]gwlb.Cert)
}

// vmiWatch is a VirtualMachineInstance for the gateway's watch, woken only
// when what a Layer2 member is read from changes (see vmiInterfacesChanged).
func vmiWatch() (client.Object, builder.WatchesOption) {
	vmi := &unstructured.Unstructured{}
	vmi.SetGroupVersionKind(fw.KubeVirtGV.WithKind("VirtualMachineInstance"))
	return vmi, builder.WithPredicates(predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
		return vmiInterfacesChanged(e.ObjectOld, e.ObjectNew)
	}})
}

// vmiInterfacesChanged says whether a VM instance's phase or interface MACs
// changed. Running VMs write their status often (guest agent, conditions);
// none of that changes a member.
func vmiInterfacesChanged(oldObj, newObj client.Object) bool {
	key := func(o client.Object) string {
		u, ok := o.(*unstructured.Unstructured)
		if !ok {
			return ""
		}
		phase, _, _ := unstructured.NestedString(u.Object, "status", "phase")
		ifaces, _, _ := unstructured.NestedSlice(u.Object, "status", "interfaces")
		k := phase
		for _, i := range ifaces {
			m, _ := i.(map[string]interface{})
			name, _, _ := unstructured.NestedString(m, "name")
			mac, _, _ := unstructured.NestedString(m, "mac")
			k += "|" + name + "=" + mac
		}
		return k
	}
	return key(oldObj) != key(newObj)
}

// gatewaysForLB wakes the gateway a load balancer names.
func (r *Reconciler) gatewaysForLB(_ context.Context, obj client.Object) []reconcile.Request {
	lb, ok := obj.(*v1alpha1.VPCLoadBalancer)
	if !ok || lb.Spec.Placement.Gateway == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: lb.Namespace, Name: lb.Spec.Placement.Gateway}}}
}

// gatewaysOfLBsIn wakes every gateway a load balancer in the object's namespace
// names, once each, so members follow VMs.
func (r *Reconciler) gatewaysOfLBsIn(ctx context.Context, obj client.Object) []reconcile.Request {
	lbs := &v1alpha1.VPCLoadBalancerList{}
	if err := r.List(ctx, lbs, client.InNamespace(obj.GetNamespace())); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "list load balancers for a VM event", "namespace", obj.GetNamespace())
		return nil
	}
	seen := map[string]bool{}
	var out []reconcile.Request
	for _, l := range lbs.Items {
		if g := l.Spec.Placement.Gateway; g != "" && lbpkg.IsGateway(l.Spec) && !seen[g] {
			seen[g] = true
			out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: l.Namespace, Name: g}})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// secretReader reads Secrets uncached when the manager gave a reader: the
// operator may get Secrets but not list or watch them. Tests use Client.
func (r *Reconciler) secretReader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}
