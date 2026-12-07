package firewall

import (
	"context"
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	fw "github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
)

// loggingCondition is the policy condition that says whether its logging is on.
const loggingCondition = "LoggingApplied"

// applyNamespaceLogging puts the OVN acl-logging annotation on each namespace in
// want (namespace -> annotation value) and takes it off every namespace it set
// earlier that is no longer wanted. OVN reads the annotation on the Namespace
// only. A namespace that carries an acl-logging annotation without the owner
// marker is somebody else's: it is never changed or removed, and is returned in
// foreign. A wanted namespace that does not exist is skipped.
func (r *Reconciler) applyNamespaceLogging(ctx context.Context, want map[string]string) (foreign map[string]bool, err error) {
	var list corev1.NamespaceList
	if err := r.List(ctx, &list); err != nil {
		return nil, fmt.Errorf("list namespaces: %w", err)
	}
	foreign = map[string]bool{}
	var first error
	for i := range list.Items {
		ns := &list.Items[i]
		value, wanted := want[ns.Name]
		current, hasLogging := ns.Annotations[annotations.ACLLogging]
		_, owned := ns.Annotations[annotations.ACLLoggingOwner]

		base := ns.DeepCopy()
		switch {
		case wanted && hasLogging && !owned:
			foreign[ns.Name] = true
			continue
		case wanted:
			if current == value && owned {
				continue
			}
			if ns.Annotations == nil {
				ns.Annotations = map[string]string{}
			}
			ns.Annotations[annotations.ACLLogging] = value
			ns.Annotations[annotations.ACLLoggingOwner] = fw.ManagedByValue
		case owned:
			delete(ns.Annotations, annotations.ACLLogging)
			delete(ns.Annotations, annotations.ACLLoggingOwner)
		default:
			continue
		}
		if err := r.Patch(ctx, ns, client.MergeFrom(base)); client.IgnoreNotFound(err) != nil && first == nil {
			first = fmt.Errorf("patch namespace %s: %w", ns.Name, err)
		}
	}
	return foreign, first
}

// loggingView is what the pass learned about namespace logging.
type loggingView struct {
	// foreign are the namespaces whose acl-logging annotation is somebody else's.
	foreign map[string]bool
}

// setLoggingCondition reports whether a policy's logging is on. A policy with
// no logging has no such condition. A nil view means the pass could not tell,
// so the condition stays as it was. A policy that is not active applies no logging.
func setLoggingCondition(p *v1alpha1.FirewallPolicy, resolved map[string]fw.Resolved, view *loggingView, inactive string) {
	if p.Spec.Logging == nil {
		meta.RemoveStatusCondition(&p.Status.Conditions, loggingCondition)
		return
	}
	if inactive != "" {
		meta.SetStatusCondition(&p.Status.Conditions, metav1.Condition{Type: loggingCondition, Status: metav1.ConditionFalse, Reason: "NotActive", Message: "logging is not applied: " + inactive, ObservedGeneration: p.Generation})
		return
	}
	if view == nil {
		return
	}
	var blocked []string
	for ns := range fw.NamespaceLogging([]v1alpha1.FirewallPolicy{*p}, resolved) {
		if view.foreign[ns] {
			blocked = append(blocked, ns)
		}
	}
	sort.Strings(blocked)
	c := metav1.Condition{Type: loggingCondition, Status: metav1.ConditionTrue, Reason: "Applied", ObservedGeneration: p.Generation}
	if len(blocked) > 0 {
		c.Status, c.Reason = metav1.ConditionFalse, "ForeignAnnotation"
		c.Message = fmt.Sprintf("logging is not applied in %s: the namespace already has an acl-logging annotation this operator did not set", strings.Join(blocked, ", "))
	}
	meta.SetStatusCondition(&p.Status.Conditions, c)
}
