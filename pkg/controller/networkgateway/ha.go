package networkgateway

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	operatormetrics "github.com/IBM/rovs-vpc-cni-lite/pkg/metrics"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// MemberClient talks to the agent (router/bin/gw-agent) in a member pod. The
// operator is the only caller and the only decider of who is active.
type MemberClient interface {
	// Health answers nil when the member's gw-health --ready passes.
	Health(ctx context.Context, podIP string) error
	// SetRole orders the member to be "active" or "standby" at an epoch. It
	// reports false when the member refused (it has seen a higher epoch).
	SetRole(ctx context.Context, podIP, role string, epoch int64) (accepted bool, err error)
	// Role is the role and epoch the member last accepted.
	Role(ctx context.Context, podIP string) (role string, epoch int64, err error)
	// SetPeer tells a member the other member's pod address, for connection state sync.
	SetPeer(ctx context.Context, podIP, peerIP string) error
	// Leases reads a member's DHCP lease file for one segment (found false if it has none).
	Leases(ctx context.Context, podIP, iface string) (data string, found bool, err error)
	// PutLeases replaces a standby's DHCP lease file for one segment.
	PutLeases(ctx context.Context, podIP, iface, data string) error
}

// PeerWitness is optionally implemented by a MemberClient. The standby is the
// witness: before a silent active is replaced, the operator asks the standby's
// agent whether it, too, cannot get a status reply from the active. A MemberClient that
// does not implement it leaves failover as it was.
type PeerWitness interface {
	// PeerHealth asks the agent at askIP whether it can read the status of the member at peerIP now.
	PeerHealth(ctx context.Context, askIP, peerIP string) (reachable bool, err error)
}

const (
	defaultHeartbeat = time.Second
	defaultMisses    = 3
	degradedType     = "Degraded"
)

func heartbeatOf(gw *v1alpha1.VPCNetworkGateway) time.Duration {
	if hv := gw.Spec.HighAvailability; hv != nil && hv.Timing != nil && hv.Timing.HeartbeatInterval.Duration > 0 {
		return hv.Timing.HeartbeatInterval.Duration
	}
	return defaultHeartbeat
}

func thresholdOf(gw *v1alpha1.VPCNetworkGateway) int32 {
	if hv := gw.Spec.HighAvailability; hv != nil && hv.Timing != nil && hv.Timing.FailureThreshold > 0 {
		return hv.Timing.FailureThreshold
	}
	return defaultMisses
}

// haProbe is the operator's memory of one member's missed probes. It is not
// kept in status: a restarted operator starts counting again, which can only
// delay a failover by a few heartbeats, never cause a wrong one.
type haProbe struct {
	misses    int32
	firstMiss time.Time
	uid       types.UID // the pod these counts belong to; a new pod starts again
	everOK    bool      // this pod has answered a probe
}

// failoverFlapWindow is the least time between two failovers caused by failed
// probes (not by a lost pod or node).
const failoverFlapWindow = 5 * time.Minute

// startupGrace is how long a new pod that has not answered yet may take to
// start (image pull, interface attach, agent start). Its misses are not
// failures: the first live run failed a new gateway over within 2 s because
// the preferred member was still booting.
const startupGrace = 3 * time.Minute

func (r *Reconciler) probeKey(gw *v1alpha1.VPCNetworkGateway, i int32) string {
	return fmt.Sprintf("%s/%s#%d", gw.Namespace, gw.Name, i)
}

// recordProbe notes one probe result and returns the member's run of misses.
// A miss from a pod that is young and has never answered is not counted.
func (r *Reconciler) recordProbe(gw *v1alpha1.VPCNetworkGateway, i int32, ok bool, pod *corev1.Pod) haProbe {
	r.haMu.Lock()
	defer r.haMu.Unlock()
	if r.haProbes == nil {
		r.haProbes = map[string]*haProbe{}
	}
	key := r.probeKey(gw, i)
	p := r.haProbes[key]
	if p == nil {
		p = &haProbe{}
		r.haProbes[key] = p
	}
	if p.uid != pod.UID {
		*p = haProbe{uid: pod.UID}
	}
	if ok {
		*p = haProbe{uid: pod.UID, everOK: true}
		return *p
	}
	if !p.everOK && podReady(pod) {
		// The kubelet saw the pod pass its readiness probe, so it has started:
		// an operator that just took the lease has not seen it answer, but its
		// misses are real. Without this a dead active went unnoticed until its
		// node turned NotReady.
		p.everOK = true
	}
	if !p.everOK && pod.Name != "" && r.now().Sub(pod.CreationTimestamp.Time) < startupGrace {
		return haProbe{}
	}
	if p.misses == 0 {
		p.firstMiss = r.now()
	}
	p.misses++
	return *p
}

