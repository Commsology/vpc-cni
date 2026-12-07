package networkgateway

import (
	"context"
	stderrors "errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/idcheck"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/dnssvcs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/finalizers"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// vpcAPI is what the reconciler asks of VPC: the client plus the address
// prefixes, which it reads to keep VPN peer networks out of the VPC's own space.
type vpcAPI interface {
	vpc.Client
	vpc.AddressPrefixService
}

// Reconciler reconciles VPCNetworkGateway objects.
type Reconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder
	VPC      vpcAPI
	// IDs checks the VPC IDs a spec names. nil skips the checks; main.go must set it.
	IDs       *idcheck.Checker
	ClusterID string
	// GatewayImage is the operator-owned router image. Gateways cannot choose
	// their own: the pod runs with network capabilities and a privileged init step.
	GatewayImage string
	VPCID        string
	Zone         string
	// SiteName is this cluster's site (SITE_NAME); "" means a single site, never held.
	SiteName string
	// NetworkResolver resolves a CUDN/UDN name to its VPC backing (subnet id,
	// VLAN, topology) via annotations. Required for the uplink path: the VPC
	// API rejects a VNI prototype without a subnet.
	NetworkResolver func(ctx context.Context, ref, namespace string) (network.ResolvedNetwork, error)
	// BMServerPicker returns the bare metal server the uplink VNI is bound to
	// via a VLAN attachment (RYO mode). When nil the attach step is skipped.
	BMServerPicker func(ctx context.Context) (string, error)
	// Mode selects RYO (direct VPC VLAN attach) or ROVS behaviour. In ROVS
	// mode the VPC VLAN attach/detach steps are skipped entirely — the VLAN
	// binding is carried by the containers API (see ROVS below), never a VPC
	// VLAN attachment resource.
	Mode rovs.ClusterMode
	// DetectOnly makes the heartbeat only detect failures and promote; it does no
	// leader-only upkeep and writes no steady-state status.
	DetectOnly bool
	// PodName is this operator pod's name (POD_NAME), for events and logs; empty
	// falls back to the hostname.
	PodName string
	// ROVS is the containers-API client used to attach the uplink VNI to a
	// cluster worker. Required in ROVS mode; nil in RYO.
	ROVS rovs.ROVSClient
	// DNSServers are the resolvers advertised to DHCP guests (option 6) when
	// spec.dhcp.dns.nameservers is unset. A DHCP guest gets no cloud-init
	// networkData, so without these it has no resolver at all.
	DNSServers []string
	// DNSPublisher writes VM names into a DNS Services zone for gateways that
	// set spec.dns.publish. nil leaves those gateways with a failed condition.
	DNSPublisher dnssvcs.Client
	// PodMonitorInterval is the scrape interval for the PodMonitor made in each
	// gateway namespace (GATEWAY_PODMONITOR_INTERVAL). Empty makes none.
	PodMonitorInterval string
	// DNSPublishAllow lists the "instanceID/zoneID" pairs a gateway may publish
	// to. A gateway spec is editable by tenants and the operator writes with its
	// own credentials, so only the cluster admin's list decides. Empty allows none.
	DNSPublishAllow []string
	// Snapshot reads the router's status from its pod IP; nil means a TCP read
	// of the status port. Tests set it.
	Snapshot func(ctx context.Context, podIP string) ([]byte, error)
	// Now returns the current time; nil means time.Now. Tests set it to run
	// the DHCP/DNS drain without waiting for hours.
	Now func() time.Time
	// SCCClusterRole switches on SCC management (set from
	// GATEWAY_SCC_CLUSTERROLE). When set, the reconciler ensures a dedicated
	// token-less router ServiceAccount in each gateway's namespace, runs the
	// router pod under it, and pins the pod to the router SCC with the
	// required-scc annotation. The SCC is granted to the operator, never to the
	// ServiceAccount. Empty disables SCC management (the pod uses the namespace
	// default SA).
	SCCClusterRole string

	// ImagePullNamespace is the namespace the router image is pulled from (the
	// release namespace). When set, the operator lets the account a router pod
	// runs as pull from it, one RoleBinding per gateway namespace, and takes the
	// grant away with the namespace's last gateway. Empty = no grants.
	ImagePullNamespace string
	// Tenants decides whether a tenant's namespace may hold this gateway. nil
	// skips the check, as does a namespace that belongs to no tenant.
	Tenants *tenant.Admitter
	// APIReader reads the router ServiceAccount uncached (the manager's API
	// reader): the operator may only get ServiceAccounts, and a cached read
	// would need a cluster-wide watch. When nil the pull-secret checks are
	// skipped. The failover code also reads the gateway through it before it
	// promotes or writes to the VPC, so a stale cache cannot start a second
	// promotion; when nil it reads through Client.
	APIReader client.Reader

	// StaticMemberCIDRs are the ranges an admin allows as load balancer static
	// members in any namespace (as on the load balancer controller).
	StaticMemberCIDRs []string

	// MemberClient reaches the agent in each high availability member pod.
	MemberClient MemberClient

	// haMu guards haProbes, the operator's count of missed probes per member.
	haMu      sync.Mutex
	haProbes  map[string]*haProbe
	haVetoes  map[string]int       // consecutive beats the witness vetoed a promotion, per gateway
	haHealthy map[string]time.Time // since when the preferred member has been healthy, per gateway
	haPeers   map[string]peerSent  // the peer address last sent to each member
	haLeases  map[string]time.Time // when leases were last copied, per gateway
}

const (
	// routerServiceAccount is the dedicated ServiceAccount the router pod runs
	// under when SCC management is enabled. Dedicated on purpose: binding the
	// namespace default SA to the privileged SCC would elevate every pod in
	// the namespace.
	routerServiceAccount = "vng-router"
	// routerSCCRoleBinding was created by earlier operator versions to grant
	// routerServiceAccount use of the SCC. It is removed wherever it is found:
	// namespace editors can impersonate ServiceAccounts, so no tenant-reachable
	// ServiceAccount may hold a privileged SCC.
	routerSCCRoleBinding = "vng-router-scc"
	// routerSCCName is the SCC the router pod must be admitted under. The
	// operator creates the pod, so admission uses the operator's own rights.
	routerSCCName = "rovs-vpc-cni-lite-router"
	sccAnnotation = "openshift.io/required-scc"
)

// Reconcile handles VPCNetworkGateway create/update/delete events.
//
// Uplink path (implemented here — Task 9):
//  1. Add finalizer
//  2. Create/verify uplink VNI
//  3. Create/manage floating IP if spec.uplink.floatingIP.enabled
//  4. Create VPC routes from spec.uplink.vpcRoutes
//  5. Update status; set phase to "Provisioning"
//
// Pod creation (Task 11) and deletion cleanup (Task 12) are stubbed.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	logger.Info("Reconciling VPCNetworkGateway", "name", req.Name, "namespace", req.Namespace)

	vng := &v1alpha1.VPCNetworkGateway{}
	if err := r.Get(ctx, req.NamespacedName, vng); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		logger.Error(err, "Failed to fetch VPCNetworkGateway")
		return ctrl.Result{}, err
	}

	if !vng.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, vng)
	}

	return r.reconcileNormal(ctx, vng)
}

