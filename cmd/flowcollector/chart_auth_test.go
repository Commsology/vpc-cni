package main

import (
	"os"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// These tests render the chart with flowMonitoring.auth.enabled and check the
// pieces of flow agent authentication: the forwarder sidecar, the enrollment
// port, the serving certificate, and the collector's rights.

var authOn = append(append([]string{}, flowOn...), "--set", "flowMonitoring.auth.enabled=true")

const (
	collHost = "r-flow-collector.ns.svc"
	caSecret = "r-flow-collector-ca"
	svcCert  = "r-flow-collector-serving"
)

func container(t *testing.T, pod corev1.PodSpec, name string) corev1.Container {
	t.Helper()
	for _, c := range pod.Containers {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no container %s", name)
	return corev1.Container{}
}

func TestChart_AuthOffKeepsTheAgentAlone(t *testing.T) {
	objs := mustRender(t, flowOn...)
	var ds appsv1.DaemonSet
	object(t, objs, "DaemonSet", agentName, &ds)
	if n := len(ds.Spec.Template.Spec.Containers); n != 1 {
		t.Errorf("agent: %d containers with auth off, want 1", n)
	}
	var d appsv1.Deployment
	object(t, objs, "Deployment", collName, &d)
	wantEnvAbsent(t, "collector", envOf(d.Spec.Template.Spec.Containers[0]), "FLOW_AUTH")
}

func wantEnvAbsent(t *testing.T, who string, env map[string]corev1.EnvVar, name string) {
	t.Helper()
	if _, ok := env[name]; ok {
		t.Errorf("%s: env %s is set, want it absent", who, name)
	}
}

func TestChart_AuthAgentSendsThroughTheForwarder(t *testing.T) {
	objs := mustRender(t, authOn...)
	var ds appsv1.DaemonSet
	object(t, objs, "DaemonSet", agentName, &ds)
	pod := ds.Spec.Template.Spec
	if len(pod.Containers) != 2 {
		t.Fatalf("agent pod: %d containers, want agent + forwarder", len(pod.Containers))
	}
	agent := container(t, pod, "flow-agent")
	aenv := envOf(agent)
	wantEnv(t, "agent", aenv, "TARGET_HOST", "127.0.0.1")
	wantEnv(t, "agent", aenv, "TARGET_PORT", "9997")

	fw := container(t, pod, "flow-forwarder")
	if len(fw.Command) != 1 || fw.Command[0] != "/flowforwarder" {
		t.Errorf("forwarder: command = %v, want [/flowforwarder]", fw.Command)
	}
	if !strings.Contains(fw.Image, "example.invalid/bff") {
		t.Errorf("forwarder: image %q is not the BFF image (the forwarder ships in it)", fw.Image)
	}
	fenv := envOf(fw)
	wantEnv(t, "forwarder", fenv, "FLOW_LISTEN", "127.0.0.1:9997")
	wantEnv(t, "forwarder", fenv, "FLOW_COLLECTOR_ADDR", collHost+":9999")
	wantEnv(t, "forwarder", fenv, "FLOW_SERVER_NAME", collHost)
	wantEnv(t, "forwarder", fenv, "FLOW_ENROLL_URL", "https://"+collHost+":9998/v1/enroll")
	wantEnv(t, "forwarder", fenv, "FLOW_TOKEN_PATH", "/var/run/flow/token")
	wantEnv(t, "forwarder", fenv, "FLOW_SERVICE_CA", "/var/run/flow-ca/service-ca.crt")
	if fw.SecurityContext == nil || fw.SecurityContext.ReadOnlyRootFilesystem == nil || !*fw.SecurityContext.ReadOnlyRootFilesystem {
		t.Error("forwarder: root filesystem is not read-only")
	}
	if fw.SecurityContext == nil || fw.SecurityContext.Privileged != nil && *fw.SecurityContext.Privileged {
		t.Error("forwarder: must not be privileged; only the agent needs it")
	}

	// The token is projected for the collector only, and short-lived.
	var tok *corev1.ServiceAccountTokenProjection
	var hasCA bool
	for _, v := range pod.Volumes {
		if v.Projected != nil {
			for _, s := range v.Projected.Sources {
				if s.ServiceAccountToken != nil && s.ServiceAccountToken.Path == "token" {
					tok = s.ServiceAccountToken
				}
			}
		}
		if v.ConfigMap != nil && v.ConfigMap.Name == "openshift-service-ca.crt" {
			hasCA = true
		}
	}
	if tok == nil {
		t.Fatal("agent pod: no projected service account token named token")
	}
	if tok.Audience != "flow-collector" {
		t.Errorf("projected token audience = %q, want flow-collector", tok.Audience)
	}
	if tok.ExpirationSeconds == nil || *tok.ExpirationSeconds > 3600 {
		t.Errorf("projected token lifetime = %v, want 3600 s or less", tok.ExpirationSeconds)
	}
	if !hasCA {
		t.Error("agent pod: the service CA bundle (openshift-service-ca.crt) is not mounted")
	}
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Error("agent pod: the default service account token is mounted; only the projected one is wanted")
	}
	mounted := map[string]bool{}
	for _, m := range fw.VolumeMounts {
		mounted[m.MountPath] = true
		if !m.ReadOnly {
			t.Errorf("forwarder: mount %s is not read-only", m.MountPath)
		}
	}
	for _, p := range []string{"/var/run/flow", "/var/run/flow-ca"} {
		if !mounted[p] {
			t.Errorf("forwarder: %s is not mounted", p)
		}
	}
	for _, m := range agent.VolumeMounts {
		if strings.HasPrefix(m.MountPath, "/var/run/flow") {
			t.Errorf("agent: mounts %s; only the forwarder holds the token", m.MountPath)
		}
	}
}

func TestChart_AuthCollectorEnrollsAndServesTLS(t *testing.T) {
	objs := mustRender(t, authOn...)
	var d appsv1.Deployment
	object(t, objs, "Deployment", collName, &d)
	c := d.Spec.Template.Spec.Containers[0]
	env := envOf(c)
	wantEnv(t, "collector", env, "FLOW_AUTH", "mtls")
	wantEnv(t, "collector", env, "FLOW_CA_SECRET", caSecret)
	wantEnv(t, "collector", env, "FLOW_AGENT_SERVICEACCOUNT", agentName)
	wantEnv(t, "collector", env, "FLOW_SERVING_CERT_DIR", "/tls/serving")
	if e, ok := env["POD_NAMESPACE"]; !ok || e.ValueFrom == nil || e.ValueFrom.FieldRef == nil || e.ValueFrom.FieldRef.FieldPath != "metadata.namespace" {
		t.Error("collector: POD_NAMESPACE is not taken from metadata.namespace")
	}
	enroll := false
	for _, p := range c.Ports {
		if p.ContainerPort == 9998 {
			enroll = true
		}
	}
	if !enroll {
		t.Error("collector: container port 9998 (enrollment) is not declared")
	}
	served := false
	for _, v := range d.Spec.Template.Spec.Volumes {
		if v.Secret != nil && v.Secret.SecretName == svcCert {
			served = true
		}
	}
	mountedRO := false
	for _, m := range c.VolumeMounts {
		if m.MountPath == "/tls/serving" && m.ReadOnly {
			mountedRO = true
		}
	}
	if !mountedRO {
		t.Error("collector: /tls/serving is not mounted read-only")
	}
	if !served {
		t.Errorf("collector: the serving certificate Secret %s is not mounted", svcCert)
	}

	var svc corev1.Service
	object(t, objs, "Service", collName, &svc)
	if got := svc.Annotations["service.beta.openshift.io/serving-cert-secret-name"]; got != svcCert {
		t.Errorf("collector Service: serving-cert-secret-name = %q, want %s", got, svcCert)
	}
	ports := map[int32]bool{}
	for _, p := range svc.Spec.Ports {
		ports[p.Port] = true
	}
	for _, want := range []int32{9998, 9999, 8080} {
		if !ports[want] {
			t.Errorf("collector Service: port %d is missing", want)
		}
	}
}

func TestChart_AuthCollectorRights(t *testing.T) {
	objs := mustRender(t, authOn...)
	var cr rbacv1.ClusterRole
	object(t, objs, "ClusterRole", collName, &cr)
	review := false
	for _, r := range cr.Rules {
		for _, res := range r.Resources {
			if res == "tokenreviews" && contains(r.Verbs, "create") && contains(r.APIGroups, "authentication.k8s.io") {
				review = true
			}
		}
	}
	if !review {
		t.Error("collector ClusterRole cannot create tokenreviews")
	}
	var role rbacv1.Role
	object(t, objs, "Role", collName, &role)
	var podsGet, secretNamed bool
	for _, r := range role.Rules {
		for _, res := range r.Resources {
			if res == "pods" && contains(r.Verbs, "get") {
				podsGet = true
			}
			if res == "secrets" {
				if len(r.ResourceNames) == 1 && r.ResourceNames[0] == caSecret && contains(r.Verbs, "get") && contains(r.Verbs, "update") {
					secretNamed = true
				}
				if contains(r.Verbs, "create") {
					t.Errorf("collector Role can create Secrets (%v); the chart creates the CA Secret so the collector needs no create right", r.Verbs)
				}
				if len(r.ResourceNames) == 0 {
					t.Errorf("collector Role has a Secret rule without a name: %v", r.Verbs)
				}
			}
		}
	}
	if !podsGet {
		t.Error("collector Role cannot get pods (enrollment checks the agent pod)")
	}
	if !secretNamed {
		t.Errorf("collector Role cannot get and update only the %s Secret", caSecret)
	}
}

// The chart creates the empty CA Secret; the collector fills it.
func TestChart_AuthChartCreatesTheCASecret(t *testing.T) {
	var sec corev1.Secret
	object(t, mustRender(t, authOn...), "Secret", caSecret, &sec)
	if sec.Type != corev1.SecretTypeOpaque {
		t.Errorf("CA Secret type = %q, want Opaque", sec.Type)
	}
	if len(sec.Data) != 0 || len(sec.StringData) != 0 {
		t.Errorf("CA Secret carries data in a fresh render: %v", sec.Data)
	}
	if sec.Annotations["helm.sh/resource-policy"] != "keep" {
		t.Error("CA Secret is not kept on uninstall; removing it would change the CA that agents trust")
	}
	for _, o := range mustRender(t, flowOn...) {
		if o.GetKind() == "Secret" && o.GetName() == caSecret {
			t.Error("CA Secret rendered with authentication off")
		}
	}
}

func TestChart_AuthNetworkPolicyOpensEnrollment(t *testing.T) {
	objs := mustRender(t, authOn...)
	var np networkingv1.NetworkPolicy
	object(t, objs, "NetworkPolicy", collName, &np)
	open := false
	for _, in := range np.Spec.Ingress {
		for _, p := range in.Ports {
			if p.Port != nil && p.Port.IntValue() == 9998 {
				for _, f := range in.From {
					if f.NamespaceSelector != nil && f.NamespaceSelector.MatchLabels["policy-group.network.openshift.io/host-network"] == "" {
						open = true
					}
				}
			}
		}
	}
	if !open {
		t.Error("collector NetworkPolicy does not admit 9998 from the host network (the forwarder runs there)")
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// The agent's SCC lists the volume types the pod may use. The forwarder adds a
// projected token and a ConfigMap; without them the pod is refused at admission.
func TestChart_AuthSCCAllowsTheForwarderVolumes(t *testing.T) {
	volumes := func(args []string) map[string]bool {
		got := map[string]bool{}
		for _, o := range mustRender(t, args...) {
			if o.GetKind() == "SecurityContextConstraints" && o.GetName() == agentName {
				list, _, _ := unstructured.NestedStringSlice(o.Object, "volumes")
				for _, v := range list {
					got[v] = true
				}
			}
		}
		return got
	}
	on := volumes(authOn)
	for _, v := range []string{"hostPath", "projected", "configMap"} {
		if !on[v] {
			t.Errorf("SCC with auth on does not allow %s volumes: %v", v, on)
		}
	}
	off := volumes(flowOn)
	if !off["hostPath"] || off["projected"] || off["configMap"] {
		t.Errorf("SCC with auth off allows %v, want hostPath only", off)
	}
}

// Pull secrets for the BFF image apply to the agent pod only when it runs the
// forwarder from that image.
func TestChart_AuthPullSecretOnlyWithForwarder(t *testing.T) {
	var on, off appsv1.DaemonSet
	object(t, mustRender(t, append(append([]string{}, authOn...), "--set", "image.pullSecret=pull")...), "DaemonSet", agentName, &on)
	object(t, mustRender(t, append(append([]string{}, flowOn...), "--set", "image.pullSecret=pull")...), "DaemonSet", agentName, &off)
	if len(on.Spec.Template.Spec.ImagePullSecrets) != 1 {
		t.Errorf("agent pod with the forwarder: pull secrets = %v, want the configured one", on.Spec.Template.Spec.ImagePullSecrets)
	}
	if len(off.Spec.Template.Spec.ImagePullSecrets) != 0 {
		t.Errorf("agent pod without the forwarder: pull secrets = %v, want none (it pulls from quay.io)", off.Spec.Template.Spec.ImagePullSecrets)
	}
}

// The CA's private key must never enter a rendered manifest: Helm stores every
// release's manifests, readable by anyone who can read release records. The
// template renders the Secret empty and must not look up and copy its data.
func TestChart_AuthCASecretTemplateNeverCopiesData(t *testing.T) {
	b, err := os.ReadFile(chartDir + "/templates/flow-collector-ca-secret.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"lookup", ".data", "stringData"} {
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			if strings.Contains(line, bad) {
				t.Errorf("CA Secret template contains %q: %s", bad, line)
			}
		}
	}
}