// podReady says whether the kubelet reports the pod's Ready condition as true.
func podReady(pod *corev1.Pod) bool {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// forgetProbes clears the miss counters of a gateway (after a role change).
func (r *Reconciler) forgetProbes(gw *v1alpha1.VPCNetworkGateway) {
	r.haMu.Lock()
	defer r.haMu.Unlock()
	for i := int32(0); i < 2; i++ {
		delete(r.haProbes, r.probeKey(gw, i))
	}
}

// forgetGateway drops everything the operator remembers of a gateway's pair:
// miss counters, the peer and lease notes, and the standby gauge series. It runs
// when HA is turned off or the gateway is gone.
func (r *Reconciler) forgetGateway(gw *v1alpha1.VPCNetworkGateway) {
	r.forgetProbes(gw)
	key := gw.Namespace + "/" + gw.Name
	r.haMu.Lock()
	for k := range r.haPeers {
		if strings.HasPrefix(k, key+"@") {
			delete(r.haPeers, k)
		}
	}
	delete(r.haLeases, key)
	delete(r.haVetoes, key)
	r.haMu.Unlock()
	operatormetrics.HAStandbyReady.DeleteLabelValues(gw.Namespace, gw.Name)
}

// memberObservation is what the operator saw of one member this heartbeat.
type memberObservation struct {
	ok     bool   // the probe passed
	tried  bool   // a probe was sent
	gone   bool   // pod deleted, failed, or its node is not Ready
	reason string // PodGone or NodeLost, when gone
	ip     string // the controlled pod's address; everything is sent here, never to a copy in status
	misses haProbe
	// silent is set when the probe failed in transport (timeout, refused, no
	// route): the member did not answer at all. A member that answered with a
	// fault is different: its agent is alive.
	silent bool
}

// observe looks at member i: its pod and node first (fast signals), then a probe.
func (r *Reconciler) observe(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, i int32) memberObservation {
	var o memberObservation
	pod := &corev1.Pod{}
	err := r.Get(ctx, types.NamespacedName{Namespace: gw.Namespace, Name: memberPodName(gw, i)}, pod)
	switch {
	case apierrors.IsNotFound(err):
		o.gone, o.reason = true, "PodGone"
	case err != nil:
		// Cannot read the pod: not a verdict on the member.
	case !metav1.IsControlledBy(pod, gw):
		// The name is held by something else. Its address is not ours to
		// contact and the member it should have been is, as far as we can
		// tell, gone.
		o.gone, o.reason = true, "PodGone"
		pod = &corev1.Pod{}
	case pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded:
		o.gone, o.reason = true, "PodGone"
	case pod.Spec.NodeName != "" && r.nodeNotReady(ctx, pod.Spec.NodeName):
		o.gone, o.reason = true, "NodeLost"
	}
	// Only the address of a pod this gateway controls is ever contacted.
	ip := pod.Status.PodIP
	if ip != "" && !o.gone {
		gw.Status.HighAvailability.Members[i].PodIP = ip
	}
	if pod.Spec.NodeName != "" && !o.gone {
		gw.Status.HighAvailability.Members[i].NodeName = pod.Spec.NodeName
	}
	o.ip = ip
	logger := log.FromContext(ctx).WithValues("gateway", gw.Namespace+"/"+gw.Name, "member", i, "node", pod.Spec.NodeName)
	if o.gone {
		logger.Info("Member lost", "reason", o.reason)
	}
	if o.gone || ip == "" || r.MemberClient == nil {
		o.misses = r.recordProbe(gw, i, false, pod)
		return o
	}
	o.tried = true
	herr := r.MemberClient.Health(ctx, ip)
	o.ok = herr == nil
	o.silent = isTransportFailure(herr)
	o.misses = r.recordProbe(gw, i, o.ok, pod)
	if !o.ok && o.misses.misses == 1 {
		logger.Info("First failed probe of a member", "podIP", ip, "error", herr.Error(), "threshold", thresholdOf(gw))
	}
	return o
}

// isTransportFailure says whether a probe failed before any answer came back.
// The HTTP client wraps every such failure in a *url.Error.
func isTransportFailure(err error) bool {
	var ue *url.Error
	return errors.As(err, &ue)
}

func (r *Reconciler) nodeNotReady(ctx context.Context, name string) bool {
	node := &corev1.Node{}
	if err := r.Get(ctx, types.NamespacedName{Name: name}, node); err != nil {
		return false
	}
	for _, c := range node.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status != corev1.ConditionTrue
		}
	}
	return false
}

// reconcileHA is one heartbeat of the failure detector and the promoter.
// With DetectOnly set it only detects and promotes; the leader-only upkeep
// (sync policy, labels, standby repair, state sync, planned switches, failback)
// and every steady-state status write are left out.
func (r *Reconciler) reconcileHA(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) (ctrl.Result, error) {
	return r.reconcileHAAs(ctx, gw, r.DetectOnly, true)
}

// reconcileHAAs is reconcileHA with the mode chosen by the caller. A backup
// replica (not the leader) passes detectOnly true, and mayAct true only while the
// leader's Lease is stale: until then it probes and counts but never decides.
func (r *Reconciler) reconcileHAAs(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, detectOnly, mayAct bool) (ctrl.Result, error) {
	ha := gw.Status.HighAvailability
	if !haEnabled(gw) || ha == nil || len(ha.Members) != 2 {
		return ctrl.Result{}, nil
	}
	hb := heartbeatOf(gw)

	var beforeDecision func(oa, os memberObservation) (ctrl.Result, bool)
	if !detectOnly {
		beforeDecision = func(oa, os memberObservation) (ctrl.Result, bool) {
			// Every beat, healthy or not: the members' addresses change when a pod is
			// replaced, and an old address must stop being allowed at once.
			if err := r.ensureSyncPolicy(ctx, gw); err != nil {
				log.FromContext(ctx).Info("Could not keep the state sync policy", "error", err.Error())
			}

			// Neither member answers although both pods look alive: the operator is
			// probably the one cut off. Moving addresses now would cause the outage it
			// is meant to prevent.
			if oa.tried && os.tried && !oa.ok && !os.ok {
				setHADegraded(gw, "operator cannot reach gateway members")
				_ = r.updateStatus(ctx, gw)
				return ctrl.Result{RequeueAfter: hb}, true
			}
			return ctrl.Result{}, false
		}
	}
	oa, os, res, done, err := r.detectAndPromote(ctx, gw, mayAct, beforeDecision)
	if done || detectOnly {
		return res, err
	}

	a := ha.ActiveMember
	s := 1 - a
	standbyUp := os.ok && !os.gone

	// A planned switch asked for through the annotation (the console button).
	if _, asked := gw.Annotations[switchoverAnnotation]; asked {
		return r.switchover(ctx, gw, standbyUp)
	}

	// Failback Auto: the preferred member, healthy for five minutes while the
	// other is active, takes the role back — once.
	if r.failbackDue(gw, os.ok && !os.gone) {
		return r.beginRoleChange(ctx, gw, "Failback", time.Time{}, true)
	}

	// Steady state: record what was seen, and put right a member whose role no
	// longer matches (an edited policy, a restarted pod).
	ha.Members[a].Ready, ha.Members[s].Ready = oa.ok, os.ok
	r.noteStandby(gw, os.ok)
	ha.StandbyReady = os.ok
	ha.Members[a].Role = "Active"
	ha.Members[s].Role = "Standby"
	if os.misses.misses >= thresholdOf(gw) {
		ha.Members[s].Role = "Down"
		r.recreateStandby(ctx, gw, s, os)
	}
	r.rebuildLostStandby(ctx, gw, s)
	clearHADegraded(gw)
	r.enforceRoles(ctx, gw, oa, os)
	r.labelRoles(ctx, gw)
	r.syncMembers(ctx, gw, oa, os)
	mirrorActive(gw)
	_ = r.updateStatus(ctx, gw)
	return ctrl.Result{RequeueAfter: hb}, nil
}