// reconcileNormal handles creation and updates.
func (r *Reconciler) reconcileNormal(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	// A Standby site holds back what makes the gateway live, even for a gateway
	// refused below: the hold is read first.
	hold, err := r.holdFor(ctx)
	if err != nil {
		logger.Error(err, "Failed to read the site")
		return ctrl.Result{RequeueAfter: 30 * time.Second}, r.setFailedStatus(ctx, vng, "SiteReadFailed", fmt.Sprintf("could not read the site: %v", err))
	}
	vng.Status.SiteHold = hold.Mode

	// Step 0: Refuse a spec whose values would be rendered into the router
	// script unchecked, before anything is created. Editing the spec
	// triggers a fresh reconcile, so there is nothing to requeue.
	if err := validateGateway(vng); err != nil {
		logger.Info("Rejecting invalid VPCNetworkGateway spec", "reason", err.Error())
		r.dropLiveWhileHeld(ctx, vng)
		return ctrl.Result{}, r.setFailedStatus(ctx, vng, "InvalidSpec", fmt.Sprintf("invalid spec: %v", err))
	}

	// Step 0b: Refuse a spec that names another team's resources, before
	// anything is created or changed. A running gateway that now breaks a rule
	// keeps its pod, routes, VNI and floating IP: only its status changes. A
	// refusal requeues because a network attachment that appears later clears it.
	if err := r.checkReferences(ctx, vng); err != nil {
		r.dropLiveWhileHeld(ctx, vng)
		if idcheck.IsRefused(err) {
			logger.Info("Refusing VPCNetworkGateway reference", "reason", err.Error())
			if r.Recorder != nil {
				r.Recorder.Eventf(vng, "Warning", "RefusedReference", "%s", err.Error())
			}
			return ctrl.Result{RequeueAfter: 60 * time.Second}, r.setFailedStatus(ctx, vng, "RefusedReference", err.Error())
		}
		logger.Error(err, "Failed to check VPCNetworkGateway references")
		return ctrl.Result{RequeueAfter: 30 * time.Second}, r.setFailedStatus(ctx, vng, "ReferenceCheckFailed", fmt.Sprintf("could not check references: %v", err))
	}

	// Step 0c: Ask the tenant that owns the namespace whether the gateway may
	// hold what it wants, before anything is created. A running gateway that is
	// now refused keeps its pod, routes, VNI and floating IP.
	if res, stop, err := r.admitTenant(ctx, vng); stop || err != nil {
		if vng.Status.SiteHold != "" {
			r.dropLiveWhileHeld(ctx, vng)
			if uerr := r.Status().Update(ctx, vng); uerr != nil {
				logger.Info("Could not record the held state of a refused gateway", "error", uerr.Error())
			}
		}
		return res, err
	}

	// Step 1: Add finalizer
	if err := finalizers.EnsureAdded(ctx, r.Client, vng, finalizers.NetworkGatewayCleanup); err != nil {
		logger.Error(err, "Failed to add finalizer")
		return ctrl.Result{}, err
	}

	// Step 1b: A Standby site holds back what makes the gateway live. Adding
	// the finalizer reloads the object, so the hold is set again.
	vng.Status.SiteHold = hold.Mode
	if hold.Mode == "PilotLight" {
		return r.reconcilePilotLight(ctx, vng, hold)
	}

	// High availability switched off: member 0 stays, member 1 goes.
	if !haEnabled(vng) && vng.Status.HighAvailability != nil {
		done, err := r.releaseHA(ctx, vng)
		if err != nil {
			logger.Info("Cannot remove high availability yet", "reason", err.Error())
			return ctrl.Result{RequeueAfter: 30 * time.Second}, r.setFailedStatus(ctx, vng, "HighAvailabilityRelease", err.Error())
		}
		if !done {
			return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
		}
	}

	// High availability: the member pair, the one decider. Admission first —
	// a standby needs a second worker — then both members' state exists.
	if haEnabled(vng) {
		if err := r.admitHA(ctx, vng); err != nil {
			logger.Info("Refusing high availability", "reason", err.Error())
			return ctrl.Result{RequeueAfter: 60 * time.Second}, r.setFailedStatus(ctx, vng, "NotEnoughWorkers", err.Error())
		}
		ensureMembers(vng)
	}
	seen := viewOf(vng)

	// Steps 2-4: Uplink path — only when spec.uplink is set
	if vng.Spec.Uplink != nil {
		if haEnabled(vng) {
			if r.rolesMoved(ctx, vng, seen) {
				return ctrl.Result{Requeue: true}, nil
			}
			if err := r.reconcileHAUplinks(ctx, vng); err != nil {
				logger.Error(err, "Failed to reconcile uplinks")
				return ctrl.Result{RequeueAfter: 30 * time.Second}, r.setFailedStatus(ctx, vng, "UplinkFailed", fmt.Sprintf("Uplink reconcile failed: %v", err))
			}
		} else if err := r.reconcileUplink(ctx, vng); err != nil {
			logger.Error(err, "Failed to reconcile uplink")
			return ctrl.Result{RequeueAfter: 30 * time.Second}, r.setFailedStatus(ctx, vng, "UplinkFailed", fmt.Sprintf("Uplink reconcile failed: %v", err))
		}
	}

	// Step 4b: Ensure the DHCP lease PVC before the pod that mounts it —
	// otherwise the pod is scheduled against an unbound claim and stays Pending.
	if err := r.ensureLeasePVC(ctx, vng); err != nil {
		logger.Error(err, "Failed to ensure DHCP lease PVC")
		return ctrl.Result{RequeueAfter: 30 * time.Second}, r.setFailedStatus(ctx, vng, "LeasePVCFailed", fmt.Sprintf("Failed to ensure DHCP lease PVC: %v", err))
	}

	// Step 4c: The dnsmasq ConfigMap must exist before the pod that mounts it.
	cmRes, err := r.ensureDnsmasqConfigMap(ctx, vng)
	if err != nil {
		logger.Error(err, "Failed to ensure dnsmasq ConfigMap")
		return ctrl.Result{RequeueAfter: 30 * time.Second}, r.setFailedStatus(ctx, vng, "ConfigMapFailed", fmt.Sprintf("Failed to ensure dnsmasq ConfigMap: %v", err))
	}
	setBindingRejected(vng, cmRes.Rejected)
	vng.Status.DnsmasqState = cmRes.State
	vng.Status.DrainUntil = nil
	if cmRes.DrainUntil != nil {
		vng.Status.DrainUntil = &metav1.Time{Time: *cmRes.DrainUntil}
	}

	// Step 4d: VM names into DNS Services. A failure never stops the gateway.
	publishErr := r.publishDNS(ctx, vng, cmRes.Names)

	// Step 4e: the PodMonitor for the router's metrics. A failure never stops the gateway.
	if err := r.ensurePodMonitor(ctx, vng); err != nil {
		logger.Error(err, "Failed to ensure the router PodMonitor")
	}

	// Step 5: Ensure gateway pod(s), and 5b: bind each uplink to its pod's node.
	var podReady bool
	// The IPsec config comes before the pod: whether a provider gateway
	// VPN names the gateway decides the pod. Not knowing that stops the pass,
	// so a router is never rebuilt on a guess, and so does a Secret of the
	// config's name that the gateway does not control. Any other failure
	// leaves the router on its last config and goes on.
	if _, err := r.ensureIPsecSecret(ctx, vng); stderrors.Is(err, errIPsecUnknown) || stderrors.Is(err, errIPsecConfigNotOurs) {
		logger.Error(err, "Failed to write the IPsec config")
		return ctrl.Result{RequeueAfter: 30 * time.Second}, r.setFailedStatus(ctx, vng, "IPsecConfigFailed", fmt.Sprintf("Failed to write the IPsec config: %v", err))
	} else if err != nil {
		logger.Error(err, "Failed to write the IPsec config; the router keeps its last config")
	}
	// The load balancer config comes before the pod, as the dnsmasq one does:
	// the pod mounts it and the certificates it names. A ConfigMap of its name
	// that the gateway does not control stops the pass, so no router mounts it.
	// Any other failure leaves the router on its last config and goes on: a
	// load balancer problem must not stop the gateway.
	if _, err := r.ensureLBConfig(ctx, vng); stderrors.Is(err, errLBConfigNotOurs) {
		logger.Error(err, "Failed to write the load balancer config")
		return ctrl.Result{RequeueAfter: 30 * time.Second}, r.setFailedStatus(ctx, vng, "LoadBalancerConfigFailed", fmt.Sprintf("Failed to write the load balancer config: %v", err))
	} else if err != nil {
		logger.Error(err, "Failed to read the load balancers; the router keeps its last config")
	}
	if haEnabled(vng) {
		var res ctrl.Result
		var stop bool
		podReady, res, stop = r.reconcileHAMembers(ctx, vng, seen)
		if stop {
			return res, nil
		}
	} else {
		var err error
		podReady, err = r.ensurePod(ctx, vng)
		if err != nil {
			logger.Error(err, "Failed to ensure gateway pod")
			return ctrl.Result{RequeueAfter: 30 * time.Second}, r.setFailedStatus(ctx, vng, "PodFailed", fmt.Sprintf("Failed to ensure gateway pod: %v", err))
		}

		// Step 5b: ROVS mode binds the uplink VLAN via the containers API, and can
		// only do so once the router pod has a node to pin to.
		if err := r.attachUplinkROVS(ctx, vng); err != nil {
			logger.Error(err, "Failed to attach uplink VNI via the containers API")
			if isHalfAttached(err) {
				return ctrl.Result{RequeueAfter: halfAttachedRequeue}, r.setFailedStatus(ctx, vng, "UplinkHalfAttached", err.Error())
			}
			return ctrl.Result{RequeueAfter: 30 * time.Second}, r.setFailedStatus(ctx, vng, "UplinkAttachFailed", fmt.Sprintf("ROVS uplink attach failed: %v", err))
		}
	}

	// Step 6: Update status
	now := metav1.Now()
	vng.Status.PodName = r.activePodName(vng)
	vng.Status.PodReady = podReady
	snap, snapOK := r.readSnapshot(ctx, vng, cmRes.DrainUntil != nil)
	vng.Status.Networks = buildNetworkStatuses(vng, podReady, snap)
	if snapOK {
		// Only a successful read may clear a rejection.
		setDNSConfigRejected(vng, snap)
	}
	// The Ready condition follows the phase: a failure writes Ready=False with its
	// message, and an earlier version never wrote it back, so a recovered gateway
	// went on showing the old error.
	ready := metav1.Condition{Type: "Ready", ObservedGeneration: vng.Generation}
	if podReady {
		vng.Status.Phase = "Ready"
		vng.Status.Message = "Gateway router pod is ready"
		ready.Status, ready.Reason = metav1.ConditionTrue, "GatewayReady"
	} else {
		vng.Status.Phase = "Provisioning"
		vng.Status.Message = "Waiting for the gateway router pod to become ready"
		ready.Status, ready.Reason, ready.Message = metav1.ConditionFalse, "Provisioning", vng.Status.Message
	}
	meta.SetStatusCondition(&vng.Status.Conditions, ready)
	vng.Status.LastSyncTime = &now

	if err := r.Status().Update(ctx, vng); err != nil {
		logger.Error(err, "Failed to update status")
		return ctrl.Result{}, err
	}

	logger.Info("Reconciled VPCNetworkGateway", "phase", vng.Status.Phase, "podReady", podReady)

	after := 5 * time.Minute
	if !podReady {
		after = 10 * time.Second
	}
	if publishErr != nil && after > 30*time.Second {
		after = 30 * time.Second
	}
	// Wake up when a drain ends, so the segment stops serving on time.
	if cmRes.DrainUntil != nil {
		if d := cmRes.DrainUntil.Sub(r.now()) + time.Second; d > 0 && d < after {
			after = d
		}
	}
	return ctrl.Result{RequeueAfter: after}, nil
}

// now returns the reconciler's clock.
func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// attachUplinkROVS binds the uplink VNI to the cluster over the containers API.
// ROVS workers live in IBM's account, so there is no VPC VLAN-attachment
// resource to create — the VLAN rides on this attachment instead. Without it
// the VNI exists with an IP but is bound to no worker, and no traffic reaches
// the gateway.
//
// The attach is pinned to the node running the router pod: a floating
// (cluster-scoped) attach resolves to an arbitrary worker, which may not be the
// one hosting the pod. That is why this runs after the pod is scheduled.
func (r *Reconciler) attachUplinkROVS(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	if err := r.attachVNIROVS(ctx, vng, r.uplinkSlot(vng)); err != nil {
		return err
	}
	return r.attachVNIROVS(ctx, vng, r.routeSlot(vng, memberOf(ctx)))
}

// attachVNIROVS binds the VNI in slot to the router pod's node (see
// attachUplinkROVS). A slot with no VNI is left alone.
func (r *Reconciler) attachVNIROVS(ctx context.Context, vng *v1alpha1.VPCNetworkGateway, s vniSlot) error {
	if r.Mode != rovs.ModeROVS || r.ROVS == nil {
		return nil
	}
	if vng.Spec.Uplink == nil || *s.id == "" {
		return nil
	}
	logger := log.FromContext(ctx)

	// The router pod's node is the attach target, so wait for scheduling.
	pod := &corev1.Pod{}
	if err := r.Get(ctx, client.ObjectKey{Name: memberPodName(vng, memberOf(ctx)), Namespace: vng.Namespace}, pod); err != nil {
		if errors.IsNotFound(err) {
			return nil // pod not created yet — a later reconcile retries
		}
		return fmt.Errorf("get router pod: %w", err)
	}
	nodeName := pod.Spec.NodeName
	if nodeName == "" {
		return nil // not scheduled yet
	}

	// Status is only a cache of where the VNI is attached: a status write can
	// fail after the platform call succeeded. Ask the platform every time.
	current, err := r.currentAttachment(ctx, *s.id)
	if err != nil {
		return err
	}
	if current != nil && current.WorkerID == nodeName {
		*s.attached = true
		*s.workerID = nodeName
		logger.Info(s.kind+" VNI already attached to the router pod's node", "vniID", *s.id, "worker", nodeName)
		return nil
	}
	// The worker status remembers: after a node crash the platform may no longer
	// list the binding although the VPC still holds the VNI's target.
	lastWorker := *s.workerID
	// The VNI is on another worker: drop that binding before making a new one,
	// otherwise it stays bound to a worker that no longer runs the router.
	platformWorker := ""
	if current != nil {
		platformWorker = current.WorkerID
	}
	logger.Info("Attach decision for "+s.kind+" VNI", "vniID", *s.id, "targetNode", nodeName,
		"platformWorker", platformWorker, "recordedWorker", lastWorker)
	if current != nil {
		if err := r.detachFrom(ctx, *s.id, current.WorkerID); err != nil {
			if isHalfAttached(err) {
				return err
			}
			return fmt.Errorf("ROVS DetachVNI from worker %s: %w", current.WorkerID, err)
		}
	}
	*s.attached = false
	*s.workerID = ""
	r.persistAttachmentStatus(ctx, vng)

	rn, err := r.NetworkResolver(ctx, vng.Spec.Uplink.Network, vng.Spec.Uplink.Namespace)
	if err != nil {
		return fmt.Errorf("resolve uplink network %q: %w", vng.Spec.Uplink.Network, err)
	}

	logger.Info("Attaching "+s.kind+" VNI", "vniID", *s.id, "worker", nodeName, "vlan", rn.VLANID)
	att, err := r.ROVS.AttachVNI(ctx, rovs.AttachOptions{
		WorkerID: nodeName,
		VNIID:    *s.id,
		VLANID:   rn.VLANID,
	})
	if err != nil {
		if isPartialDetachError(err) {
			// The VNI still has a target the platform does not list (its worker
			// died). Detach where it was last bound and retry the pass; waiting
			// for a person to run the detach keeps the member down.
			if derr := r.clearStrayBinding(ctx, *s.id, lastWorker, nodeName); derr != nil {
				return derr
			}
			return &halfAttachedError{vniID: *s.id, err: err}
		}
		return fmt.Errorf("ROVS AttachVNI: %w", err)
	}

	*s.attached = true
	*s.workerID = att.WorkerID
	if *s.workerID == "" {
		*s.workerID = nodeName
	}
	r.persistAttachmentStatus(ctx, vng)
	logger.Info("Attached "+s.kind+" VNI via containers API",
		"vniID", *s.id, "worker", *s.workerID, "vlan", rn.VLANID)
	return nil
}

// currentAttachment returns the platform's attachment of vniID, or nil when it
// is attached nowhere. A listing failure is an error: acting on a guess is what
// leaves a VNI stuck half-attached.
func (r *Reconciler) currentAttachment(ctx context.Context, vniID string) (*rovs.NetworkAttachment, error) {
	atts, err := r.ROVS.ListAttachments(ctx, r.ClusterID)
	if err != nil {
		return nil, fmt.Errorf("ROVS ListAttachments: %w", err)
	}
	for i := range atts {
		if atts[i].VNIID == vniID {
			return &atts[i], nil
		}
	}
	return nil, nil
}

// halfAttachedRequeue is how long to wait before retrying a VNI the platform
// reports as half-attached; the platform needs time to settle.
const halfAttachedRequeue = 60 * time.Second

// halfAttachedError marks a VNI the platform still holds in a partial or
// in-use state. It is never treated as detached: the VNI really is bound.
type halfAttachedError struct {
	vniID string
	err   error
}

func (e *halfAttachedError) Error() string {
	return fmt.Sprintf("uplink VNI %s is half-attached or still in use on the platform: %v; retrying every %s",
		e.vniID, e.err, halfAttachedRequeue)
}

func (e *halfAttachedError) Unwrap() error { return e.err }

func isHalfAttached(err error) bool {
	var h *halfAttachedError
	return stderrors.As(err, &h)
}

// isPartialDetachError matches the containers API's answer for a VNI left in a
// partially attached state ("... inconsistent state ... Retry the detach").
func isPartialDetachError(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "partially attached") ||
		strings.Contains(msg, "inconsistent state") ||
		strings.Contains(msg, "retry the detach")
}

