package sitevpn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/networkgateway"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/gwipsec"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpnrules"
)

const (
	// initContainerName is the router pod's init container; with IPsec on it
	// loads the kernel modules, so a failed load fails it.
	initContainerName = "enable-forwarding"
	// kernelModulesMissing is the condition raised when that load failed.
	kernelModulesMissing = "KernelModulesMissing"
)

// routerIPsec is the ipsec section of the router's status snapshot, as
// gw-ipsecd writes it. Connections are keyed "<VPCSiteVPN name>/<connection name>".
type routerIPsec struct {
	Connections map[string]struct {
		State     string `json:"state"`
		Since     string `json:"since"`
		LastError string `json:"lastError"`
	} `json:"connections"`
	ConfigError string `json:"configError"`
}

// reconcileGatewayProvider reports a VPN that the gateway's router pod runs.
// The gateway reconciler writes the pod's config; this one only reads the
// result and makes no VPC call.
func (r *Reconciler) reconcileGatewayProvider(ctx context.Context, vpn *v1alpha1.VPCSiteVPN) (ctrl.Result, error) {
	gw := &v1alpha1.VPCNetworkGateway{}
	err := r.Get(ctx, types.NamespacedName{Namespace: vpn.Namespace, Name: vpn.Spec.GatewayRef}, gw)
	switch {
	case apierrors.IsNotFound(err):
		gw = nil
	case err != nil:
		return ctrl.Result{}, err
	}
	uplink := r.uplinkCIDR(ctx, gw)
	if err := vpnrules.ValidateGateway(vpn, gw, uplink); err != nil {
		forgetMetrics(vpn)
		return r.fail(ctx, vpn, err.Error())
	}
	if err := r.checkNetworks(ctx, vpn); err != nil {
		if _, ok := err.(refusal); ok {
			forgetMetrics(vpn)
			return r.fail(ctx, vpn, err.Error())
		}
		return ctrl.Result{}, err
	}
	if err := r.checkGatewaySharing(ctx, vpn, gw, uplink); err != nil {
		forgetMetrics(vpn)
		return r.fail(ctx, vpn, err.Error())
	}

	vpn.Status.Gateway = gw.Name
	active := int32(0)
	if gw.Spec.HighAvailability != nil && gw.Status.HighAvailability != nil {
		active = gw.Status.HighAvailability.ActiveMember
	}
	vpn.Status.ActiveMember = &active
	meta.RemoveStatusCondition(&vpn.Status.Conditions, kernelModulesMissing)

	if gw.Status.SiteHold != "" {
		forgetMetrics(vpn)
		return r.setPhase(ctx, vpn, "Pending", "the site is Standby; the VPN starts when it becomes Active", busyInterval)
	}

	pod, err := networkgateway.ActiveRouterPod(ctx, r.Client, gw)
	if err != nil {
		return ctrl.Result{}, err
	}
	if pod != nil {
		if msg := modprobeFailure(pod); msg != "" && networkgateway.PodHasIPsec(pod) {
			forgetMetrics(vpn)
			meta.SetStatusCondition(&vpn.Status.Conditions, metav1.Condition{
				Type: kernelModulesMissing, Status: metav1.ConditionTrue, Reason: "ModprobeFailed", Message: msg,
				ObservedGeneration: vpn.Generation,
			})
			return r.setPhase(ctx, vpn, "Failed", "the worker lacks the kernel modules IPsec needs: "+msg, refusedRetry)
		}
		if gw.Spec.HighAvailability == nil && !networkgateway.PodHasIPsec(pod) {
			forgetMetrics(vpn)
			return r.setPhase(ctx, vpn, "Provisioning", "the gateway's pod is being rebuilt to load IPsec support; it has no standby, so its traffic stops until the pod is ready", busyInterval)
		}
	}

	var snap routerIPsec
	if raw, ok := networkgateway.ActiveRouterStatus(ctx, r.Client, gw, r.StatusFetch); ok {
		var env struct {
			IPsec routerIPsec `json:"ipsec"`
		}
		if json.Unmarshal(raw, &env) == nil {
			snap = env.IPsec
		}
	}

	was := make(map[string]v1alpha1.VPNConnectionStatus, len(vpn.Status.Connections))
	for _, c := range vpn.Status.Connections {
		was[c.Name] = c
	}
	conns := make([]v1alpha1.VPNConnectionStatus, 0, len(vpn.Spec.Connections))
	for _, c := range vpn.Spec.Connections {
		now, err := r.routerConnection(ctx, vpn, c, snap)
		if err != nil {
			return ctrl.Result{}, err
		}
		settled := r.settle(vpn, was[c.Name], now)
		if t, err := time.Parse(time.RFC3339, snapSince(snap, vpn.Name, c.Name)); err == nil && settled.State == now.State {
			mt := metav1.NewTime(t)
			settled.Since = &mt
		}
		conns = append(conns, settled)
	}
	vpn.Status.Connections = conns
	r.reportPeerPorts(ctx, vpn, gw)
	r.reportVPCRoutes(vpn, gw)

	phase, msg := phaseOf(vpn)
	if snap.ConfigError != "" {
		phase, msg = "Degraded", "the router could not load the configuration: "+snap.ConfigError
	}
	r.publishMetrics(vpn)
	wait := quietInterval
	if phase != "Ready" {
		wait = busyInterval
	}
	return r.setPhase(ctx, vpn, phase, msg, wait)
}