// detectAndPromote resumes a pending failover, or probes both members and, when
// the active one is down and the standby is up, starts the role change. done
// says the beat is finished and res is its answer. beforeDecision, when set, runs
// after the probes and before the decision; it may end the beat. mayAct false
// is a backup replica while the leader is alive: it probes, so its miss counters
// stay warm, but it neither resumes a failover nor promotes.
func (r *Reconciler) detectAndPromote(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, mayAct bool,
	beforeDecision func(oa, os memberObservation) (ctrl.Result, bool)) (oa, os memberObservation, res ctrl.Result, done bool, err error) {
	ha := gw.Status.HighAvailability
	hb := heartbeatOf(gw)
	if ha.FailoverStage != "" {
		if !mayAct {
			return oa, os, ctrl.Result{RequeueAfter: hb}, true, nil
		}
		res, err = r.finishFailover(ctx, gw)
		return oa, os, res, true, err
	}

	a := ha.ActiveMember
	s := 1 - a
	oa, os = r.observe(ctx, gw, a), r.observe(ctx, gw, s)
	if !oa.ok || !os.ok {
		log.FromContext(ctx).Info("Heartbeat found a member not answering", "gateway", gw.Namespace+"/"+gw.Name,
			"active", a, "activeTried", oa.tried, "activeGone", oa.gone, "misses", oa.misses.misses,
			"standbyOK", os.ok, "standbyTried", os.tried, "standbyGone", os.gone, "standbyMisses", os.misses.misses, "threshold", thresholdOf(gw))
	}

	if !mayAct {
		return oa, os, ctrl.Result{RequeueAfter: hb}, true, nil
	}
	if beforeDecision != nil {
		if res, stop := beforeDecision(oa, os); stop {
			return oa, os, res, true, nil
		}
	}

	activeDown := oa.gone || oa.misses.misses >= thresholdOf(gw)
	standbyUp := os.ok && !os.gone
	if activeDown && standbyUp {
		reason := "ProbeFailed"
		if oa.gone {
			reason = oa.reason
		}
		// A readiness fault the standby does not share (a DNS or DHCP service that
		// cannot bind) would move the role back and forth, each time moving the
		// floating IP and the routes. Probe failures are spaced by a window; a lost
		// pod or node is a hard failure and is never held back. A member that does
		// not answer at all (a reset worker) is the same: the window is only for a
		// member whose agent still answers with a fault. Before this a planned
		// switch minutes before a worker loss delayed the promotion until the node
		// was marked lost (issue #140).
		if !oa.gone && !oa.silent && ha.LastFailoverTime != nil && r.now().Sub(ha.LastFailoverTime.Time) < failoverFlapWindow {
			log.FromContext(ctx).Info("Promotion held back by the flap window", "gateway", gw.Namespace+"/"+gw.Name,
				"lastFailoverTime", ha.LastFailoverTime.Time.Format(time.RFC3339), "misses", oa.misses.misses)
			setHADegraded(gw, "active member fails its probe, but the role changed less than 5 minutes ago; not changing it again")
			_ = r.updateStatus(ctx, gw)
			return oa, os, ctrl.Result{RequeueAfter: hb}, true, nil
		}
		// One replica with a partial network fault can see an active that the
		// members can still use. A pod or node that is gone is certain, and so is
		// an agent that answered with a fault; only a silent active (no answer at
		// all) might be a fault of this replica's own network, so only then is the
		// standby asked. If it cannot be asked, or has vetoed five beats in a row,
		// the witness is skipped: it must never block a failover.
		if !oa.gone && oa.silent && r.witnessVetoes(ctx, gw, oa, os) {
			return oa, os, ctrl.Result{RequeueAfter: hb}, true, nil
		}
		// Another replica may have promoted since this one's cached view was taken.
		// Read the gateway uncached; if the roles moved, this beat is stale.
		if !r.rolesUnchanged(ctx, gw) {
			return oa, os, ctrl.Result{RequeueAfter: hb}, true, nil
		}
		r.resetVetoes(gw)
		res, err = r.beginRoleChange(ctx, gw, reason, oa.misses.firstMiss, false)
		return oa, os, res, true, err
	}
	if oa.ok {
		r.resetVetoes(gw)
	}
	return oa, os, ctrl.Result{RequeueAfter: hb}, false, nil
}

// witnessVetoes asks the standby whether it still reaches the active. It is true
// only when the standby answered that it does.
func (r *Reconciler) witnessVetoes(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, oa, os memberObservation) bool {
	w, ok := r.MemberClient.(PeerWitness)
	if !ok || oa.ip == "" || os.ip == "" {
		return false
	}
	reachable, err := w.PeerHealth(ctx, os.ip, oa.ip)
	logger := log.FromContext(ctx).WithValues("gateway", gw.Namespace+"/"+gw.Name)
	if err != nil {
		logger.Info("Witness could not be asked; promoting on this replica's view alone", "standby", os.ip, "error", err.Error())
		return false
	}
	if reachable {
		if r.countVeto(gw) > maxWitnessVetoes {
			logger.Info("Witness veto limit reached, promoting", "active", oa.ip, "standby", os.ip, "limit", maxWitnessVetoes)
			return false
		}
		logger.Info("Witness vetoed promotion: the standby still reaches the active", "active", oa.ip, "standby", os.ip, "misses", oa.misses.misses)
	}
	return reachable
}

// maxWitnessVetoes is how many beats in a row the standby may veto a promotion.
// An agent can hang yet still accept connections, so a veto must run out.
const maxWitnessVetoes = 5

// countVeto notes one more consecutive vetoing beat for a gateway and returns the run.
func (r *Reconciler) countVeto(gw *v1alpha1.VPCNetworkGateway) int {
	r.haMu.Lock()
	defer r.haMu.Unlock()
	if r.haVetoes == nil {
		r.haVetoes = map[string]int{}
	}
	key := gw.Namespace + "/" + gw.Name
	r.haVetoes[key]++
	return r.haVetoes[key]
}

// resetVetoes ends the run of vetoes: the active is healthy, or a promotion began.
func (r *Reconciler) resetVetoes(gw *v1alpha1.VPCNetworkGateway) {
	r.haMu.Lock()
	defer r.haMu.Unlock()
	delete(r.haVetoes, gw.Namespace+"/"+gw.Name)
}

// roleLabel is the pod label that names a member's role, for people and the
// topology page. The pod gets it when it is made; it is put right after a switch.
const roleLabel = "vpc.rovs.ibm.com/ha-role"

