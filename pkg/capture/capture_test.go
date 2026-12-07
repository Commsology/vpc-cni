package capture

import (
	corev1 "k8s.io/api/core/v1"
	"strings"
	"testing"
	"time"
)

func TestParse_RejectsWhatTheCapMustRefuse(t *testing.T) {
	cases := map[string]Request{
		"no vm":             {Namespace: "ns", Seconds: 60},
		"no namespace":      {VM: "vm", Seconds: 60},
		"zero seconds":      {Namespace: "ns", VM: "vm"},
		"over one hour":     {Namespace: "ns", VM: "vm", Seconds: MaxSeconds + 1},
		"bad protocol":      {Namespace: "ns", VM: "vm", Seconds: 60, Proto: "gre"},
		"port without tcp":  {Namespace: "ns", VM: "vm", Seconds: 60, Proto: "icmp", Port: 80},
		"port out of range": {Namespace: "ns", VM: "vm", Seconds: 60, Proto: "tcp", Port: 70000},
		"peer not address":  {Namespace: "ns", VM: "vm", Seconds: 60, Peer: "1.2.3.4 or port 22"},
	}
	for name, req := range cases {
		if err := req.Validate(); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestContainer_OneHourIsAllowedAndBounded(t *testing.T) {
	req := Request{Namespace: "ns", VM: "vm", Seconds: MaxSeconds, Proto: "tcp", Port: 443, Peer: "10.0.0.5"}
	if err := req.Validate(); err != nil {
		t.Fatal(err)
	}
	c := req.Container("img:1", time.Unix(1700000000, 0))
	if c.Name != "capture-1700000000" || c.Image != "img:1" {
		t.Fatalf("name/image: %s %s", c.Name, c.Image)
	}
	want := []string{"timeout", "3600", "tcpdump", "-n", "-l", "-tttt", "-s", "128", "-c", "100000", "-i", "any", "-Z", "root",
		"host", "10.0.0.5", "and", "tcp", "and", "port", "443"}
	if strings.Join(c.Command, " ") != strings.Join(want, " ") {
		t.Fatalf("command:\n got %v\nwant %v", c.Command, want)
	}
	if len(c.Args) != 0 {
		t.Fatal("no shell, no args")
	}
	sc := c.SecurityContext
	if sc == nil || sc.Capabilities == nil || len(sc.Capabilities.Drop) != 1 || sc.Capabilities.Drop[0] != "ALL" {
		t.Fatal("must drop all capabilities")
	}
	if len(sc.Capabilities.Add) != 1 || sc.Capabilities.Add[0] != "NET_RAW" {
		t.Fatalf("only NET_RAW: %v", sc.Capabilities.Add)
	}
	if sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation || sc.Privileged != nil && *sc.Privileged {
		t.Fatal("no privilege escalation, not privileged")
	}
	if sc.SeccompProfile == nil || sc.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Fatal("seccomp RuntimeDefault")
	}
	if sc.SELinuxOptions != nil || sc.ProcMount != nil {
		t.Fatal("no SELinux options, no procMount")
	}
	if sc.RunAsUser == nil || *sc.RunAsUser != 0 || sc.RunAsNonRoot == nil || *sc.RunAsNonRoot {
		t.Fatal("must run as root (the pod's own user 107 gets no capability), with only NET_RAW")
	}
	if sc.ReadOnlyRootFilesystem == nil || !*sc.ReadOnlyRootFilesystem {
		t.Fatal("read-only root filesystem")
	}
	if len(c.VolumeMounts) != 0 || len(c.Env) != 0 || len(c.EnvFrom) != 0 || c.TargetContainerName != "" {
		t.Fatal("nothing but the command")
	}
}

func TestContainer_NoFilterCapturesEverything(t *testing.T) {
	req := Request{Namespace: "ns", VM: "vm", Seconds: 30}
	c := req.Container("img", time.Unix(5, 0))
	if got := strings.Join(c.Command, " "); !strings.HasSuffix(got, "-i any -Z root") {
		t.Fatalf("got %s", got)
	}
}

func TestIsCapture(t *testing.T) {
	if !IsCaptureName("capture-170") || IsCaptureName("debug-1") || IsCaptureName("capture") {
		t.Fatal("name rule")
	}
}