// checkGatewaySharing says why the gateway's config leaves this VPN out, or
// returns nil. It repeats the gateway reconciler's choice: VPNs are taken
// oldest first, and one that conflicts with an older accepted VPN is left out.
// The VPN's own connections must also render, tried with placeholder keys (one
// per Secret and key, so a peer with two different keys is caught).
func (r *Reconciler) checkGatewaySharing(ctx context.Context, vpn *v1alpha1.VPCSiteVPN, gw *v1alpha1.VPCNetworkGateway, uplink string) error {
	list := &v1alpha1.VPCSiteVPNList{}
	if err := r.List(ctx, list, client.InNamespace(vpn.Namespace)); err != nil {
		return err
	}
	var older []*v1alpha1.VPCSiteVPN
	for i := range list.Items {
		o := &list.Items[i]
		if o.Name != vpn.Name && o.Spec.Provider == "gateway" && o.Spec.GatewayRef == vpn.Spec.GatewayRef &&
			o.DeletionTimestamp.IsZero() && vpnrules.Older(o, vpn) {
			older = append(older, o)
		}
	}
	sort.Slice(older, func(i, j int) bool { return vpnrules.Older(older[i], older[j]) })
	var accepted []*v1alpha1.VPCSiteVPN
	for _, o := range older {
		if vpnrules.ValidateGateway(o, gw, uplink) == nil && vpnrules.ConflictsWith(o, accepted) == nil {
			accepted = append(accepted, o)
		}
	}
	if err := vpnrules.ConflictsWith(vpn, accepted); err != nil {
		return err
	}

	in := gwipsec.Input{LocalAddress: "192.0.2.1", UplinkGateway: "192.0.2.2", ConfigDir: "/placeholder"}
	for _, c := range vpn.Spec.Connections {
		var cred gwipsec.Credentials
		if c.PSKRef != nil {
			cred.PSK = "placeholder-" + c.PSKRef.Name + "/" + c.PSKRef.Key
		}
		if isCertConn(c) {
			cred.Cert = []byte("placeholder-cert-" + c.CertRef)
			cred.Key = []byte("placeholder-key-" + c.CertRef)
			cred.CA = []byte("placeholder-ca-" + c.PeerCARef)
		} else if c.PSKRef == nil {
			cred.PSK = "placeholder"
		}
		in.Conns = append(in.Conns, vpnrules.GatewayConn(vpn, c, isEnabled(c), cred))
	}
	if _, err := gwipsec.Render(in); err != nil {
		return fmt.Errorf("the gateway cannot run this VPN: %w", err)
	}
	return nil
}

func snapSince(snap routerIPsec, vpn, conn string) string {
	return snap.Connections[vpn+"/"+conn].Since
}

// routerConnection is one connection as the router reports it. A connection
// the router does not list is Connecting; when its key is the reason, the
// message says so, in the words the managed provider uses.
func (r *Reconciler) routerConnection(ctx context.Context, vpn *v1alpha1.VPCSiteVPN, c v1alpha1.VPNConnectionSpec, snap routerIPsec) (v1alpha1.VPNConnectionStatus, error) {
	if !isEnabled(c) {
		return v1alpha1.VPNConnectionStatus{Name: c.Name, State: "Disabled"}, nil
	}
	if e, ok := snap.Connections[vpn.Name+"/"+c.Name]; ok && e.State != "" {
		return v1alpha1.VPNConnectionStatus{Name: c.Name, State: e.State, LastError: e.LastError}, nil
	}
	now := v1alpha1.VPNConnectionStatus{Name: c.Name, State: "Connecting"}
	var err error
	if isCertConn(c) {
		err = r.checkCertSecrets(ctx, vpn.Namespace, c)
	} else {
		_, err = r.readPSK(ctx, vpn.Namespace, c.PSKRef)
	}
	if err != nil {
		var w waiting
		if !errors.As(err, &w) {
			return now, err
		}
		now.Message = w.Error()
	}
	return now, nil
}