// labelRoles makes each controlled member pod's role label match the role it has.
func (r *Reconciler) labelRoles(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) {
	ha := gw.Status.HighAvailability
	for i := int32(0); i < 2; i++ {
		want := "standby"
		if i == ha.ActiveMember {
			want = "active"
		}
		pod := &corev1.Pod{}
		if err := r.Get(ctx, types.NamespacedName{Namespace: gw.Namespace, Name: memberPodName(gw, i)}, pod); err != nil ||
			!metav1.IsControlledBy(pod, gw) || pod.Labels[roleLabel] == want {
			continue
		}
		patch := client.MergeFrom(pod.DeepCopy())
		if pod.Labels == nil {
			pod.Labels = map[string]string{}
		}
		pod.Labels[roleLabel] = want
		if err := r.Patch(ctx, pod, patch); err != nil {
			log.FromContext(ctx).Info("Could not update the role label", "pod", pod.Name, "error", err.Error())
		}
	}
}

// recreateStandby deletes the pod of a standby that is alive but keeps failing
// its probe, so the member loop makes a new one. A pod that is gone is already
// being replaced; the active is never touched here.
func (r *Reconciler) recreateStandby(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, s int32, o memberObservation) {
	if o.gone || !o.tried {
		return
	}
	pod := &corev1.Pod{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: gw.Namespace, Name: memberPodName(gw, s)}, pod); err != nil || !metav1.IsControlledBy(pod, gw) {
		return
	}
	uid := pod.UID
	if err := r.Delete(ctx, pod, client.Preconditions{UID: &uid}); err != nil && !apierrors.IsNotFound(err) {
		log.FromContext(ctx).Info("Could not delete the failing standby pod", "pod", pod.Name, "error", err.Error())
		return
	}
	log.FromContext(ctx).Info("Standby fails its probe; recreating it", "pod", pod.Name)
}

// rebuildLostStandby force-deletes a standby pod that is bound to a node that is
// not Ready, so the member loop builds a new one that the scheduler places on a
// healthy node. Without it the replacement is often scheduled to the dead node,
// or the old pod holds the member name, and the member stays pending until the
// node returns (issue #538). It is only ever called for the standby: the active
// is covered by failover first, and after the role moves the old active is the
// standby. A failed delete is logged and the beat goes on.
func (r *Reconciler) rebuildLostStandby(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, s int32) {
	pod := &corev1.Pod{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: gw.Namespace, Name: memberPodName(gw, s)}, pod); err != nil || !metav1.IsControlledBy(pod, gw) {
		return
	}
	if pod.Spec.NodeName == "" || !r.nodeNotReady(ctx, pod.Spec.NodeName) {
		return
	}
	log.FromContext(ctx).Info("Standby is on a lost node; deleting its pod so it is rebuilt elsewhere", "pod", pod.Name, "node", pod.Spec.NodeName)
	uid := pod.UID
	if err := r.Delete(ctx, pod, client.GracePeriodSeconds(0), client.Preconditions{UID: &uid}); err != nil && !apierrors.IsNotFound(err) {
		log.FromContext(ctx).Info("Could not force-delete the standby pod on a lost node", "pod", pod.Name, "error", err.Error())
	}
}

// switchoverAnnotation asks for a planned switch to the standby. The BFF sets it
// (the console's "Switch active" button); the operator clears it once taken.
const switchoverAnnotation = "vpc.rovs.ibm.com/switchover"

// rollingUpdateRequest is the value the operator itself puts on the switchover
// annotation when the active member's pod must be recreated: the role moves to
// the rebuilt standby first. The failover reason is then "Update", not "Manual".
const rollingUpdateRequest = "rolling-update"

// failbackAfter is how long the preferred member must stay healthy before
// Failback Auto moves the role back to it.
const failbackAfter = 5 * time.Minute

// clearSwitchover removes the request. It is a metadata change, so it is a
// patch of the object, not a status write.
func (r *Reconciler) clearSwitchover(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) {
	if _, ok := gw.Annotations[switchoverAnnotation]; !ok {
		return
	}
	patch := client.MergeFrom(gw.DeepCopy())
	delete(gw.Annotations, switchoverAnnotation)
	if err := r.Patch(ctx, gw, patch); err != nil {
		log.FromContext(ctx).Info("Could not clear the switchover request", "error", err.Error())
	}
}

// switchover takes a requested planned switch, or refuses it when the standby
// is not ready. Either way the request is cleared, so it cannot fire later.
func (r *Reconciler) switchover(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, standbyUp bool) (ctrl.Result, error) {
	if !standbyUp {
		r.clearSwitchover(ctx, gw)
		setHADegraded(gw, "switchover refused: the standby is not ready")
		_ = r.updateStatus(ctx, gw)
		return ctrl.Result{RequeueAfter: heartbeatOf(gw)}, nil
	}
	reason := "Manual"
	if gw.Annotations[switchoverAnnotation] == rollingUpdateRequest {
		reason = "Update"
	}
	return r.beginRoleChange(ctx, gw, reason, time.Time{}, true)
}

// failbackDue tracks how long the preferred member has been healthy while it is
// not the active one, and says when Failback Auto should act. Any stumble, or
// the preferred member becoming active, restarts the count.
func (r *Reconciler) failbackDue(gw *v1alpha1.VPCNetworkGateway, preferredStandbyHealthy bool) bool {
	ha := gw.Status.HighAvailability
	key := gw.Namespace + "/" + gw.Name
	r.haMu.Lock()
	defer r.haMu.Unlock()
	if r.haHealthy == nil {
		r.haHealthy = map[string]time.Time{}
	}
	pref := gw.Spec.HighAvailability.PreferredMember
	if gw.Spec.HighAvailability.Failback != "Auto" || ha.ActiveMember == pref || !preferredStandbyHealthy {
		delete(r.haHealthy, key)
		return false
	}
	since, ok := r.haHealthy[key]
	if !ok {
		r.haHealthy[key] = r.now()
		return false
	}
	if r.now().Sub(since) < failbackAfter {
		return false
	}
	delete(r.haHealthy, key)
	return true
}