// isVNIInUseError matches the VPC API refusing to delete a VNI that is still
// attached.
func isVNIInUseError(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "in use") || strings.Contains(msg, "in_use") ||
		strings.Contains(msg, "attached with a target")
}

// clearStrayBinding detaches vniID from each given worker, for a binding the
// platform does not list. A refusal that says the binding is partial is
// returned so the caller retries; any other answer is ignored, because the
// worker may no longer exist and the real attach or delete reports what is wrong.
func (r *Reconciler) clearStrayBinding(ctx context.Context, vniID string, workers ...string) error {
	seen := map[string]bool{}
	for _, w := range workers {
		if w == "" || seen[w] {
			continue
		}
		seen[w] = true
		if err := r.detachFrom(ctx, vniID, w); err != nil {
			if isHalfAttached(err) {
				return err
			}
			log.FromContext(ctx).Info("Could not clear a stray VNI binding", "vniID", vniID, "worker", w, "error", err.Error())
		}
	}
	return nil
}

// detachFrom removes the VNI's binding on worker (or the cluster-wide binding
// when worker is empty). A platform answer that the VNI is not attached means
// the binding is already gone, which is the goal. A half-attached answer is
// not: it comes back as a halfAttachedError so the caller keeps retrying.
func (r *Reconciler) detachFrom(ctx context.Context, vniID, worker string) error {
	opts := rovs.DetachOptions{VNIID: vniID}
	if worker != "" {
		opts.WorkerID = worker
	} else {
		opts.ClusterID = r.ClusterID
	}
	log.FromContext(ctx).Info("Detaching VNI", "vniID", vniID, "worker", worker, "clusterWide", worker == "")
	err := r.ROVS.DetachVNI(ctx, opts)
	switch {
	case err == nil, isAlreadyDetached(err):
		return nil
	case isPartialDetachError(err):
		return &halfAttachedError{vniID: vniID, err: err}
	default:
		return err
	}
}

// isAlreadyDetached reports whether a detach error means the VNI is not attached.
func isAlreadyDetached(err error) bool { return rovs.IsAlreadyDetached(err) }

// persistAttachmentStatus writes the attachment fields straight after a
// platform change. On a conflict it re-reads the object, puts the attachment
// state back on it and tries once more, so vng also carries a fresh
// resourceVersion for later writes. Any other failure is only logged: the next
// reconcile derives the state from the platform.
func (r *Reconciler) persistAttachmentStatus(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) {
	err := r.updateStatus(ctx, vng)
	// Under high availability the heartbeat also writes status (a promotion, the
	// epoch). Writing our copy on top of the fresh object would put back an
	// active member it just changed, so a conflict is left for the next pass.
	if err != nil && errors.IsConflict(err) && !haEnabled(vng) {
		wanted := vng.Status.DeepCopy()
		if gerr := r.Get(ctx, client.ObjectKeyFromObject(vng), vng); gerr == nil {
			vng.Status = *wanted
			err = r.updateStatus(ctx, vng)
		}
	}
	if err != nil {
		log.FromContext(ctx).Info("Could not persist uplink attachment status; the next reconcile re-derives it", "error", err.Error())
	}
}

// ensurePod creates or validates the gateway pod.
// Returns true if the pod is Running, false otherwise.
func (r *Reconciler) ensurePod(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) (bool, error) {
	logger := log.FromContext(ctx)
	member := memberOf(ctx)
	podName := memberPodName(vng, member)

	if err := validateOneToOne(vng); err != nil {
		return false, err
	}
	r.warnOneToOneOpen(vng)

	existing := &corev1.Pod{}
	getErr := r.Get(ctx, types.NamespacedName{Name: podName, Namespace: vng.Namespace}, existing)
	podExists := getErr == nil
	if getErr != nil && !errors.IsNotFound(getErr) {
		return false, fmt.Errorf("get pod %s: %w", podName, getErr)
	}
	if podExists && !metav1.IsControlledBy(existing, vng) {
		// Never adopt, recreate or delete a pod this gateway does not own: the
		// pod's name is derived from the gateway name, and another object may
		// hold it.
		return false, fmt.Errorf("pod %s/%s exists and is not controlled by this gateway", vng.Namespace, podName)
	}
	if podExists && existing.DeletionTimestamp != nil {
		// Pod is terminating — wait for it to finish
		logger.Info("Gateway pod is terminating, waiting", "pod", podName)
		return false, nil
	}

	// Only the operator may reach a router pod's status port, and the agent of a
	// high availability member (which can take segment addresses away). Keep the
	// policy in place for every gateway, and put back an edited one, before any
	// pod runs. A policy is additive: a namespace editor can add another that
	// opens the port, so for HA gateways the operator also probes each member
	// every heartbeat and re-sends the current role.
	if err := r.ensureRouterNetworkPolicy(ctx, vng.Namespace); err != nil {
		return false, err
	}

	// The pod's uplink attachment binds the VNI's IP/MAC and the init script
	// routes via the uplink subnet — wait for a real primary IP and resolve
	// the uplink CIDR before building anything.
	var uplinkCIDR string
	if vng.Spec.Uplink != nil {
		if vng.Status.UplinkIP == "" || vng.Status.UplinkIP == "0.0.0.0" {
			logger.Info("Waiting for uplink VNI primary IP before creating gateway pod")
			return false, nil
		}
		if len(vng.Spec.Uplink.VPCRoutes) > 0 && !hasRouteVNI(vng) {
			logger.Info("Waiting for route VNI primary IP before creating gateway pod")
			return false, nil
		}
		if len(vng.Spec.Uplink.VPCRoutes) == 0 {
			// No route VNI (any more): its NAD goes.
			if err := r.deleteRouteNAD(ctx, vng); err != nil {
				return false, err
			}
		} else {
			// The pod attaches the route VNI through its own NAD, which copies
			// the uplink's: wait for the uplink NAD to exist.
			nadReady, nerr := r.ensureRouteNAD(ctx, vng)
			if nerr != nil {
				return false, nerr
			}
			if !nadReady {
				logger.Info("Waiting for the uplink NAD before making the route NAD", "uplink", vng.Spec.Uplink.Network)
				if podExists {
					vng.Status.PodIP = existing.Status.PodIP
					return gatewayReady(existing), nil
				}
				return false, nil
			}
		}
		if r.NetworkResolver == nil {
			return false, fmt.Errorf("network resolver not configured")
		}
		rn, rerr := r.NetworkResolver(ctx, vng.Spec.Uplink.Network, vng.Spec.Uplink.Namespace)
		if rerr != nil {
			if podExists {
				// The running pod is unaffected by a (possibly transient)
				// resolver failure — keep reporting its status rather than
				// flipping a healthy gateway to Error; the drift check
				// resumes once the network resolves again.
				logger.Error(rerr, "Failed to resolve uplink network; skipping pod drift check", "pod", podName)
				vng.Status.PodIP = existing.Status.PodIP
				return gatewayReady(existing), nil
			}
			return false, fmt.Errorf("resolve uplink network %q: %w", vng.Spec.Uplink.Network, rerr)
		}
		if rn.CIDR == "" {
			// Without the CIDR the uplink prefix falls back to a guess and
			// the init script has no default route — the gateway would come
			// up Ready with silently broken egress.
			return false, fmt.Errorf("uplink network %q has no CIDR annotation (%s): cannot derive the uplink prefix and default route", vng.Spec.Uplink.Network, annotations.CIDR)
		}
		uplinkCIDR = rn.CIDR
	}

	if podExists {
		// Pod exists — check if it needs recreation
		sa, saErr := r.routerSA(ctx, vng.Namespace)
		if saErr != nil {
			// Only the pull-secret check depends on it; the pod is unaffected.
			logger.Error(saErr, "Failed to read router ServiceAccount; skipping pull-secret check", "pod", podName)
		}
		reason := ""
		switch {
		case missingPullSecret(existing, sa):
			reason = "has no image pull secret"
		case r.podNeedsRecreationFor(existing, vng, uplinkCIDR, member):
			reason = "spec changed"
		}
		if reason != "" {
			// A high availability gateway is rebuilt one member at a time, so the
			// other keeps serving; a single pod has no such choice.
			if r.mayRecreate(ctx, vng, member) {
				logger.Info("Gateway pod needs recreation, recreating", "pod", podName, "why", reason)
				if delErr := r.Delete(ctx, existing); delErr != nil && !errors.IsNotFound(delErr) {
					return false, fmt.Errorf("delete stale pod %s: %w", podName, delErr)
				}
				return false, nil // wait for deletion before creating
			}
			logger.Info("Gateway pod needs recreation, waiting for the other member", "pod", podName, "why", reason)
		}
		// Pod exists and is current — capture IP
		vng.Status.PodIP = existing.Status.PodIP
		return gatewayReady(existing), nil
	}

	// Create pod (its ServiceAccount and SCC binding must exist first)
	if rbacErr := r.ensureRouterRBAC(ctx, vng.Namespace); rbacErr != nil {
		return false, rbacErr
	}
	sa, saErr := r.routerSA(ctx, vng.Namespace)
	if saErr != nil {
		return false, saErr
	}
	if awaitingPullSecret(sa) {
		logger.Info("Waiting for the router ServiceAccount's image pull secret", "serviceAccount", routerServiceAccount)
		return false, nil
	}
	pod := r.buildDesiredMemberPod(vng, uplinkCIDR, member)
	if createErr := r.Create(ctx, pod); createErr != nil {
		if errors.IsAlreadyExists(createErr) {
			return false, nil // race — will reconcile again
		}
		return false, fmt.Errorf("create pod %s: %w", podName, createErr)
	}

	logger.Info("Created gateway pod", "pod", podName)
	return false, nil // not running yet — just created
}

// podNeedsRecreation checks whether the existing pod's spec diverges from
// what would be generated for the current VPCNetworkGateway spec.
// Compares Multus annotations, container image, and the container command —
// the init script embeds the whole in-pod data path (addresses, routes, NAT,
// DHCP), so a pod built by an older operator must be replaced for fixes to
// reach running gateways.
func (r *Reconciler) podNeedsRecreation(existing *corev1.Pod, vng *v1alpha1.VPCNetworkGateway, uplinkCIDR string) bool {
	return r.podNeedsRecreationFor(existing, vng, uplinkCIDR, 0)
}

// podNeedsRecreationFor is podNeedsRecreation for member `member`.
func (r *Reconciler) podNeedsRecreationFor(existing *corev1.Pod, vng *v1alpha1.VPCNetworkGateway, uplinkCIDR string, member int32) bool {
	desired := r.buildDesiredMemberPod(vng, uplinkCIDR, member)

	if existing.Annotations[sccAnnotation] != desired.Annotations[sccAnnotation] {
		return true
	}

	existingMultus := existing.Annotations["k8s.v1.cni.cncf.io/networks"]
	desiredMultus := desired.Annotations["k8s.v1.cni.cncf.io/networks"]
	if existingMultus != desiredMultus {
		return true
	}

	if len(existing.Spec.Containers) != len(desired.Spec.Containers) {
		return true
	}

	if existing.Spec.Containers[0].Image != desired.Spec.Containers[0].Image {
		return true
	}

	// The member agent runs only when GW_AGENT is on, and conntrackd only when
	// GW_STATESYNC is: a gateway that changes either needs a new pod.
	for _, name := range []string{"GW_AGENT", "GW_STATESYNC"} {
		if envVarValue(existing.Spec.Containers[0].Env, name) != envVarValue(desired.Spec.Containers[0].Env, name) {
			return true
		}
	}

	if existing.Spec.ServiceAccountName != desired.Spec.ServiceAccountName {
		return true
	}

	if missingVolume(existing, desired) {
		return true
	}

	// The first provider gateway VPN adds module loading to the init container
	// (and the IPsec Secret, which missingVolume sees); removing the last
	// takes it away.
	if len(existing.Spec.InitContainers) != len(desired.Spec.InitContainers) {
		return true
	}
	for i := range existing.Spec.InitContainers {
		if !slices.Equal(existing.Spec.InitContainers[i].Command, desired.Spec.InitContainers[i].Command) {
			return true
		}
	}

	existingCmd := existing.Spec.Containers[0].Command
	desiredCmd := desired.Spec.Containers[0].Command
	if len(existingCmd) != len(desiredCmd) {
		return true
	}
	for i := range existingCmd {
		if existingCmd[i] != desiredCmd[i] {
			return true
		}
	}

	// spec.pod fields. Compare only what the user actually asked for: the API
	// server defaults tolerations (not-ready/unreachable) and resource fields
	// onto every pod, so comparing whole structs against a freshly built pod
	// never matches and deletes the router on every reconcile.
	if len(existing.Spec.NodeSelector) != len(desired.Spec.NodeSelector) ||
		!equality.Semantic.DeepEqual(existing.Spec.NodeSelector, desired.Spec.NodeSelector) {
		return true
	}
	if p := vng.Spec.Pod; p != nil {
		if p.RuntimeClassName != nil &&
			(existing.Spec.RuntimeClassName == nil || *existing.Spec.RuntimeClassName != *p.RuntimeClassName) {
			return true
		}
		if p.Resources != nil &&
			!equality.Semantic.DeepEqual(existing.Spec.Containers[0].Resources, *p.Resources) {
			return true
		}
		// Subset check: the pod carries server-added tolerations too.
		for _, want := range p.Tolerations {
			found := false
			for _, have := range existing.Spec.Tolerations {
				if equality.Semantic.DeepEqual(have, want) {
					found = true
					break
				}
			}
			if !found {
				return true
			}
		}
	}

	return false
}