// isCertConn says the connection logs in with a certificate, as the gateway
// reconciler and the renderer decide it.
func isCertConn(c v1alpha1.VPNConnectionSpec) bool {
	return c.PeerID != "" || c.CertRef != "" || c.PeerCARef != ""
}

// checkCertSecrets says what a certificate connection still waits for: the
// certificate Secret (tls.crt, tls.key) and the CA Secret (ca.crt), each with
// the opt-in label. Only names are put in the message, never Secret contents.
func (r *Reconciler) checkCertSecrets(ctx context.Context, namespace string, c v1alpha1.VPNConnectionSpec) error {
	if c.CertRef != "" {
		if err := r.checkSecretParts(ctx, namespace, c.CertRef, "tls.crt", "tls.key"); err != nil {
			return err
		}
	}
	if c.PeerCARef != "" {
		return r.checkSecretParts(ctx, namespace, c.PeerCARef, "ca.crt")
	}
	return nil
}

// checkSecretParts returns waiting for the first thing the Secret lacks.
func (r *Reconciler) checkSecretParts(ctx context.Context, namespace, name string, keys ...string) error {
	secret := &corev1.Secret{}
	err := r.secretReader().Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, secret)
	if apierrors.IsNotFound(err) {
		return waiting(fmt.Sprintf("waiting for Secret %q", name))
	}
	if err != nil {
		return err
	}
	if secret.Labels[annotations.VPNCertSecretLabel] != "true" {
		return waiting(fmt.Sprintf("waiting for Secret %q: the label %s=true", name, annotations.VPNCertSecretLabel))
	}
	for _, k := range keys {
		if len(secret.Data[k]) == 0 {
			return waiting(fmt.Sprintf("waiting for Secret %q: %s", name, k))
		}
	}
	return nil
}

// secretReader is the uncached reader for Secrets.
func (r *Reconciler) secretReader() client.Reader {
	if r.Secrets != nil {
		return r.Secrets
	}
	return r.Client
}

// uplinkCIDR is the CIDR of the gateway's uplink subnet, or "" when it cannot
// be told. ValidateGateway then checks against the gateway's own networks only.
func (r *Reconciler) uplinkCIDR(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) string {
	if gw == nil || gw.Spec.Uplink == nil || r.NetworkResolver == nil {
		return ""
	}
	rn, err := r.NetworkResolver(ctx, gw.Spec.Uplink.Network, gw.Spec.Uplink.Namespace)
	if err != nil {
		log.FromContext(ctx).Info("Cannot resolve the uplink network; checking the VPN against the gateway's own networks only", "network", gw.Spec.Uplink.Network, "error", err.Error())
		return ""
	}
	return rn.CIDR
}

// modprobeFailure returns why the init container failed, or "" if it did not.
// A container that completed has not failed, whatever an earlier run did. One
// that has not completed (a crash loop) shows its last failure in the previous
// state.
func modprobeFailure(pod *corev1.Pod) string {
	for _, s := range pod.Status.InitContainerStatuses {
		if s.Name != initContainerName {
			continue
		}
		t := s.State.Terminated
		if t == nil {
			t = s.LastTerminationState.Terminated
		}
		if t != nil && t.ExitCode != 0 {
			if t.Message != "" {
				return t.Message
			}
			return fmt.Sprintf("the %s init container exited with code %d", initContainerName, t.ExitCode)
		}
	}
	return ""
}

// vpnsOfGateway maps a gateway to the provider gateway VPNs that name it.
func (r *Reconciler) vpnsOfGateway(ctx context.Context, obj client.Object) []reconcile.Request {
	list := &v1alpha1.VPCSiteVPNList{}
	if err := r.List(ctx, list, client.InNamespace(obj.GetNamespace())); err != nil {
		return nil
	}
	var out []reconcile.Request
	for _, v := range list.Items {
		if v.Spec.Provider == "gateway" && v.Spec.GatewayRef == obj.GetName() {
			out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: v.Namespace, Name: v.Name}})
		}
	}
	return out
}

// vpnsOfRouterPod maps a router pod to the VPNs of the gateway that controls it.
func (r *Reconciler) vpnsOfRouterPod(ctx context.Context, obj client.Object) []reconcile.Request {
	name := networkgateway.GatewayOfPod(obj)
	if name == "" {
		return nil
	}
	gw := &v1alpha1.VPCNetworkGateway{ObjectMeta: metav1.ObjectMeta{Namespace: obj.GetNamespace(), Name: name}}
	return r.vpnsOfGateway(ctx, gw)
}