// enforceRoles re-sends the current role to a healthy member that reports a
// different role or an older epoch. A policy a namespace editor added could
// otherwise reach the agent and change a role for as long as nobody looked.
func (r *Reconciler) enforceRoles(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, oa, os memberObservation) {
	ha := gw.Status.HighAvailability
	for _, m := range []struct {
		i  int32
		ob memberObservation
	}{{ha.ActiveMember, oa}, {1 - ha.ActiveMember, os}} {
		if !m.ob.ok || r.MemberClient == nil {
			continue
		}
		want := "standby"
		if m.i == ha.ActiveMember {
			want = "active"
		}
		ip := m.ob.ip
		role, epoch, err := r.MemberClient.Role(ctx, ip)
		if err != nil {
			continue
		}
		if epoch > ha.Epoch {
			// A member has seen an order newer than any this operator gave. The
			// epoch only goes up, so taking the higher number is safe, and it
			// is what lets the next real order through. Say so.
			ha.Epoch = epoch
			setHADegraded(gw, fmt.Sprintf("member %d reported epoch %d, newer than the operator's; the operator's epoch was raised to match", m.i, epoch))
		}
		if role == want && epoch >= ha.Epoch {
			continue
		}
		if _, err := r.MemberClient.SetRole(ctx, ip, want, ha.Epoch); err != nil {
			log.FromContext(ctx).Info("Could not re-send a member's role", "member", m.i, "error", err.Error())
		}
	}
}

// beginRoleChange records the new roles first, so a crash from here on resumes
// instead of deciding again. An unplanned change (planned false) removes the old
// active at once; a planned one demotes it and keeps its pod, which becomes the
// standby.
func (r *Reconciler) beginRoleChange(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, reason string, detected time.Time, planned bool) (ctrl.Result, error) {
	ha := gw.Status.HighAvailability
	old := ha.ActiveMember
	ha.Epoch++
	ha.ActiveMember = 1 - old
	ha.Members[old].Role, ha.Members[old].Ready = "Down", false
	if planned {
		ha.Members[old].Role, ha.Members[old].Ready = "Standby", true
	}
	ha.Members[1-old].Role = "Active"
	ha.StandbyReady = planned
	ha.FailoverStage = "Segment"
	if detected.IsZero() {
		detected = r.now()
	}
	started := metav1.NewTime(detected)
	ha.LastFailoverTime, ha.LastFailoverReason = &started, reason
	ha.LastFailoverSeconds = 0
	mirrorActive(gw)
	log.FromContext(ctx).Info("Promotion started", "gateway", gw.Namespace+"/"+gw.Name, "actor", r.actor(), "reason", reason, "planned", planned,
		"oldActive", old, "newActive", 1-old, "epoch", ha.Epoch, "sinceDetection", r.now().Sub(detected).Round(time.Millisecond).String())
	if err := r.updateStatus(ctx, gw); err != nil {
		if apierrors.IsConflict(err) {
			// Another replica recorded a role change first. The status write is the
			// compare-and-swap that decides who promotes; this one lost it, so it
			// makes no VPC call and looks again on the next beat.
			log.FromContext(ctx).Info("Another replica changed the roles first; not promoting", "gateway", gw.Namespace+"/"+gw.Name)
			return ctrl.Result{RequeueAfter: heartbeatOf(gw)}, nil
		}
		// Not recorded: the next beat decides again, and must not start counting
		// the dead member's misses from zero.
		return ctrl.Result{}, err
	}
	operatormetrics.HAFailoverTotal.WithLabelValues(reason).Inc()
	if !planned && r.Recorder != nil {
		r.Recorder.Eventf(gw, corev1.EventTypeWarning, "Failover", "Member %d is down (%s); member %d is now active at epoch %d (by %s)", old, reason, 1-old, ha.Epoch, r.actor())
	}
	r.forgetProbes(gw)
	// The record is written; the request has been taken.
	r.clearSwitchover(ctx, gw)
	return r.finishFailover(ctx, gw)
}

// fenceOldActive makes sure the member that lost the role cannot keep carrying
// traffic. A planned switch demotes it, so the pair never hold the segment
// address together; if it cannot be told, or after a failure, its pod is removed
// at once, because a hung pod that still answers ARP would split the segment. On
// a dead worker the delete is only recorded and the lost overlay link does the
// fencing (see the spec).
//
// It runs at the start of the first stage, so it also runs when an operator that
// crashed after writing the roles resumes. A pod made after the failover began is
// the new standby and is left alone.
func (r *Reconciler) fenceOldActive(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) {
	ha := gw.Status.HighAvailability
	old := 1 - ha.ActiveMember
	pod := &corev1.Pod{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: gw.Namespace, Name: memberPodName(gw, old)}, pod); err != nil {
		return // gone already, or unreadable: nothing to remove
	}
	if !metav1.IsControlledBy(pod, gw) {
		log.FromContext(ctx).Info("The old active's pod name is held by something this gateway does not control; leaving it", "pod", pod.Name)
		return
	}
	if ha.LastFailoverTime != nil && !pod.CreationTimestamp.Time.Before(ha.LastFailoverTime.Time) {
		return
	}
	if ha.Members[old].Role == "Standby" && r.MemberClient != nil && pod.Status.PodIP != "" && pod.DeletionTimestamp == nil {
		accepted, err := r.MemberClient.SetRole(ctx, pod.Status.PodIP, "standby", ha.Epoch)
		if err == nil && accepted {
			return
		}
		log.FromContext(ctx).Info("Could not demote the old active; removing its pod", "pod", pod.Name)
	}
	uid := pod.UID
	if err := r.Delete(ctx, pod, client.GracePeriodSeconds(0), client.Preconditions{UID: &uid}); err != nil && !apierrors.IsNotFound(err) {
		log.FromContext(ctx).Info("Could not force-delete the old active pod", "pod", pod.Name, "error", err.Error())
	}
}