// missingVolume reports whether the existing pod lacks a volume, or its mount
// in the router container, that the desired pod has, or has it from a different
// source. Turning on spec.dhcp or lease persistence needs this: dnsmasq is told
// to write its lease file into a volume the running pod may not have. Volumes
// only the existing pod has (the API server's token volume, or a lease volume
// the spec no longer needs while a drain still serves from it) are not a reason.
func missingVolume(existing, desired *corev1.Pod) bool {
	have := map[string]string{}
	for _, v := range existing.Spec.Volumes {
		have[v.Name] = volumeSourceKey(v.VolumeSource)
	}
	for _, v := range desired.Spec.Volumes {
		if src, ok := have[v.Name]; !ok || src != volumeSourceKey(v.VolumeSource) {
			return true
		}
	}
	mounts := map[string]string{}
	for _, m := range existing.Spec.Containers[0].VolumeMounts {
		mounts[m.Name] = m.MountPath
	}
	for _, m := range desired.Spec.Containers[0].VolumeMounts {
		if mounts[m.Name] != m.MountPath {
			return true
		}
	}
	return false
}

// volumeSourceKey names where a volume comes from, ignoring the fields the API
// server defaults (such as a ConfigMap volume's defaultMode).
func volumeSourceKey(s corev1.VolumeSource) string {
	switch {
	case s.EmptyDir != nil:
		return "emptyDir"
	case s.PersistentVolumeClaim != nil:
		return "pvc:" + s.PersistentVolumeClaim.ClaimName
	case s.ConfigMap != nil:
		return "configMap:" + s.ConfigMap.Name
	case s.Secret != nil:
		return "secret:" + s.Secret.SecretName
	case s.Projected != nil:
		var parts []string
		for _, p := range s.Projected.Sources {
			if p.Secret == nil {
				continue
			}
			for _, i := range p.Secret.Items {
				parts = append(parts, p.Secret.Name+"/"+i.Key+"="+i.Path)
			}
		}
		return "projected:" + strings.Join(parts, ",")
	default:
		return "other"
	}
}

// buildNetworkStatuses reports each attached network in status.networks.
//
// Nothing populated this, so every field read from it was the Go zero value:
// the console's gateway detail page renders its per-network badge from
// `connected`, which meant a permanent red "not connected" on healthy
// gateways, and the DHCP pool it displays was always blank.
//
// Connectivity is reported as the router pod's readiness. The router owns every
// segment's address, so a ready pod means the networks are up; there is no
// per-network probe to distinguish them, and claiming one would be worse than
// reporting the thing actually known.
func buildNetworkStatuses(vng *v1alpha1.VPCNetworkGateway, podReady bool, snap map[string]segmentSnapshot) []v1alpha1.RouterNetworkStatus {
	if len(vng.Spec.Networks) == 0 {
		return nil
	}
	ifaces := workloadIfaces(vng)
	statuses := make([]v1alpha1.RouterNetworkStatus, 0, len(vng.Spec.Networks))
	for i, net := range vng.Spec.Networks {
		ns := v1alpha1.RouterNetworkStatus{
			Name:      net.Name,
			Address:   net.Address,
			Connected: podReady,
		}
		if cfg := resolvedVNGDHCPConfig(vng.Spec.DHCP, net); cfg != nil {
			start, end := vngDHCPPoolBounds(cfg, net.Address)
			ns.DHCP = &v1alpha1.DHCPNetworkStatus{
				Enabled:          true,
				PoolStart:        start,
				PoolEnd:          end,
				ReservationCount: int32(len(cfg.Reservations)),
			}
		}
		if seg := segmentConfigFor(vng, net, ifaces[i], nil); seg != nil {
			if s, ok := snap[ifaces[i]]; ok {
				ns.Dnsmasq = &v1alpha1.DnsmasqNetworkStatus{
					Running: s.Running, DNS: seg.DNS != nil, Restarts: s.Restarts, Leases: s.Leases,
				}
			}
		}
		statuses = append(statuses, ns)
	}
	return statuses
}

// ensureLeasePVC creates the PersistentVolumeClaim the router pod mounts for
// DHCP lease persistence, if it does not already exist.
//
// buildPod attaches a volume referencing "<gateway>-dhcp-leases" whenever
// spec.dhcp.leasePersistence is enabled. Nothing created that claim, so the pod
// sat Pending on an unbound volume for as long as the feature was switched on.
//
// The claim is owned by the gateway so it is garbage-collected with it, and it
// is never resized in place — PVC spec is largely immutable, so a changed
// storageSize needs the claim deleting by hand.
func (r *Reconciler) ensureLeasePVC(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	lp := leasePersistence(vng)
	if lp == nil {
		return nil
	}

	name := leaseClaimName(vng, memberOf(ctx))
	var existing corev1.PersistentVolumeClaim
	err := r.Get(ctx, client.ObjectKey{Namespace: vng.Namespace, Name: name}, &existing)
	if err == nil {
		return nil
	}
	if !errors.IsNotFound(err) {
		return fmt.Errorf("checking DHCP lease PVC %s: %w", name, err)
	}

	size := lp.StorageSize
	if size == "" {
		size = "100Mi"
	}
	qty, parseErr := resource.ParseQuantity(size)
	if parseErr != nil {
		return fmt.Errorf("DHCP leasePersistence.storageSize %q: %w", size, parseErr)
	}

	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: vng.Namespace,
			Labels:    map[string]string{"vpc.rovs.ibm.com/managed-by": "networkgateway"},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: qty},
			},
		},
	}
	// Empty StorageClassName means "cluster default", which is a nil pointer —
	// an empty-string pointer instead means "no storage class at all".
	if lp.StorageClassName != "" {
		sc := lp.StorageClassName
		pvc.Spec.StorageClassName = &sc
	}
	if err := controllerutil.SetControllerReference(vng, pvc, r.Scheme); err != nil {
		return fmt.Errorf("setting owner on DHCP lease PVC: %w", err)
	}
	if err := r.Create(ctx, pvc); err != nil && !errors.IsAlreadyExists(err) {
		return fmt.Errorf("creating DHCP lease PVC %s: %w", name, err)
	}
	return nil
}

// leasePersistence returns the gateway's DHCP lease-persistence config when it
// is switched on, else nil.
func leasePersistence(vng *v1alpha1.VPCNetworkGateway) *v1alpha1.DHCPLeasePersistence {
	if vng.Spec.DHCP == nil || vng.Spec.DHCP.LeasePersistence == nil {
		return nil
	}
	if !vng.Spec.DHCP.LeasePersistence.Enabled {
		return nil
	}
	return vng.Spec.DHCP.LeasePersistence
}

// buildDesiredPod builds the router pod for the current spec, running it under
// the managed router ServiceAccount when SCC management is enabled.
func (r *Reconciler) buildDesiredPod(vng *v1alpha1.VPCNetworkGateway, uplinkCIDR string) *corev1.Pod {
	return r.buildDesiredMemberPod(vng, uplinkCIDR, 0)
}

// buildDesiredMemberPod is buildDesiredPod for member `member`.
func (r *Reconciler) buildDesiredMemberPod(vng *v1alpha1.VPCNetworkGateway, uplinkCIDR string, member int32) *corev1.Pod {
	pod := buildMemberPod(vng, r.GatewayImage, r.ClusterID, uplinkCIDR, member, memberRole(vng, member))
	addLBCerts(pod, r.lbCertsOf(vng))
	if r.ipsecOn(vng) {
		addIPsec(pod, vng, uplinkCIDR)
	}
	if r.SCCClusterRole != "" {
		pod.Spec.ServiceAccountName = routerServiceAccount
		// The router needs no API access — don't mount a token.
		automount := false
		pod.Spec.AutomountServiceAccountToken = &automount
		pod.Annotations[sccAnnotation] = routerSCCName
	}
	return pod
}

// ensureRouterRBAC removes the SCC RoleBinding earlier operator versions left
// in the namespace, then creates (if missing) the dedicated, token-less router
// ServiceAccount. The removal runs even with SCC management off: the binding
// is a privilege grant. The ServiceAccount is shared by all gateways in the
// namespace, so it is not torn down with a single gateway.
func (r *Reconciler) ensureRouterRBAC(ctx context.Context, namespace string) error {
	if err := deleteLegacySCCRoleBinding(ctx, r.Client, namespace); err != nil {
		return err
	}
	if r.SCCClusterRole != "" {
		automount := false
		sa := &corev1.ServiceAccount{
			ObjectMeta:                   metav1.ObjectMeta{Name: routerServiceAccount, Namespace: namespace, Labels: map[string]string{"vpc.rovs.ibm.com/managed-by": "networkgateway"}},
			AutomountServiceAccountToken: &automount,
		}
		if err := r.Create(ctx, sa); err != nil && !errors.IsAlreadyExists(err) {
			return fmt.Errorf("create ServiceAccount %s/%s: %w", namespace, routerServiceAccount, err)
		}
	}
	return r.ensureImagePullGrant(ctx, namespace)
}

// imagePullGrantName is the RoleBinding, in the image namespace, that lets the
// router account of a gateway namespace pull the router image.
func imagePullGrantName(gatewayNamespace string) string { return "vng-router-pull-" + gatewayNamespace }

// routerPodAccount is the account the router pods of a namespace run as.
func (r *Reconciler) routerPodAccount() string {
	if r.SCCClusterRole != "" {
		return routerServiceAccount
	}
	return "default"
}

// ensureImagePullGrant lets the router pods of a gateway namespace pull the
// router image from ImagePullNamespace: that account and no other.
func (r *Reconciler) ensureImagePullGrant(ctx context.Context, gatewayNamespace string) error {
	if r.ImagePullNamespace == "" {
		return nil
	}
	rb := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name: imagePullGrantName(gatewayNamespace), Namespace: r.ImagePullNamespace,
			Labels: map[string]string{"vpc.rovs.ibm.com/managed-by": "networkgateway"},
		},
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "system:image-puller"},
		Subjects: []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: r.routerPodAccount(), Namespace: gatewayNamespace}},
	}
	if err := r.Create(ctx, rb); err != nil && !errors.IsAlreadyExists(err) {
		return fmt.Errorf("create RoleBinding %s/%s: %w", rb.Namespace, rb.Name, err)
	}
	return nil
}

// releaseImagePullGrant removes the namespace's image-pull grant once no
// gateway other than vng is left in it.
func (r *Reconciler) releaseImagePullGrant(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	if r.ImagePullNamespace == "" {
		return nil
	}
	var all v1alpha1.VPCNetworkGatewayList
	if err := r.List(ctx, &all, client.InNamespace(vng.Namespace)); err != nil {
		return fmt.Errorf("list gateways in %s: %w", vng.Namespace, err)
	}
	for i := range all.Items {
		if all.Items[i].Name != vng.Name {
			return nil
		}
	}
	rb := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: imagePullGrantName(vng.Namespace), Namespace: r.ImagePullNamespace}}
	if err := r.Delete(ctx, rb); err != nil && !errors.IsNotFound(err) {
		return fmt.Errorf("delete RoleBinding %s/%s: %w", rb.Namespace, rb.Name, err)
	}
	return nil
}

// vpcName builds the name of a VPC resource owned by this gateway from a fixed
// kind segment, the gateway's namespace, and name (see network.VPCName).
func (r *Reconciler) vpcName(vng *v1alpha1.VPCNetworkGateway, kind, name string) string {
	return network.VPCName(r.ClusterID, kind, vng.Namespace, name)
}

