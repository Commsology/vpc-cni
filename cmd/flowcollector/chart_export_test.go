package main

import (
	"path"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
)

func exportOn(extra ...string) []string { return append(append([]string{}, flowOn...), extra...) }

// secretFile finds where key of Secret name is mounted in the first container.
func secretFile(pod corev1.PodSpec, name, key string) string {
	for _, v := range pod.Volumes {
		if v.Secret == nil || v.Secret.SecretName != name {
			continue
		}
		for _, it := range v.Secret.Items {
			for _, m := range pod.Containers[0].VolumeMounts {
				if m.Name == v.Name && it.Key == key {
					return path.Join(m.MountPath, it.Path)
				}
			}
		}
	}
	return ""
}

func TestChart_ExportOffByDefault(t *testing.T) {
	objs := mustRender(t, flowOn...)
	var dep appsv1.Deployment
	object(t, objs, "Deployment", collName, &dep)
	for name := range envOf(dep.Spec.Template.Spec.Containers[0]) {
		if strings.HasPrefix(name, "EXPORT_") {
			t.Errorf("%s is set with export off", name)
		}
	}
	var role rbacv1.ClusterRole
	object(t, objs, "ClusterRole", collName, &role)
	for _, r := range role.Rules {
		for _, res := range r.Resources {
			if res == "firewallpolicies" || res == "workloadgroups" {
				t.Errorf("collector can read %s with the firewall rule off", res)
			}
		}
	}
}

func TestChart_SplunkExport(t *testing.T) {
	objs := mustRender(t, exportOn(
		"--set", "flowMonitoring.export.splunk.enabled=true",
		"--set", "flowMonitoring.export.splunk.url=https://splunk.example.com:8088",
		"--set", "flowMonitoring.export.splunk.tokenSecret=hec",
		"--set", "flowMonitoring.export.splunk.index=net")...)
	var dep appsv1.Deployment
	object(t, objs, "Deployment", collName, &dep)
	pod := dep.Spec.Template.Spec
	env := envOf(pod.Containers[0])
	wantEnv(t, "collector", env, "EXPORT_SPLUNK_URL", "https://splunk.example.com:8088")
	wantEnv(t, "collector", env, "EXPORT_SPLUNK_INDEX", "net")
	file := secretFile(pod, "hec", "token")
	if file == "" {
		t.Fatal("key token of Secret hec is not mounted")
	}
	wantEnv(t, "collector", env, "EXPORT_SPLUNK_TOKEN_FILE", file)
	if _, has := env["EXPORT_QRADAR_ADDR"]; has {
		t.Error("QRadar is off but EXPORT_QRADAR_ADDR is set")
	}
}

func TestChart_QRadarAndIPFIXExport(t *testing.T) {
	objs := mustRender(t, exportOn(
		"--set", "flowMonitoring.export.qradar.enabled=true",
		"--set", "flowMonitoring.export.qradar.address=qradar.example.com:514",
		"--set", "flowMonitoring.export.ipfix.enabled=true",
		"--set", "flowMonitoring.export.ipfix.address=ipfix.example.com:4739",
		"--set", "flowMonitoring.export.ipfix.protocol=udp",
		"--set", "flowMonitoring.export.ipfix.enterprise=12345")...)
	var dep appsv1.Deployment
	object(t, objs, "Deployment", collName, &dep)
	env := envOf(dep.Spec.Template.Spec.Containers[0])
	wantEnv(t, "collector", env, "EXPORT_QRADAR_ADDR", "qradar.example.com:514")
	wantEnv(t, "collector", env, "EXPORT_QRADAR_PROTOCOL", "tcp")
	wantEnv(t, "collector", env, "EXPORT_IPFIX_ADDR", "ipfix.example.com:4739")
	wantEnv(t, "collector", env, "EXPORT_IPFIX_PROTOCOL", "udp")
	wantEnv(t, "collector", env, "EXPORT_IPFIX_ENTERPRISE", "12345")
}

func TestChart_ExportNeedsItsSettings(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"splunk without url", []string{"--set", "flowMonitoring.export.splunk.enabled=true", "--set", "flowMonitoring.export.splunk.tokenSecret=hec"}, "export.splunk.url"},
		{"splunk without secret", []string{"--set", "flowMonitoring.export.splunk.enabled=true", "--set", "flowMonitoring.export.splunk.url=https://s:8088"}, "export.splunk.tokenSecret"},
		{"splunk over http", []string{"--set", "flowMonitoring.export.splunk.enabled=true", "--set", "flowMonitoring.export.splunk.url=http://s:8088", "--set", "flowMonitoring.export.splunk.tokenSecret=hec"}, "https://"},
		{"qradar without address", []string{"--set", "flowMonitoring.export.qradar.enabled=true"}, "export.qradar.address"},
		{"ipfix without address", []string{"--set", "flowMonitoring.export.ipfix.enabled=true"}, "export.ipfix.address"},
		{"qradar bad protocol", []string{"--set", "flowMonitoring.export.qradar.enabled=true", "--set", "flowMonitoring.export.qradar.address=q:514", "--set", "flowMonitoring.export.qradar.protocol=sctp"}, "protocol"},
		{"firewall rule with nothing to send to", []string{"--set", "flowMonitoring.export.firewallRule=true"}, "firewallRule"},
	} {
		_, err := helmTemplate(t, exportOn(tc.args...)...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to mention %q", tc.name, err, tc.want)
		}
	}
}

func TestChart_ExportTLSNeedsACASecret(t *testing.T) {
	objs := mustRender(t, exportOn(
		"--set", "flowMonitoring.export.qradar.enabled=true",
		"--set", "flowMonitoring.export.qradar.address=q:6514",
		"--set", "flowMonitoring.export.qradar.protocol=tls",
		"--set", "flowMonitoring.export.caSecret=export-ca")...)
	var dep appsv1.Deployment
	object(t, objs, "Deployment", collName, &dep)
	pod := dep.Spec.Template.Spec
	file := secretFile(pod, "export-ca", "ca.crt")
	if file == "" {
		t.Fatal("key ca.crt of Secret export-ca is not mounted")
	}
	wantEnv(t, "collector", envOf(pod.Containers[0]), "EXPORT_CA_FILE", file)
}

func TestChart_FirewallRuleExportGetsReadAccessOnly(t *testing.T) {
	objs := mustRender(t, exportOn(
		"--set", "flowMonitoring.export.qradar.enabled=true",
		"--set", "flowMonitoring.export.qradar.address=q:514",
		"--set", "flowMonitoring.export.firewallRule=true")...)
	var dep appsv1.Deployment
	object(t, objs, "Deployment", collName, &dep)
	wantEnv(t, "collector", envOf(dep.Spec.Template.Spec.Containers[0]), "EXPORT_FIREWALL_RULE", "true")

	var role rbacv1.ClusterRole
	object(t, objs, "ClusterRole", collName, &role)
	read := map[string]bool{}
	for _, r := range role.Rules {
		for _, res := range r.Resources {
			for _, v := range r.Verbs {
				if v != "list" && v != "watch" && v != "get" {
					t.Errorf("collector may %s %s: its rights must stay read-only", v, res)
				}
			}
			read[res] = true
		}
	}
	for _, want := range []string{"firewallpolicies", "workloadgroups", "virtualmachines", "pods", "namespaces",
		"userdefinednetworks", "clusteruserdefinednetworks", "ipamclaims"} {
		if !read[want] {
			t.Errorf("collector cannot read %s", want)
		}
	}
}