// finishFailover runs the stages a failover has left: the new active takes the
// segment addresses, then the floating IP and the routes follow. Each stage is
// recorded so a retry, or a new operator, repeats only what is missing.
func (r *Reconciler) finishFailover(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) (ctrl.Result, error) {
	ha := gw.Status.HighAvailability
	hb := heartbeatOf(gw)

	if ha.FailoverStage == "Segment" {
		// Another replica may have moved the roles on since this pass read them.
		// Read uncached before the pod is fenced and again before the member is
		// ordered, so a superseded finisher touches nothing.
		epoch, active := ha.Epoch, ha.ActiveMember
		if !r.rolesMatch(ctx, gw, epoch, active) {
			return r.finisherSuperseded(ctx, gw, hb)
		}
		r.fenceOldActive(ctx, gw)
		activeIP := r.controlledPodIP(ctx, gw, ha.ActiveMember)
		if r.MemberClient == nil || activeIP == "" {
			setHADegraded(gw, "FailoverIncomplete: the new active member has no pod address yet")
			_ = r.updateStatus(ctx, gw)
			return ctrl.Result{RequeueAfter: hb}, nil
		}
		if !r.rolesMatch(ctx, gw, epoch, active) {
			return r.finisherSuperseded(ctx, gw, hb)
		}
		accepted, err := r.MemberClient.SetRole(ctx, activeIP, "active", ha.Epoch)
		if err != nil || !accepted {
			setHADegraded(gw, "FailoverIncomplete: the new active member has not taken the segment addresses")
			_ = r.updateStatus(ctx, gw)
			return ctrl.Result{RequeueAfter: hb}, nil
		}
		ha.FailoverStage = "VPC"
		if err := r.updateStatus(ctx, gw); err != nil {
			if apierrors.IsConflict(err) {
				return r.finisherSuperseded(ctx, gw, hb)
			}
			return ctrl.Result{}, err
		}
		ha = gw.Status.HighAvailability // an update replaces the status struct
	}

	if ha.FailoverStage == "VPC" {
		if what, err := r.moveVPC(ctx, gw); errors.Is(err, errPassSuperseded) {
			log.FromContext(ctx).Info("Failover finisher stopped: the roles changed under it", "gateway", gw.Namespace+"/"+gw.Name, "epoch", ha.Epoch)
			return ctrl.Result{RequeueAfter: hb}, nil
		} else if err != nil {
			log.FromContext(ctx).Info("Failover is not finished", "step", what, "error", err.Error())
			setHADegraded(gw, "FailoverIncomplete: "+what)
			_ = r.updateStatus(ctx, gw)
			return ctrl.Result{RequeueAfter: 2 * hb}, nil
		}
		ha = gw.Status.HighAvailability
		ha.FailoverStage = ""
		if ha.LastFailoverTime != nil {
			secs := r.now().Sub(ha.LastFailoverTime.Time).Seconds()
			if secs < 0 {
				secs = 0
			}
			ha.LastFailoverSeconds = int32(secs)
			log.FromContext(ctx).Info("Promotion finished", "gateway", gw.Namespace+"/"+gw.Name, "reason", ha.LastFailoverReason,
				"newActive", ha.ActiveMember, "epoch", ha.Epoch, "elapsedSeconds", secs)
			operatormetrics.HAFailoverSeconds.Observe(secs)
		}
		if (ha.LastFailoverReason == "Manual" || ha.LastFailoverReason == "Failback") && r.Recorder != nil {
			r.Recorder.Eventf(gw, corev1.EventTypeNormal, "SwitchoverCompleted", "Member %d is now active (%s) at epoch %d", ha.ActiveMember, ha.LastFailoverReason, ha.Epoch)
		}
		clearHADegraded(gw)
		mirrorActive(gw)
		if err := r.updateStatus(ctx, gw); err != nil {
			if apierrors.IsConflict(err) {
				return r.finisherSuperseded(ctx, gw, hb)
			}
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: hb}, nil
}

// finisherSuperseded is the quiet stop for a finisher whose roles another
// replica has moved on: no error, and the next beat looks again.
func (r *Reconciler) finisherSuperseded(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, hb time.Duration) (ctrl.Result, error) {
	log.FromContext(ctx).Info("Failover finisher stopped: the roles changed under it", "gateway", gw.Namespace+"/"+gw.Name)
	return ctrl.Result{RequeueAfter: hb}, nil
}

// moveVPC points the floating IP and every route that delivered to the old
// active member at the new one. Floating IP first: one call, the most visible.
// It names the step that failed.
func (r *Reconciler) moveVPC(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) (string, error) {
	ha := gw.Status.HighAvailability
	// Before each VPC write the gateway is read again, uncached: a finisher at
	// epoch N must not write once N+1 is in status.
	epoch, active := ha.Epoch, ha.ActiveMember
	current := func() error {
		if !r.rolesMatch(ctx, gw, epoch, active) {
			return errPassSuperseded
		}
		return nil
	}
	newActive, oldMember := ha.Members[ha.ActiveMember], ha.Members[1-ha.ActiveMember]

	// A gateway held by its site keeps its floating IP unbound. The site is read
	// now: the hold saved in status may be a pass old.
	held := gw.Status.SiteHold != ""
	if hold, err := r.holdFor(ctx); err != nil {
		return "site", err
	} else if hold.Held {
		held = true
	}
	if id := gw.Status.FloatingIPID; id != "" && newActive.UplinkVNIID != "" && !held {
		fip, err := r.VPC.GetFloatingIP(ctx, id)
		if err != nil && !isVPCNotFound(err) {
			return "floating IP", err
		}
		if err == nil && fip.Target != newActive.UplinkVNIID {
			if err := current(); err != nil {
				return "floating IP", err
			}
			if _, err := r.VPC.UpdateFloatingIP(ctx, id, vpc.UpdateFloatingIPOptions{TargetID: newActive.UplinkVNIID}); err != nil {
				return "floating IP", err
			}
		}
	}

	if oldMember.UplinkIP == "" || newActive.UplinkIP == "" {
		return "", nil
	}
	if len(gw.Status.VPCRouteIDs) > 0 {
		rtID, err := r.getDefaultRoutingTableID(ctx)
		if err != nil {
			return "routes", err
		}
		ours := map[string]bool{}
		for _, id := range gw.Status.VPCRouteIDs {
			ours[id] = true
		}
		// The gateway's VPC routes deliver to a member's route VNI when it has one.
		oldHop, newHop := oldMember.UplinkIP, newActive.UplinkIP
		if gw.Spec.Uplink != nil && len(gw.Spec.Uplink.VPCRoutes) > 0 && validIP(oldMember.RouteIP) != "" && validIP(newActive.RouteIP) != "" {
			oldHop, newHop = oldMember.RouteIP, newActive.RouteIP
		}
		if err := r.moveRoutes(ctx, rtID, oldHop, newHop, func(id string) bool { return ours[id] }, current); err != nil {
			return "routes", err
		}
	}
	if rtID := gw.Status.IngressRoutingTableID; rtID != "" {
		// The ingress table is the gateway's own: every route in it delivers to the active member.
		if err := r.moveRoutes(ctx, rtID, oldMember.UplinkIP, newActive.UplinkIP, func(string) bool { return true }, current); err != nil {
			return "public address range route", err
		}
	}
	return "", nil
}

// moveRoutes changes the next hop of the routes in a table that deliver to
// oldHop, and that mine accepts, to newHop. Routes already moved are skipped,
// so a retry repeats nothing.
func (r *Reconciler) moveRoutes(ctx context.Context, rtID, oldHop, newHop string, mine func(id string) bool, current func() error) error {
	routes, err := r.VPC.ListRoutes(ctx, r.VPCID, rtID)
	if err != nil {
		return err
	}
	for _, rt := range routes {
		if rt.NextHop != oldHop || !mine(rt.ID) {
			continue
		}
		if err := current(); err != nil {
			return err
		}
		if _, err := r.VPC.UpdateRoute(ctx, r.VPCID, rtID, rt.ID, vpc.UpdateRouteOptions{NextHopIP: newHop}); err != nil {
			return fmt.Errorf("route %s: %w", rt.ID, err)
		}
	}
	return nil
}

// errPassSuperseded says another replica moved the roles on while this pass was
// running; the pass must stop without writing.
var errPassSuperseded = errors.New("the roles changed during this pass")

// uncachedReader reads straight from the API server when the manager gave a
// reader, and through the client otherwise (tests).
func (r *Reconciler) uncachedReader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

// rolesMatch reads the gateway uncached and says whether its epoch and active
// member are still the ones given. A gateway that cannot be read does not match.
func (r *Reconciler) rolesMatch(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, epoch int64, active int32) bool {
	cur := &v1alpha1.VPCNetworkGateway{}
	if err := r.uncachedReader().Get(ctx, types.NamespacedName{Namespace: gw.Namespace, Name: gw.Name}, cur); err != nil {
		return false
	}
	ha := cur.Status.HighAvailability
	return ha != nil && ha.Epoch == epoch && ha.ActiveMember == active
}

// rolesUnchanged reads the gateway uncached and says whether it still shows the
// epoch, active member and failover stage this pass was given.
func (r *Reconciler) rolesUnchanged(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) bool {
	cur := &v1alpha1.VPCNetworkGateway{}
	if err := r.uncachedReader().Get(ctx, types.NamespacedName{Namespace: gw.Namespace, Name: gw.Name}, cur); err != nil {
		return false
	}
	have, now := gw.Status.HighAvailability, cur.Status.HighAvailability
	return now != nil && now.Epoch == have.Epoch && now.ActiveMember == have.ActiveMember && now.FailoverStage == have.FailoverStage
}

func setHADegraded(gw *v1alpha1.VPCNetworkGateway, msg string) {
	reason := "Degraded"
	if strings.HasPrefix(msg, "FailoverIncomplete") {
		reason = "FailoverIncomplete"
	}
	meta.SetStatusCondition(&gw.Status.Conditions, metav1.Condition{Type: degradedType, Status: metav1.ConditionTrue, Reason: reason, Message: msg})
}

func clearHADegraded(gw *v1alpha1.VPCNetworkGateway) {
	meta.SetStatusCondition(&gw.Status.Conditions, metav1.Condition{Type: degradedType, Status: metav1.ConditionFalse, Reason: "Healthy", Message: ""})
}

// Heartbeat drives the failure detector once a heartbeat, separately from the
// event-driven reconcile: a probe a second must not mean a reconcile (and its
// VPC calls) a second, and events must not wait for a timer. It runs on every
// operator replica. The leader detects, promotes and does the upkeep. A
// backup replica probes too, so its miss counters are warm, but promotes (in the
// detect-only path) only while the leader's Lease is stale. A status write that
// loses a race is simply tried again on the next tick.
type Heartbeat struct {
	R *Reconciler
	// Elected is closed when this replica becomes the leader (mgr.Elected()). On a
	// Heartbeat from NewHeartbeat, a nil Elected is never the leader. On a bare
	// struct literal (tests only) nil means always the leader.
	Elected <-chan struct{}
	// Lease watches the leader Lease on a backup replica. nil means never stale.
	Lease *leaseWatch
	// Interval is the tick; zero means the default heartbeat of one second.
	Interval time.Duration

	// wired is set by NewHeartbeat: a missing Elected then fails closed.
	wired bool

	mu   sync.Mutex
	last map[string]time.Time // when each gateway was last probed
	busy map[string]bool      // gateways whose beat is still running
}

// NewHeartbeat builds the heartbeat for production. elected is mgr.Elected(),
// and the leader-election Lease named by namespace and name is read through
// reader (the manager's uncached API reader), so a backup replica can tell when
// the leader has stopped renewing. Anything missing is an error, so a
// Heartbeat cannot be built half-wired.
func NewHeartbeat(r *Reconciler, elected <-chan struct{}, reader client.Reader, namespace, name string) (*Heartbeat, error) {
	if r == nil || elected == nil || reader == nil || namespace == "" || name == "" {
		return nil, fmt.Errorf("heartbeat needs a reconciler, the elected channel, a Lease reader and the Lease namespace and name")
	}
	return &Heartbeat{R: r, Elected: elected, Lease: newLeaseWatch(reader, namespace, name, time.Now, defaultLeaseStaleAfter), wired: true}, nil
}

// NeedLeaderElection is false: the heartbeat runs on every replica.
func (h *Heartbeat) NeedLeaderElection() bool { return false }

func (h *Heartbeat) isLeader() bool {
	if h.Elected == nil {
		return !h.wired
	}
	select {
	case <-h.Elected:
		return true
	default:
		return false
	}
}

// Start ticks until the context ends.
func (h *Heartbeat) Start(ctx context.Context) error {
	every := h.Interval
	if every <= 0 {
		every = defaultHeartbeat
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			// Not waited for: a slow beat must not delay the next tick.
			go h.Tick(ctx)
		}
	}
}