// reconcileUplink manages the VPC-facing interface resources: VNI, floating IP,
// and VPC routes. All operations are idempotent via status-field checks.
func (r *Reconciler) reconcileUplink(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	if err := r.reconcileUplinkVNI(ctx, vng); err != nil {
		return err
	}
	return r.reconcileUplinkShared(ctx, vng)
}

// reconcileUplinkVNI creates one member's uplink VNI and binds it to the bare
// metal server (RYO), then does the same for its route VNI when the gateway has
// VPC routes. The flat status fields hold that member's state.
func (r *Reconciler) reconcileUplinkVNI(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	// A VNI lives in one subnet for life. If the spec now points at another
	// network, tear the old one down so Step 2 creates it in the right subnet.
	if err := r.recreateUplinkIfNetworkChanged(ctx, vng); err != nil {
		return err
	}

	// Step 2: Create the uplink VNI if not yet provisioned, and bind it.
	// The uplink carries routed traffic (PAR/FIP addresses arrive un-NAT'd and
	// DNAT'd return traffic must not be rewritten), so infrastructure NAT is
	// disabled. Both fields must be set explicitly: the VPC API defaults them to
	// true when omitted, and it rejects allow_ip_spoofing=true once
	// infrastructure NAT is off.
	err := r.provisionVNI(ctx, vng, r.uplinkSlot(vng), r.memberVNIName(vng, memberOf(ctx)), false, false)
	if vng.Status.UplinkVNIID != "" && vng.Status.UplinkNetwork == "" {
		vng.Status.UplinkNetwork = uplinkNetworkKey(vng.Spec.Uplink)
	}
	if err != nil {
		return err
	}
	return r.reconcileRouteVNI(ctx, vng)
}

// provisionVNI creates the VNI of slot s in the uplink network's subnet if it
// is not yet provisioned (adopting one of the generated name), refreshes its
// address, and in RYO mode binds it to the bare metal server over the uplink
// VLAN. infraNAT and spoof are the VNI's settings.
func (r *Reconciler) provisionVNI(ctx context.Context, vng *v1alpha1.VPCNetworkGateway, s vniSlot, vniName string, infraNAT, spoof bool) error {
	logger := log.FromContext(ctx)
	uplink := vng.Spec.Uplink

	// The VNI must be created in the uplink network's VPC subnet — resolve it
	// from the CUDN/UDN annotations (the VPC API rejects a subnet-less prototype).
	if *s.id == "" {
		if r.NetworkResolver == nil {
			return fmt.Errorf("%s VNI: network resolver not configured", s.kind)
		}
		rn, err := r.NetworkResolver(ctx, uplink.Network, uplink.Namespace)
		if err != nil {
			return fmt.Errorf("resolve uplink network %q: %w", uplink.Network, err)
		}
		if rn.SubnetID == "" {
			return fmt.Errorf("uplink network %q has no VPC subnet (topology %s)", uplink.Network, rn.Topology)
		}
		// Idempotency: a previous reconcile may have created the VNI but lost
		// the status write, and the VPC API rejects a second create of the
		// same name. Adopt it; create only when the lookup succeeded empty.
		vni, err := r.VPC.GetVNIByName(ctx, vniName)
		if err != nil {
			return fmt.Errorf("GetVNIByName(%s): %w", vniName, err)
		}
		if vni != nil {
			if err := vpc.CheckVNIAdoptable(vni, vniName, rn.SubnetID); err != nil {
				return err
			}
			logger.Info("Adopted existing "+s.kind+" VNI", "vniID", vni.ID, "name", vniName)
		} else {
			vni, err = r.VPC.CreateVNI(ctx, vpc.CreateVNIOptions{
				Name:                    vniName,
				SubnetID:                rn.SubnetID,
				SecurityGroupIDs:        uplink.SecurityGroupIDs,
				EnableInfrastructureNat: &infraNAT,
				AllowIPSpoofing:         &spoof,
				ClusterID:               r.ClusterID,
				OwnerKind:               "networkgateway",
				OwnerName:               vng.Name,
				Tenant:                  tenantOf(vng),
			})
			if err != nil {
				return fmt.Errorf("CreateVNI: %w", err)
			}
			logger.Info("Created "+s.kind+" VNI",
				"vniID", vni.ID,
				"mac", vni.MACAddress,
				"ip", vni.PrimaryIP.Address)
		}
		*s.id = vni.ID
		*s.mac = vni.MACAddress
		*s.ip = vni.PrimaryIP.Address
	}

	// The VNI's primary reserved IP can materialise asynchronously — the VPC
	// API may report 0.0.0.0 immediately after create. Refresh until real.
	if *s.id != "" && (*s.ip == "" || *s.ip == "0.0.0.0") {
		vni, err := r.VPC.GetVNI(ctx, *s.id)
		if err != nil {
			return fmt.Errorf("GetVNI %s: %w", *s.id, err)
		}
		*s.ip = vni.PrimaryIP.Address
		*s.mac = vni.MACAddress
	}

	// Step 2b: Bind the VNI to the bare metal server over the uplink
	// VLAN. The VNI floats onto the server's PCI trunk; without this
	// attachment the fabric does not deliver its traffic. RYO mode only — in
	// ROVS mode the VLAN binding is carried by the containers API, never a
	// VPC VLAN attachment resource.
	if r.Mode != rovs.ModeROVS && r.BMServerPicker != nil && !*s.attached && *s.id != "" {
		rn, err := r.NetworkResolver(ctx, uplink.Network, uplink.Namespace)
		if err != nil {
			return fmt.Errorf("resolve uplink network %q: %w", uplink.Network, err)
		}
		bmID, err := r.BMServerPicker(ctx)
		if err != nil {
			return fmt.Errorf("pick BM server for %s attach: %w", s.kind, err)
		}
		attName := s.attachmentName(r.ClusterID, vng.Namespace, vng.Name, rn.VLANID)
		var attachmentID string
		res, err := r.VPC.CreateVLANAttachmentForExistingVNI(ctx, vpc.CreateVLANAttachmentForExistingVNIOptions{
			BMServerID: bmID,
			Name:       attName,
			VLANID:     rn.VLANID,
			VNIID:      *s.id,
		})
		switch {
		case err == nil:
			attachmentID = res.AttachmentID
		case isNameConflict(err):
			// The name is unique to this gateway (cluster + namespace + name
			// + VLAN), so a conflict is normally our own attachment from an
			// earlier interrupted reconcile. Adopt it only after confirming
			// an exact-name match on this server — anything else is a real
			// failure, and claiming attached would silently blackhole egress.
			atts, lerr := r.VPC.ListVLANAttachments(ctx, bmID)
			if lerr != nil {
				return fmt.Errorf("attach %s VNI: name conflict, and listing attachments to adopt failed: %w", s.kind, lerr)
			}
			for _, a := range atts {
				if a.Name == attName {
					attachmentID = a.ID
					break
				}
			}
			if attachmentID == "" {
				return fmt.Errorf("attach %s VNI to BM server: %w", s.kind, err)
			}
			logger.Info("Adopted existing "+s.kind+" VLAN attachment", "name", attName, "attachmentID", attachmentID)
		default:
			return fmt.Errorf("attach %s VNI to BM server: %w", s.kind, err)
		}
		*s.attachmentID = attachmentID
		*s.bmServerID = bmID
		*s.attached = true
		// Persist immediately: a crash before the end-of-reconcile status
		// update must not leave a live VPC attachment invisible to teardown.
		if uerr := r.updateStatus(ctx, vng); uerr != nil {
			return fmt.Errorf("persist %s attachment identity: %w", s.kind, uerr)
		}
		logger.Info("Attached "+s.kind+" VNI to bare metal server",
			"bmServerID", bmID, "vlan", rn.VLANID, "attachmentID", attachmentID)
	}

	return nil
}

// reconcileUplinkShared manages what the gateway has once, whichever member is
// active: the floating IP, the public address range and the VPC routes. The flat
// status fields hold the active member's state.
func (r *Reconciler) reconcileUplinkShared(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	logger := log.FromContext(ctx)
	uplink := vng.Spec.Uplink

	// Turning a feature off in the spec must release what it created, or the
	// floating IP and address range keep billing until the gateway is deleted.
	if uplink.FloatingIP == nil || !uplink.FloatingIP.Enabled {
		if err := r.releaseFloatingIP(ctx, vng); err != nil {
			return err
		}
	}
	if uplink.PublicAddressRange == nil || !uplink.PublicAddressRange.Enabled {
		if err := r.releasePAR(ctx, vng); err != nil {
			return err
		}
	}

	// A held gateway keeps its public addresses but routes nothing to itself.
	if vng.Status.SiteHold != "" {
		return r.holdUplink(ctx, vng)
	}

	// The remaining uplink resources route traffic to the VNI's primary IP —
	// creating them against the 0.0.0.0 placeholder would bake in a wrong
	// next hop that route idempotency (keyed on destination) never corrects.
	if vng.Status.UplinkIP == "" || vng.Status.UplinkIP == "0.0.0.0" {
		logger.Info("Uplink VNI primary IP not yet materialised; deferring floating IP, PAR, and route creation")
		return nil
	}

	// Step 3: Floating IP
	if uplink.FloatingIP != nil && uplink.FloatingIP.Enabled {
		if err := r.ensureFloatingIP(ctx, vng); err != nil {
			return fmt.Errorf("ensureFloatingIP: %w", err)
		}
		if err := r.bindFloatingIP(ctx, vng); err != nil {
			return err
		}
	}

	// Step 3b: Public Address Range
	if uplink.PublicAddressRange != nil && uplink.PublicAddressRange.Enabled {
		if err := r.ensurePAR(ctx, vng); err != nil {
			return fmt.Errorf("ensurePAR: %w", err)
		}
		if err := r.ensureIngressRoute(ctx, vng); err != nil {
			return fmt.Errorf("ensurePAR: %w", err)
		}
	}

	// Step 4: VPC routes
	if len(uplink.VPCRoutes) > 0 && vpcRouteNextHop(vng) == "" {
		// The routes deliver to the route VNI; its address is not known yet.
		logger.Info("Route VNI address not yet materialised; deferring VPC route creation")
		return nil
	}
	var routeIDs []string
	if len(uplink.VPCRoutes) > 0 {
		var err error
		routeIDs, err = r.ensureVPCRoutes(ctx, vng, uplink.VPCRoutes)
		if err != nil {
			return fmt.Errorf("ensureVPCRoutes: %w", err)
		}
	}
	if err := r.releaseStaleRoutes(ctx, vng, routeIDs); err != nil {
		return err
	}
	vng.Status.VPCRouteIDs = routeIDs

	return nil
}

// ownsRoute reports whether rt is a route this gateway created: it carries the
// name the gateway gives the route for its destination. A route the gateway only
// adopted (it was there already, under another name) is not its to delete.
func (r *Reconciler) ownsRoute(vng *v1alpha1.VPCNetworkGateway, rt vpc.Route) bool {
	return rt.Name == r.vpcName(vng, "ng-route", vng.Name+"/"+rt.Destination)
}

// releaseStaleRoutes deletes the routes the status records that the spec no
// longer names (keep holds the IDs it does), so removing a route from
// spec.uplink.vpcRoutes removes it from the VPC. Only routes this gateway
// created are deleted.
func (r *Reconciler) releaseStaleRoutes(ctx context.Context, vng *v1alpha1.VPCNetworkGateway, keep []string) error {
	kept := make(map[string]bool, len(keep))
	for _, id := range keep {
		kept[id] = true
	}
	var stale []string
	for _, id := range vng.Status.VPCRouteIDs {
		if !kept[id] {
			stale = append(stale, id)
		}
	}
	if len(stale) == 0 {
		return nil
	}
	logger := log.FromContext(ctx)
	rtID, err := r.getDefaultRoutingTableID(ctx)
	if err != nil {
		return fmt.Errorf("getDefaultRoutingTableID: %w", err)
	}
	existing, err := r.VPC.ListRoutes(ctx, r.VPCID, rtID)
	if err != nil {
		return fmt.Errorf("ListRoutes: %w", err)
	}
	byID := make(map[string]vpc.Route, len(existing))
	for _, rt := range existing {
		byID[rt.ID] = rt
	}
	for _, id := range stale {
		rt, ok := byID[id]
		if !ok {
			continue // already gone
		}
		if !r.ownsRoute(vng, rt) {
			logger.Info("Keeping route this gateway did not create", "routeID", id, "name", rt.Name)
			continue
		}
		logger.Info("Deleting VPC route the spec no longer names", "routeID", id, "destination", rt.Destination)
		if err := r.VPC.DeleteRoute(ctx, r.VPCID, rtID, id); err != nil && !isVPCNotFound(err) {
			return fmt.Errorf("DeleteRoute(%s): %w", id, err)
		}
	}
	return nil
}

