package firewall

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
)

const loggingValue = `{"allow":"notice","deny":"alert"}`

func namespace(name string, ann map[string]string) *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: ann}}
}

func loggingPolicy() *v1alpha1.FirewallPolicy {
	p := webToDB()
	p.Spec.Logging = &v1alpha1.FWLogging{Allow: "notice", Deny: "alert"}
	return p
}

func (g rig) ns(t *testing.T, name string) corev1.Namespace {
	t.Helper()
	var n corev1.Namespace
	if err := g.c.Get(context.Background(), client.ObjectKey{Name: name}, &n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestReconcile_LoggingSetsTheNamespaceAnnotationAndOwnerMarker(t *testing.T) {
	g := setup(t, interceptor.Funcs{}, append(baseObjects(), namespace("a", nil), loggingPolicy(), defaultDeny("default", "db"))...)
	g.reconcile(t)

	ann := g.ns(t, "a").Annotations
	if ann[annotations.ACLLogging] != loggingValue {
		t.Errorf("acl-logging = %q, want %q", ann[annotations.ACLLogging], loggingValue)
	}
	if ann[annotations.ACLLoggingOwner] == "" {
		t.Error("the owner marker must be set")
	}
	c := meta.FindStatusCondition(g.policy(t, "app").Status.Conditions, "LoggingApplied")
	if c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("LoggingApplied = %+v, want True", c)
	}
}

func TestReconcile_LoggingRemovedWhenNoPolicyAppliesIt(t *testing.T) {
	owned := namespace("a", map[string]string{annotations.ACLLogging: loggingValue, annotations.ACLLoggingOwner: "firewall", "keep": "me"})
	g := setup(t, interceptor.Funcs{}, append(baseObjects(), owned, webToDB(), defaultDeny("default", "db"))...)
	g.reconcile(t)

	ann := g.ns(t, "a").Annotations
	if _, ok := ann[annotations.ACLLogging]; ok {
		t.Error("acl-logging must be removed")
	}
	if _, ok := ann[annotations.ACLLoggingOwner]; ok {
		t.Error("owner marker must be removed")
	}
	if ann["keep"] != "me" {
		t.Error("other annotations must stay")
	}
	if meta.FindStatusCondition(g.policy(t, "app").Status.Conditions, "LoggingApplied") != nil {
		t.Error("a policy without logging has no LoggingApplied condition")
	}
}

func TestReconcile_ForeignLoggingAnnotationIsNeverOverwrittenAndIsReported(t *testing.T) {
	foreign := `{"allow":"debug"}`
	g := setup(t, interceptor.Funcs{}, append(baseObjects(), namespace("a", map[string]string{annotations.ACLLogging: foreign}), loggingPolicy(), defaultDeny("default", "db"))...)
	g.reconcile(t)

	ann := g.ns(t, "a").Annotations
	if ann[annotations.ACLLogging] != foreign {
		t.Errorf("acl-logging = %q, a foreign value must stay", ann[annotations.ACLLogging])
	}
	if _, ok := ann[annotations.ACLLoggingOwner]; ok {
		t.Error("the owner marker must not be set on a foreign annotation")
	}
	c := meta.FindStatusCondition(g.policy(t, "app").Status.Conditions, "LoggingApplied")
	if c == nil || c.Status != metav1.ConditionFalse || !strings.Contains(c.Message, "a") {
		t.Errorf("LoggingApplied = %+v, want False naming namespace a", c)
	}
}

func TestReconcile_ForeignLoggingAnnotationIsNotRemovedWhenNoPolicyLogs(t *testing.T) {
	foreign := `{"allow":"debug"}`
	g := setup(t, interceptor.Funcs{}, append(baseObjects(), namespace("a", map[string]string{annotations.ACLLogging: foreign}), webToDB())...)
	g.reconcile(t)
	if g.ns(t, "a").Annotations[annotations.ACLLogging] != foreign {
		t.Error("an annotation the operator did not set must never be removed")
	}
}

func TestReconcile_LoggingLevelChangeUpdatesAnOwnedNamespace(t *testing.T) {
	owned := namespace("a", map[string]string{annotations.ACLLogging: `{"allow":"debug"}`, annotations.ACLLoggingOwner: "firewall"})
	g := setup(t, interceptor.Funcs{}, append(baseObjects(), owned, loggingPolicy(), defaultDeny("default", "db"))...)
	g.reconcile(t)
	if got := g.ns(t, "a").Annotations[annotations.ACLLogging]; got != loggingValue {
		t.Errorf("acl-logging = %q, want %q", got, loggingValue)
	}
}

func TestReconcile_SuspendedPolicyAppliesNoLogging(t *testing.T) {
	p := loggingPolicy()
	p.Spec.Suspended = true
	g := setup(t, interceptor.Funcs{}, append(baseObjects(), namespace("a", nil), p)...)
	g.reconcile(t)

	if _, ok := g.ns(t, "a").Annotations[annotations.ACLLogging]; ok {
		t.Error("a suspended policy must not turn logging on")
	}
	c := meta.FindStatusCondition(g.policy(t, "app").Status.Conditions, "LoggingApplied")
	if c == nil || c.Status != metav1.ConditionFalse {
		t.Errorf("LoggingApplied = %+v, want False", c)
	}
}