// beatTimeout bounds one gateway's heartbeat, so a member that never answers
// cannot keep a beat (and its goroutine) alive for ever.
const beatTimeout = 30 * time.Second

// Tick runs one heartbeat for every high availability gateway that is not being
// deleted. A gateway's own timing (spec.highAvailability.timing) sets how often it
// is probed (a tick inside its interval skips it) and how many misses mean Down.
// Gateways run side by side, and a gateway whose last beat has not finished is
// skipped, so one member that hangs delays nobody else.
func (h *Heartbeat) Tick(ctx context.Context) {
	var list v1alpha1.VPCNetworkGatewayList
	if err := h.R.List(ctx, &list); err != nil {
		log.FromContext(ctx).Info("Heartbeat could not list gateways", "error", err.Error())
		return
	}
	leader := h.isLeader()
	// A backup acts only when the leader has stopped renewing its Lease. The Lease
	// is read once a tick, so its timer sees every tick.
	mayAct := leader || (h.Lease != nil && h.Lease.Stale(ctx))
	var wg sync.WaitGroup
	for i := range list.Items {
		gw := &list.Items[i]
		if !haEnabled(gw) || !gw.DeletionTimestamp.IsZero() || gw.Status.HighAvailability == nil {
			continue
		}
		key := gw.Namespace + "/" + gw.Name
		if h.isBusy(key) {
			log.FromContext(ctx).Info("Heartbeat skipped, the last beat is still running", "gateway", key)
			continue
		}
		if !h.due(key, heartbeatOf(gw)) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer h.finish(key)
			beat, cancel := context.WithTimeout(ctx, beatTimeout)
			defer cancel()
			if _, err := h.reconcile(beat, gw, leader, mayAct); err != nil {
				log.FromContext(ctx).Info("Heartbeat failed for a gateway", "gateway", key, "error", err.Error())
			}
		}()
	}
	wg.Wait()
}