// ensureFloatingIP creates a floating IP bound to the uplink VNI if one is not
// already tracked in status.
func (r *Reconciler) ensureFloatingIP(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	logger := log.FromContext(ctx)

	if vng.Status.FloatingIPID != "" {
		// Already managed; check it still exists (best-effort, non-blocking).
		return nil
	}

	fipSpec := vng.Spec.Uplink.FloatingIP
	if fipSpec.ID != "" {
		// Adopt an existing FIP by binding it to the uplink VNI — but never
		// take one that already serves another target. checkReferences has
		// already required it to be in this zone and tagged for this cluster.
		current, err := r.VPC.GetFloatingIP(ctx, fipSpec.ID)
		if err != nil {
			return fmt.Errorf("GetFloatingIP(%s): %w", fipSpec.ID, err)
		}
		if current.Target != "" && current.Target != vng.Status.UplinkVNIID {
			return fmt.Errorf("floating IP %s is already bound to %s and cannot be adopted", fipSpec.ID, current.Target)
		}
		fip := current
		if current.Target == "" && vng.Status.SiteHold == "" {
			fip, err = r.VPC.UpdateFloatingIP(ctx, fipSpec.ID, vpc.UpdateFloatingIPOptions{
				TargetID: vng.Status.UplinkVNIID,
			})
			if err != nil {
				return fmt.Errorf("UpdateFloatingIP(%s): %w", fipSpec.ID, err)
			}
		}
		vng.Status.FloatingIPID = fip.ID
		vng.Status.FloatingIP = fip.Address
		vng.Status.FloatingIPAdopted = true
		vng.Status.FloatingIPHeld = fip.Target == ""
		logger.Info("Adopted external floating IP", "fipID", fip.ID, "address", fip.Address)
		return nil
	}

	fipName := r.vpcName(vng, "ng-fip", vng.Name)

	// Idempotency: a previous reconcile may have created the FIP but lost the
	// status write, and the VPC API rejects a second create of the same name.
	existing, err := vpc.FindFloatingIPByName(ctx, r.VPC, fipName, vng.Status.UplinkVNIID)
	if err != nil {
		return fmt.Errorf("look up floating IP %s: %w", fipName, err)
	}
	if existing != nil {
		vng.Status.FloatingIPID = existing.ID
		vng.Status.FloatingIP = existing.Address
		// Created unbound by a hold pass whose status write was lost: keep
		// the held mark so bindFloatingIP binds it when the site goes Active.
		vng.Status.FloatingIPHeld = existing.Target == ""
		logger.Info("Adopted existing floating IP", "fipID", existing.ID, "address", existing.Address)
		return nil
	}

	target := vng.Status.UplinkVNIID
	if vng.Status.SiteHold != "" {
		target = "" // held: the floating IP exists, unbound, in the zone
	}
	fip, err := r.VPC.CreateFloatingIP(ctx, vpc.CreateFloatingIPOptions{
		Name:      fipName,
		Zone:      r.Zone,
		VNIID:     target,
		ClusterID: r.ClusterID,
		OwnerKind: "networkgateway",
		OwnerName: vng.Name,
		Tenant:    tenantOf(vng),
	})
	if err != nil {
		return fmt.Errorf("CreateFloatingIP(%s): %w", fipName, err)
	}
	vng.Status.FloatingIPID = fip.ID
	vng.Status.FloatingIP = fip.Address
	vng.Status.FloatingIPHeld = target == ""
	logger.Info("Created floating IP", "fipID", fip.ID, "address", fip.Address)
	return nil
}

// ensureVPCRoutes creates any routes from spec that do not already exist, using
// ListRoutes for idempotency.
func (r *Reconciler) ensureVPCRoutes(ctx context.Context, vng *v1alpha1.VPCNetworkGateway, desired []v1alpha1.VPCRouteSpec) ([]string, error) {
	rtID, err := r.getDefaultRoutingTableID(ctx)
	if err != nil {
		return nil, fmt.Errorf("getDefaultRoutingTableID: %w", err)
	}

	existing, err := r.VPC.ListRoutes(ctx, r.VPCID, rtID)
	if err != nil {
		return nil, fmt.Errorf("ListRoutes: %w", err)
	}

	existingByDest := make(map[string]string, len(existing))
	for _, rt := range existing {
		existingByDest[rt.Destination] = rt.ID
	}

	var routeIDs []string
	for _, spec := range desired {
		dest := spec.Destination
		if id, ok := existingByDest[dest]; ok {
			routeIDs = append(routeIDs, id)
			continue
		}

		routeName := r.vpcName(vng, "ng-route", vng.Name+"/"+dest)
		route, err := r.VPC.CreateRoute(ctx, r.VPCID, rtID, vpc.CreateRouteOptions{
			Name:        routeName,
			Destination: dest,
			Action:      "deliver",
			NextHopIP:   vpcRouteNextHop(vng),
			Zone:        r.Zone,
			ClusterID:   r.ClusterID,
			OwnerKind:   "networkgateway",
			OwnerName:   vng.Name,
		})
		if err != nil {
			return nil, fmt.Errorf("CreateRoute(%s): %w", dest, err)
		}
		routeIDs = append(routeIDs, route.ID)
	}

	return routeIDs, nil
}

// ensurePAR creates the Public Address Range, ingress routing table, and ingress
// route pointing the PAR CIDR to the gateway's uplink VNI IP. All steps are
// idempotent via status-field checks.
func (r *Reconciler) ensurePAR(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	logger := log.FromContext(ctx)
	par := vng.Spec.Uplink.PublicAddressRange

	// Step A: Ensure PAR exists
	if vng.Status.PublicAddressRangeID == "" {
		if par.ID != "" {
			// Adopt externally-managed PAR. checkReferences has already
			// required it to be in this VPC and zone and tagged for this cluster.
			existing, err := r.VPC.GetPublicAddressRange(ctx, par.ID)
			if err != nil {
				return fmt.Errorf("GetPublicAddressRange(%s): %w", par.ID, err)
			}
			vng.Status.PublicAddressRangeID = existing.ID
			vng.Status.PublicAddressRangeCIDR = existing.CIDR
			vng.Status.PublicAddressRangeAdopted = true
			logger.Info("Adopted external PAR", "parID", existing.ID, "cidr", existing.CIDR)
		} else {
			// Create new PAR (with idempotency: check for existing by name first)
			prefixLen := par.PrefixLength
			if prefixLen == 0 {
				prefixLen = 32
			}
			parName := r.vpcName(vng, "ng-par", vng.Name)

			// Idempotency: look for an existing PAR with the same name
			// A failed lookup must stop here: creating anyway would hit the
			// name conflict, or duplicate a PAR whose status write was lost.
			existingPARs, err := r.VPC.ListPublicAddressRanges(ctx, r.VPCID)
			if err != nil {
				return fmt.Errorf("ListPublicAddressRanges: %w", err)
			}
			for i := range existingPARs {
				if existingPARs[i].Name == parName {
					vng.Status.PublicAddressRangeID = existingPARs[i].ID
					vng.Status.PublicAddressRangeCIDR = existingPARs[i].CIDR
					logger.Info("Found existing PAR by name", "parID", existingPARs[i].ID, "cidr", existingPARs[i].CIDR)
					break
				}
			}

			if vng.Status.PublicAddressRangeID == "" {
				created, err := r.VPC.CreatePublicAddressRange(ctx, vpc.CreatePublicAddressRangeOptions{
					Name:         parName,
					VPCID:        r.VPCID,
					Zone:         r.Zone,
					PrefixLength: prefixLen,
					ClusterID:    r.ClusterID,
					OwnerKind:    "networkgateway",
					OwnerName:    vng.Name,
					Tenant:       tenantOf(vng),
				})
				if err != nil {
					return fmt.Errorf("CreatePublicAddressRange: %w", err)
				}
				vng.Status.PublicAddressRangeID = created.ID
				vng.Status.PublicAddressRangeCIDR = created.CIDR
				logger.Info("Created PAR", "parID", created.ID, "cidr", created.CIDR)
			}
		}
	}

	// Step B: Ensure ingress routing table
	if vng.Status.IngressRoutingTableID == "" {
		rtName := r.vpcName(vng, "ng-ingress", vng.Name)

		// Idempotency: adopt a table left by a create whose status write was lost.
		tables, err := r.VPC.ListRoutingTables(ctx, r.VPCID)
		if err != nil {
			return fmt.Errorf("ListRoutingTables(ingress): %w", err)
		}
		for i := range tables {
			if tables[i].Name == rtName {
				if !tables[i].RouteInternetIngress {
					return &vpc.NameConflictError{Name: rtName, Reason: "it is not an ingress routing table"}
				}
				vng.Status.IngressRoutingTableID = tables[i].ID
				logger.Info("Adopted existing ingress routing table", "rtID", tables[i].ID)
				break
			}
		}

		if vng.Status.IngressRoutingTableID == "" {
			rt, err := r.VPC.CreateRoutingTable(ctx, r.VPCID, vpc.CreateRoutingTableOptions{
				Name:                 rtName,
				RouteInternetIngress: true,
				ClusterID:            r.ClusterID,
				OwnerKind:            "networkgateway",
				OwnerName:            vng.Name,
				Tenant:               tenantOf(vng),
			})
			if err != nil {
				return fmt.Errorf("CreateRoutingTable(ingress): %w", err)
			}
			vng.Status.IngressRoutingTableID = rt.ID
			logger.Info("Created ingress routing table", "rtID", rt.ID)
		}
	}

	return nil
}

// ensureIngressRoute creates the ingress route (PAR CIDR → gateway VNI IP).
// A gateway held by its site has none.
func (r *Reconciler) ensureIngressRoute(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	logger := log.FromContext(ctx)
	if vng.Status.IngressRoutingTableID != "" && vng.Status.PublicAddressRangeCIDR != "" {
		// Only create the route once — we track creation by checking if we already wrote it.
		// Since we don't have a separate IngressRouteID status field in the lite operator,
		// we use a simple guard: route creation is attempted only when both PAR CIDR and
		// ingress routing table are freshly created (i.e. the routing table was just set above).
		// To avoid re-creating on each reconcile, we list existing routes first.
		existingRoutes, err := r.VPC.ListRoutes(ctx, r.VPCID, vng.Status.IngressRoutingTableID)
		if err != nil {
			return fmt.Errorf("ListRoutes(ingress): %w", err)
		}
		routeExists := false
		for _, rt := range existingRoutes {
			if rt.Destination == vng.Status.PublicAddressRangeCIDR {
				routeExists = true
				break
			}
		}
		if !routeExists {
			routeName := r.vpcName(vng, "ng-par-ingress", vng.Name)
			_, err := r.VPC.CreateRoute(ctx, r.VPCID, vng.Status.IngressRoutingTableID, vpc.CreateRouteOptions{
				Name:        routeName,
				Destination: vng.Status.PublicAddressRangeCIDR,
				Action:      "deliver",
				NextHopIP:   activeUplink(vng),
				Zone:        r.Zone,
				ClusterID:   r.ClusterID,
				OwnerKind:   "networkgateway",
				OwnerName:   vng.Name,
			})
			if err != nil {
				return fmt.Errorf("CreateRoute(ingress, %s): %w", vng.Status.PublicAddressRangeCIDR, err)
			}
			logger.Info("Created ingress route",
				"dest", vng.Status.PublicAddressRangeCIDR,
				"nextHop", activeUplink(vng))
		}
	}

	return nil
}

// getDefaultRoutingTableID finds the default routing table for the VPC.
func (r *Reconciler) getDefaultRoutingTableID(ctx context.Context) (string, error) {
	tables, err := r.VPC.ListRoutingTables(ctx, r.VPCID)
	if err != nil {
		return "", fmt.Errorf("ListRoutingTables: %w", err)
	}
	for _, t := range tables {
		if t.IsDefault {
			return t.ID, nil
		}
	}
	return "", fmt.Errorf("no default routing table found for VPC %s", r.VPCID)
}

// releaseFloatingIP gives back the floating IP tracked in status, after
// checking from the resource itself what it is. One carrying the name this
// operator generates is ours and is deleted. Anything else (adopted from
// spec.uplink.floatingIP.id, or a stale id) is only unbound, and only while it
// is still bound to our VNI; if it serves another target it is left alone. A
// 404 counts as done, so a retry after a lost status write is safe.
func (r *Reconciler) releaseFloatingIP(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	id := vng.Status.FloatingIPID
	if id == "" {
		return nil
	}
	logger := log.FromContext(ctx)
	fip, err := r.VPC.GetFloatingIP(ctx, id)
	switch {
	case err != nil && !isVPCNotFound(err):
		return fmt.Errorf("GetFloatingIP(%s): %w", id, err)
	case err != nil:
		logger.Info("Floating IP already gone", "fipID", id)
	case !vng.Status.FloatingIPAdopted && fip.Name == r.vpcName(vng, "ng-fip", vng.Name):
		logger.Info("Deleting floating IP", "fipID", id)
		if err := r.VPC.DeleteFloatingIP(ctx, id); err != nil && !isVPCNotFound(err) {
			return fmt.Errorf("DeleteFloatingIP(%s): %w", id, err)
		}
	case vng.Status.UplinkVNIID != "" && fip.Target == vng.Status.UplinkVNIID:
		logger.Info("Unbinding floating IP this gateway does not own", "fipID", id)
		if _, err := r.VPC.UpdateFloatingIP(ctx, id, vpc.UpdateFloatingIPOptions{}); err != nil && !isVPCNotFound(err) {
			return fmt.Errorf("UpdateFloatingIP(%s) unbind: %w", id, err)
		}
	default:
		logger.Info("Leaving floating IP that is not bound to this gateway", "fipID", id, "target", fip.Target)
	}
	vng.Status.FloatingIPID = ""
	vng.Status.FloatingIP = ""
	vng.Status.FloatingIPAdopted = false
	return nil
}

// releasePAR deletes the ingress routing table and the public address range
// tracked in status. An adopted range is only forgotten, never deleted.
func (r *Reconciler) releasePAR(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	logger := log.FromContext(ctx)
	if id := vng.Status.IngressRoutingTableID; id != "" {
		logger.Info("Deleting ingress routing table", "rtID", id)
		if err := r.VPC.DeleteRoutingTable(ctx, r.VPCID, id); err != nil && !isVPCNotFound(err) {
			return fmt.Errorf("DeleteRoutingTable(%s): %w", id, err)
		}
		vng.Status.IngressRoutingTableID = ""
	}
	if id := vng.Status.PublicAddressRangeID; id != "" {
		adopted := vng.Status.PublicAddressRangeAdopted ||
			(vng.Spec.Uplink != nil && vng.Spec.Uplink.PublicAddressRange != nil && vng.Spec.Uplink.PublicAddressRange.ID != "")
		if adopted {
			logger.Info("Leaving externally managed PAR in place", "parID", id)
		} else {
			logger.Info("Deleting PAR", "parID", id)
			if err := r.VPC.DeletePublicAddressRange(ctx, id); err != nil && !isVPCNotFound(err) {
				return fmt.Errorf("DeletePublicAddressRange(%s): %w", id, err)
			}
		}
		vng.Status.PublicAddressRangeID = ""
		vng.Status.PublicAddressRangeCIDR = ""
		vng.Status.PublicAddressRangeAdopted = false
	}
	return nil
}

// deleteOwnedRoutes deletes the routes in status that carry this gateway's
// generated name. ensureVPCRoutes can adopt a route by destination alone, so a
// recorded ID may belong to someone else; those are forgotten, not deleted.
func (r *Reconciler) deleteOwnedRoutes(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	if len(vng.Status.VPCRouteIDs) == 0 {
		return nil
	}
	logger := log.FromContext(ctx)
	rtID, err := r.getDefaultRoutingTableID(ctx)
	if err != nil {
		return fmt.Errorf("getDefaultRoutingTableID: %w", err)
	}
	existing, err := r.VPC.ListRoutes(ctx, r.VPCID, rtID)
	if err != nil {
		return fmt.Errorf("ListRoutes: %w", err)
	}
	byID := make(map[string]vpc.Route, len(existing))
	for _, rt := range existing {
		byID[rt.ID] = rt
	}
	for _, id := range vng.Status.VPCRouteIDs {
		rt, ok := byID[id]
		if !ok {
			continue // already gone
		}
		if !r.ownsRoute(vng, rt) {
			logger.Info("Keeping route this gateway did not create", "routeID", id, "name", rt.Name)
			continue
		}
		logger.Info("Deleting VPC route", "routeID", id)
		if err := r.VPC.DeleteRoute(ctx, r.VPCID, rtID, id); err != nil && !isVPCNotFound(err) {
			return fmt.Errorf("DeleteRoute(%s): %w", id, err)
		}
	}
	vng.Status.VPCRouteIDs = nil
	return nil
}

// uplinkNetworkKey identifies the uplink network a VNI is created for.
func uplinkNetworkKey(u *v1alpha1.UplinkSpec) string {
	return u.Network + "/" + u.Namespace
}

// recreateUplinkIfNetworkChanged replaces the uplink VNI when spec.uplink now
// names a different network than the one recorded in status, or when the VNI
// no longer exists. It never acts on what the network resolver returns, so a
// transient or rewritten annotation cannot tear down a working uplink. The
// floating IP, routes and ingress table point at the old VNI, so they are
// released first and rebuilt against the new one.
func (r *Reconciler) recreateUplinkIfNetworkChanged(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	if vng.Status.UplinkVNIID == "" {
		return nil
	}
	logger := log.FromContext(ctx)
	want := uplinkNetworkKey(vng.Spec.Uplink)
	recorded := vng.Status.UplinkNetwork
	if recorded == "" {
		// Written before the network was recorded: take the spec as baseline.
		vng.Status.UplinkNetwork = want
		recorded = want
	}
	if recorded != want {
		if haEnabled(vng) {
			// Both members, the floating IP and the routes would have to move
			// together; that is not built. Fail closed rather than half-do it.
			return fmt.Errorf("the uplink network of a high availability gateway cannot be changed in place (recorded %s, spec %s); remove spec.highAvailability first", recorded, want)
		}
		logger.Info("Uplink network changed in spec; recreating uplink VNI", "vniID", vng.Status.UplinkVNIID, "from", recorded, "to", want)
	} else {
		_, err := r.VPC.GetVNI(ctx, vng.Status.UplinkVNIID)
		if err == nil || !isVPCNotFound(err) {
			return nil
		}
		logger.Info("Uplink VNI no longer exists in the VPC; recreating it", "vniID", vng.Status.UplinkVNIID)
	}

	// The floating IP, routes and ingress table point at the active member. A
	// standby that lost its VNI recreates only its own.
	if !haEnabled(vng) || memberOf(ctx) == vng.Status.HighAvailability.ActiveMember {
		if err := r.releaseFloatingIP(ctx, vng); err != nil {
			return err
		}
		if err := r.deleteOwnedRoutes(ctx, vng); err != nil {
			return err
		}
		if id := vng.Status.IngressRoutingTableID; id != "" {
			if err := r.VPC.DeleteRoutingTable(ctx, r.VPCID, id); err != nil && !isVPCNotFound(err) {
				return fmt.Errorf("DeleteRoutingTable(%s): %w", id, err)
			}
			vng.Status.IngressRoutingTableID = ""
		}
	}
	if recorded != want {
		// The route VNI lives in the old subnet too; it is rebuilt there next.
		if err := r.deleteLoadedRouteVNI(ctx, vng); err != nil {
			return err
		}
	}
	if err := r.detachUplink(ctx, vng); err != nil {
		return err
	}
	if err := r.VPC.DeleteVNI(ctx, vng.Status.UplinkVNIID); err != nil && !isVPCNotFound(err) {
		return fmt.Errorf("DeleteVNI(%s): %w", vng.Status.UplinkVNIID, err)
	}
	vng.Status.UplinkVNIID = ""
	vng.Status.UplinkNetwork = ""
	vng.Status.UplinkMAC = ""
	vng.Status.UplinkIP = ""
	vng.Status.UplinkAttached = false
	vng.Status.UplinkAttachmentID = ""
	vng.Status.UplinkBMServerID = ""
	vng.Status.UplinkWorkerID = ""
	if err := r.updateStatus(ctx, vng); err != nil {
		return fmt.Errorf("persist released uplink: %w", err)
	}
	return nil
}

// reconcileDelete cleans up VPC resources owned by this VPCNetworkGateway, then
// removes the finalizer so the object can be garbage-collected.
//
// Deletion order:
//  1. Delete floating IP (if tracked in status)
//  2. Delete VPC routes (if tracked in status) — requires looking up the default routing table
//  3. Delete uplink VNI (if tracked in status)
//  4. Remove finalizer
//
// Each delete call treats a "not found" response as success so that the
// reconciler is safe to retry if it was interrupted between steps.
func (r *Reconciler) reconcileDelete(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	logger.Info("Reconciling VPCNetworkGateway deletion", "name", vng.Name)

	// Step 0: Take the VM names out of DNS Services. Only records this gateway
	// made are removed. Without a client the records stay: say so and go on.
	if p := vng.Status.PublishedDNS; p != nil && r.DNSPublisher != nil {
		if _, err := syncVMNames(ctx, r.DNSPublisher, p.InstanceID, p.ZoneID, dnsOwnerTag(r.ClusterID, vng), nil); err != nil {
			logger.Error(err, "Failed to remove VM names from DNS Services")
			return ctrl.Result{}, err
		}
	}

	// Step 1: Release the floating IP (an adopted one is unbound, not deleted)
	if err := r.releaseFloatingIP(ctx, vng); err != nil {
		logger.Error(err, "Failed to release floating IP")
		return ctrl.Result{}, err
	}

	// Step 2: Delete the VPC routes this gateway created
	if err := r.deleteOwnedRoutes(ctx, vng); err != nil {
		logger.Error(err, "Failed to delete VPC routes")
		return ctrl.Result{}, err
	}

	// Step 3a/3b: Delete the ingress routing table and PAR (an adopted PAR stays)
	if err := r.releasePAR(ctx, vng); err != nil {
		logger.Error(err, "Failed to release public address range")
		return ctrl.Result{}, err
	}

	// Step 3-HA: a high availability gateway has two uplink VNIs; delete each by
	// its recorded ID (the standby first). The finalizer waits for both.
	if err := r.deleteMemberUplinks(ctx, vng); err != nil {
		logger.Error(err, "Failed to delete a member's uplink")
		if isHalfAttached(err) {
			return r.holdFinalizer(ctx, vng, err)
		}
		return ctrl.Result{}, err
	}

	// Step 3-route: Delete the route VNI (detach first, as for the uplink).
	if err := r.deleteLoadedRouteVNI(ctx, vng); err != nil {
		logger.Error(err, "Failed to delete the route VNI")
		if isHalfAttached(err) {
			return r.holdFinalizer(ctx, vng, err)
		}
		return ctrl.Result{}, err
	}

	// Step 3: Delete uplink VNI (detaching its BM VLAN attachment first — the
	// attachment holds the VNI in use, so a failed detach must block the VNI
	// delete rather than letting it fail "in use" forever).
	if vng.Status.UplinkVNIID != "" {
		lastWorker := vng.Status.UplinkWorkerID // detachUplink clears it
		if err := r.detachUplink(ctx, vng); err != nil {
			logger.Error(err, "Failed to detach uplink VLAN attachment")
			if isHalfAttached(err) {
				return r.holdFinalizer(ctx, vng, err)
			}
			return ctrl.Result{}, err
		}
		logger.Info("Deleting uplink VNI", "vniID", vng.Status.UplinkVNIID)
		if err := r.VPC.DeleteVNI(ctx, vng.Status.UplinkVNIID); err != nil && !isVPCNotFound(err) {
			logger.Error(err, "Failed to delete uplink VNI", "vniID", vng.Status.UplinkVNIID)
			if isVNIInUseError(err) {
				// The platform did not list an attachment, yet the VPC says the
				// VNI is held. Detach where status last had it, keep the finalizer
				// and say so, rather than loop silently.
				if derr := r.clearStrayBinding(ctx, vng.Status.UplinkVNIID, lastWorker); derr != nil {
					return r.holdFinalizer(ctx, vng, derr)
				}
				return r.holdFinalizer(ctx, vng, &halfAttachedError{vniID: vng.Status.UplinkVNIID, err: err})
			}
			return ctrl.Result{}, fmt.Errorf("DeleteVNI(%s): %w", vng.Status.UplinkVNIID, err)
		}
	}

	// Step 3-nad: The route NAD goes with the gateway. It may sit in another
	// namespace, where an owner reference cannot reach, so it is deleted here.
	if err := r.deleteRouteNAD(ctx, vng); err != nil {
		logger.Error(err, "Failed to delete the route NAD")
		return ctrl.Result{}, err
	}

	// Step 3-pull: The namespace's image-pull grant goes with its last gateway.
	if err := r.releaseImagePullGrant(ctx, vng); err != nil {
		logger.Error(err, "Failed to remove the image-pull grant")
		return ctrl.Result{}, err
	}

	// Step 4: Remove finalizer
	if err := finalizers.EnsureRemoved(ctx, r.Client, vng, finalizers.NetworkGatewayCleanup); err != nil {
		logger.Error(err, "Failed to remove finalizer")
		return ctrl.Result{}, err
	}

	r.forgetGateway(vng)
	logger.Info("VPCNetworkGateway deletion complete", "name", vng.Name)
	return ctrl.Result{}, nil
}