func (h *Heartbeat) reconcile(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, leader, mayAct bool) (ctrl.Result, error) {
	if leader {
		return h.R.reconcileHA(ctx, gw)
	}
	return h.R.reconcileHAAs(ctx, gw, true, mayAct)
}

// isBusy says whether the gateway's last beat is still running.
func (h *Heartbeat) isBusy(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.busy[key]
}

// due says whether the gateway is to be probed now, and if so marks its beat as
// running.
func (h *Heartbeat) due(key string, every time.Duration) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.last == nil {
		h.last, h.busy = map[string]time.Time{}, map[string]bool{}
	}
	if h.busy[key] {
		return false
	}
	if at, ok := h.last[key]; ok && h.R.now().Sub(at) < every {
		return false
	}
	h.last[key], h.busy[key] = h.R.now(), true
	return true
}

func (h *Heartbeat) finish(key string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.busy, key)
}

// controlledPodIP is the address of member i's pod, read now, only if this
// gateway controls the pod; "" otherwise.
func (r *Reconciler) controlledPodIP(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, i int32) string {
	pod := &corev1.Pod{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: gw.Namespace, Name: memberPodName(gw, i)}, pod); err != nil {
		return ""
	}
	if !metav1.IsControlledBy(pod, gw) || pod.DeletionTimestamp != nil {
		return ""
	}
	return pod.Status.PodIP
}

// peerResend and leaseEvery set how often the operator repeats what it already
// told a member (in case the member restarted) and how often it copies leases.
const (
	peerResend = time.Minute
	leaseEvery = 5 * time.Second
)

type peerSent struct {
	peer string
	at   time.Time
}

// stateSyncOn reports whether connection state sync is wanted: under HA it is on
// unless spec.highAvailability.stateSync turns it off.
func stateSyncOn(gw *v1alpha1.VPCNetworkGateway) bool {
	if !haEnabled(gw) {
		return false
	}
	ss := gw.Spec.HighAvailability.StateSync
	return ss == nil || ss.Enabled
}

// syncMembers keeps the two members in step: each learns the other's address
// (for conntrack sync), and the standby gets the active's DHCP leases, so a lease
// granted just before a failover is still known after it.
func (r *Reconciler) syncMembers(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, oa, os memberObservation) {
	if r.MemberClient == nil || !oa.ok || !os.ok {
		return
	}
	log := log.FromContext(ctx)

	if stateSyncOn(gw) {
		for _, p := range []struct{ to, peer string }{{oa.ip, os.ip}, {os.ip, oa.ip}} {
			if r.peerFresh(gw, p.to, p.peer) {
				continue
			}
			if err := r.MemberClient.SetPeer(ctx, p.to, p.peer); err != nil {
				log.Info("Could not tell a member its peer", "error", err.Error())
				continue
			}
			r.notePeer(gw, p.to, p.peer)
		}
	}

	if hasDnsmasqSegment(gw) && r.leaseDue(gw) {
		for _, iface := range workloadIfaces(gw) {
			data, found, err := r.MemberClient.Leases(ctx, oa.ip, iface)
			if err != nil || !found {
				continue
			}
			if err := r.MemberClient.PutLeases(ctx, os.ip, iface, data); err != nil {
				log.Info("Could not copy leases to the standby", "interface", iface, "error", err.Error())
			}
		}
	}
}

func (r *Reconciler) peerFresh(gw *v1alpha1.VPCNetworkGateway, to, peer string) bool {
	r.haMu.Lock()
	defer r.haMu.Unlock()
	sent, ok := r.haPeers[gw.Namespace+"/"+gw.Name+"@"+to]
	return ok && sent.peer == peer && r.now().Sub(sent.at) < peerResend
}

func (r *Reconciler) notePeer(gw *v1alpha1.VPCNetworkGateway, to, peer string) {
	r.haMu.Lock()
	defer r.haMu.Unlock()
	if r.haPeers == nil {
		r.haPeers = map[string]peerSent{}
	}
	r.haPeers[gw.Namespace+"/"+gw.Name+"@"+to] = peerSent{peer, r.now()}
}

// leaseDue says whether five seconds have passed since the last lease copy, and
// starts the next interval if so.
func (r *Reconciler) leaseDue(gw *v1alpha1.VPCNetworkGateway) bool {
	r.haMu.Lock()
	defer r.haMu.Unlock()
	if r.haLeases == nil {
		r.haLeases = map[string]time.Time{}
	}
	key := gw.Namespace + "/" + gw.Name
	if last, ok := r.haLeases[key]; ok && r.now().Sub(last) < leaseEvery {
		return false
	}
	r.haLeases[key] = r.now()
	return true
}

// noteStandby sets the standby gauge and says so when the standby is lost or
// comes back. It compares with what status said the last time.
func (r *Reconciler) noteStandby(gw *v1alpha1.VPCNetworkGateway, ready bool) {
	was := gw.Status.HighAvailability.StandbyReady
	g := 0.0
	if ready {
		g = 1
	}
	operatormetrics.HAStandbyReady.WithLabelValues(gw.Namespace, gw.Name).Set(g)
	if r.Recorder == nil || was == ready {
		return
	}
	if ready {
		r.Recorder.Eventf(gw, corev1.EventTypeNormal, "StandbyReady", "The standby member is ready")
	} else {
		r.Recorder.Eventf(gw, corev1.EventTypeWarning, "StandbyLost", "The standby member is not ready; the gateway has no failover target")
	}
}

// actor names the operator pod doing the work, for the Failover event and log.
func (r *Reconciler) actor() string {
	if r.PodName != "" {
		return r.PodName
	}
	if h, err := os.Hostname(); err == nil {
		return h
	}
	return "unknown"
}