// holdFinalizer records why deletion is stuck on the gateway's status and
// retries after a fixed delay; the finalizer stays.
func (r *Reconciler) holdFinalizer(ctx context.Context, vng *v1alpha1.VPCNetworkGateway, cause error) (ctrl.Result, error) {
	vng.Status.Phase = "Error"
	vng.Status.Message = cause.Error()
	if err := r.Status().Update(ctx, vng); err != nil {
		log.FromContext(ctx).Info("Could not record why deletion is waiting", "error", err.Error())
	}
	return ctrl.Result{RequeueAfter: halfAttachedRequeue}, nil
}

// detachUplink deletes the BM VLAN attachment holding the uplink VNI. The
// recorded attachment identity is authoritative — it targets the exact
// attachment on the exact server it was created on, regardless of how the
// cluster's node set has changed since. When the identity is missing (status
// written by an operator predating the identity fields, or a crash between
// attach and persist), it falls back to scanning the picked server for this
// gateway's deterministic attachment names — exact forms only, never an open
// prefix that could match another gateway. RYO mode only.
func (r *Reconciler) detachUplink(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) error {
	return r.detachVNI(ctx, vng, r.uplinkSlot(vng))
}

// detachVNI is detachUplink for the VNI in slot s.
func (r *Reconciler) detachVNI(ctx context.Context, vng *v1alpha1.VPCNetworkGateway, s vniSlot) error {
	if r.Mode == rovs.ModeROVS {
		// ROVS has no VPC VLAN-attachment resource; the binding lives on the
		// containers-API attachment, which must be removed before the VNI is
		// deleted or the attachment is left dangling.
		if r.ROVS == nil || *s.id == "" {
			return nil
		}
		// Detach wherever the platform says the VNI is, not where status
		// remembers it: status can be stale after a failed write.
		current, err := r.currentAttachment(ctx, *s.id)
		if err != nil {
			return err
		}
		if current != nil {
			if err := r.detachFrom(ctx, *s.id, current.WorkerID); err != nil {
				if isHalfAttached(err) {
					return err
				}
				return fmt.Errorf("ROVS DetachVNI from worker %s: %w", current.WorkerID, err)
			}
		}
		*s.attached = false
		*s.workerID = ""
		r.persistAttachmentStatus(ctx, vng)
		return nil
	}
	logger := log.FromContext(ctx)

	if *s.attachmentID != "" && *s.bmServerID != "" {
		logger.Info("Deleting "+s.kind+" VLAN attachment",
			"attachmentID", *s.attachmentID, "bmServerID", *s.bmServerID)
		if err := r.VPC.DeleteVLANAttachment(ctx, *s.bmServerID, *s.attachmentID); err != nil && !isVPCNotFound(err) {
			return fmt.Errorf("DeleteVLANAttachment(%s): %w", *s.attachmentID, err)
		}
		return nil
	}

	if r.BMServerPicker == nil {
		return nil
	}
	bmID, err := r.BMServerPicker(ctx)
	if err != nil {
		return fmt.Errorf("pick BM server for %s teardown: %w", s.kind, err)
	}
	atts, err := r.VPC.ListVLANAttachments(ctx, bmID)
	if err != nil {
		return fmt.Errorf("list VLAN attachments for %s teardown: %w", s.kind, err)
	}
	for _, a := range atts {
		if !s.ownsAttachment(a.Name) {
			continue
		}
		logger.Info("Deleting "+s.kind+" VLAN attachment (name scan)", "name", a.Name)
		if derr := r.VPC.DeleteVLANAttachment(ctx, bmID, a.ID); derr != nil && !isVPCNotFound(derr) {
			return fmt.Errorf("DeleteVLANAttachment(%s): %w", a.Name, derr)
		}
	}
	return nil
}

// uplinkAttachmentName returns the deterministic VLAN attachment name for a
// gateway's uplink. Cluster ID and namespace disambiguate same-named gateways
// so a name conflict can safely be treated as our own earlier attachment.
func uplinkAttachmentName(clusterID, namespace, name string, vlanID int64) string {
	return network.TruncateVPCName(fmt.Sprintf("vng-%s-%s-%s-vlan%d", clusterID, namespace, name, vlanID))
}

// matchesUplinkAttachmentName reports whether attName is one of this gateway's
// deterministic attachment name forms: the current
// "vng-<cluster>-<ns>-<name>-vlan<id>" or the legacy "vng-<name>-vlan<id>".
// The VLAN suffix must be all digits — an open prefix match would also delete
// attachments of gateways whose name merely starts with this gateway's name.
func matchesUplinkAttachmentName(attName, clusterID, namespace, name string) bool {
	for _, prefix := range []string{
		fmt.Sprintf("vng-%s-%s-%s-vlan", clusterID, namespace, name),
		fmt.Sprintf("vng-%s-vlan", name), // legacy pre-identity form
	} {
		rest, ok := strings.CutPrefix(attName, prefix)
		if ok && rest != "" && isAllDigits(rest) {
			return true
		}
	}
	return false
}

func isAllDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// isNameConflict reports whether err is the VPC API's vocabulary for an
// attachment name that already exists (same vocabulary as the vvm bind path).
func isNameConflict(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "already") || strings.Contains(msg, "multiple network interfaces with name")
}

// setFailedStatus writes the Error phase and a Ready=False condition carrying
// reason. The status-update error is returned so the controller retries.
func (r *Reconciler) setFailedStatus(ctx context.Context, vng *v1alpha1.VPCNetworkGateway, reason, message string) error {
	return r.setRefusedStatus(ctx, vng, "Error", reason, message)
}

// setRefusedStatus is setFailedStatus with a phase other than Error: a gateway
// waiting for quota is Pending.
func (r *Reconciler) setRefusedStatus(ctx context.Context, vng *v1alpha1.VPCNetworkGateway, phase, reason, message string) error {
	vng.Status.Phase = phase
	vng.Status.Message = message
	meta.SetStatusCondition(&vng.Status.Conditions, metav1.Condition{
		Type:               "Ready",
		Status:             metav1.ConditionFalse,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: vng.Generation,
	})
	if err := r.Status().Update(ctx, vng); err != nil {
		log.FromContext(ctx).Error(err, "Failed to update status after failure")
		return err
	}
	return nil
}

// isVPCNotFound reports whether err indicates the VPC resource is gone.
func isVPCNotFound(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not found") || strings.Contains(msg, "not_found") || strings.Contains(msg, "404")
}

// SetupWithManager registers the reconciler with the controller manager.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.Recorder = mgr.GetEventRecorderFor("vpcnetworkgateway-controller")
	vmi, vmiOnly := vmiWatch()
	// Watch the router pod: without this a deleted or evicted pod is only
	// noticed on the periodic requeue, leaving the gateway down for minutes.
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.VPCNetworkGateway{}).
		Owns(&corev1.Pod{}).
		// Namespace editors can edit the ConfigMap; a change is put back at once.
		Owns(&corev1.ConfigMap{}).
		// A VM that just got an address is bound at once, not at the next requeue.
		Watches(&v1alpha1.VPCVirtualMachine{}, handler.EnqueueRequestsFromMapFunc(r.gatewaysForVM)).
		Watches(&v1alpha1.VPCVirtualMachine{}, handler.EnqueueRequestsFromMapFunc(r.gatewaysOfLBsIn)).
		Watches(&v1alpha1.VPCLoadBalancer{}, handler.EnqueueRequestsFromMapFunc(r.gatewaysForLB)).
		Watches(vmi, handler.EnqueueRequestsFromMapFunc(r.gatewaysOfLBsIn), vmiOnly).
		Watches(&v1alpha1.Tenant{}, handler.EnqueueRequestsFromMapFunc(r.gatewaysOfTenant)).
		Watches(&v1alpha1.VPCSite{}, handler.EnqueueRequestsFromMapFunc(r.sitesToGateways), builder.WithPredicates(siteHoldPredicate)).
		// The policy that guards the member agent is put back when it is edited or deleted.
		Watches(&networkingv1.NetworkPolicy{}, handler.EnqueueRequestsFromMapFunc(r.gatewaysOfRouterPolicy)).
		// A provider gateway VPN changes the gateway's IPsec config. A new key
		// is picked up by the periodic pass: the operator may get Secrets but
		// not list or watch them.
		Watches(&v1alpha1.VPCSiteVPN{}, handler.EnqueueRequestsFromMapFunc(r.gatewayOfVPN), builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Complete(r)
}

// tenantRetry is how long a gateway waits when a quota or account limit refuses
// it. A change to any Tenant wakes it sooner.
const tenantRetry = 5 * time.Minute

// tenantOf is the tenant the gateway was admitted under, or "" for the platform.
func tenantOf(vng *v1alpha1.VPCNetworkGateway) string {
	if vng.Status.Tenant == nil {
		return ""
	}
	return vng.Status.Tenant.Tenant
}

// admitTenant asks the tenant that owns the gateway's namespace whether the
// gateway may hold what it wants. The bool is true when the caller must stop.
func (r *Reconciler) admitTenant(ctx context.Context, vng *v1alpha1.VPCNetworkGateway) (ctrl.Result, bool, error) {
	if r.Tenants == nil {
		return ctrl.Result{}, false, nil
	}
	want, uses := tenant.WantGateway(vng)
	held := tenant.HeldGateway(vng)
	holds := held != nil
	grant, err := r.Tenants.Admit(ctx, tenant.Request{
		Object: vng, Current: vng.Status.Tenant, Want: want, Uses: uses, Held: held,
	})
	if refusal, ok := tenant.AsRefusal(err); ok {
		if grant != nil {
			vng.Status.Tenant = grant // what it already holds still counts
		}
		if r.Recorder != nil {
			r.Recorder.Eventf(vng, "Warning", refusal.Reason, "%s", refusal.Message)
		}
		if refusal.Waits() {
			return ctrl.Result{RequeueAfter: tenantRetry}, true, r.setRefusedStatus(ctx, vng, "Pending", refusal.Reason, refusal.Message)
		}
		msg := refusal.Message
		if holds {
			msg = "no longer allowed: " + msg
		}
		return ctrl.Result{}, true, r.setFailedStatus(ctx, vng, refusal.Reason, msg)
	}
	if err != nil {
		return ctrl.Result{}, true, err
	}
	if grant != nil && (vng.Status.Tenant == nil || *vng.Status.Tenant != *grant) {
		vng.Status.Tenant = grant
		if err := r.Status().Update(ctx, vng); err != nil {
			return ctrl.Result{}, true, err
		}
	}
	return ctrl.Result{}, false, nil
}

// gatewaysOfTenant wakes every gateway in the namespaces a Tenant lists.
func (r *Reconciler) gatewaysOfTenant(ctx context.Context, obj client.Object) []reconcile.Request {
	t, ok := obj.(*v1alpha1.Tenant)
	if !ok {
		return nil
	}
	var out []reconcile.Request
	for _, ns := range t.Spec.Namespaces {
		var list v1alpha1.VPCNetworkGatewayList
		if err := r.List(ctx, &list, client.InNamespace(ns)); err != nil {
			continue
		}
		for _, g := range list.Items {
			out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: g.Namespace, Name: g.Name}})
		}
	}
	return out
}

// setBindingRejected sets the BindingRejected condition to True when a VM's
// binding was refused, naming each VM, and clears it when none was.
func setBindingRejected(vng *v1alpha1.VPCNetworkGateway, rejected []bindingRejection) {
	if len(rejected) == 0 {
		meta.RemoveStatusCondition(&vng.Status.Conditions, "BindingRejected")
		return
	}
	meta.SetStatusCondition(&vng.Status.Conditions, metav1.Condition{
		Type:               "BindingRejected",
		Status:             metav1.ConditionTrue,
		Reason:             "BindingRejected",
		Message:            bindingRejectionMessage(rejected),
		ObservedGeneration: vng.Generation,
	})
}

// envVarValue is the value of the named variable, or "" when it is not set.
func envVarValue(env []corev1.EnvVar, name string) string {
	for _, e := range env {
		if e.Name == name {
			return e.Value
		}
	}
	return ""
}
