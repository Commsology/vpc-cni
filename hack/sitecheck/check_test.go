package main

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func checkDir(t *testing.T, dir string) []Finding {
	t.Helper()
	a, err := Load(filepath.Join("testdata", dir, "prod.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Load(filepath.Join("testdata", dir, "dr.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return Check("prod", "dr", a, b)
}

func fails(fs []Finding) []Finding {
	var out []Finding
	for _, f := range fs {
		if f.Fail {
			out = append(out, f)
		}
	}
	return out
}

// oneFail asserts exactly one failure, on the named object, whose text has want.
func oneFail(t *testing.T, fs []Finding, kind, name, want string) {
	t.Helper()
	got := fails(fs)
	if len(got) != 1 || got[0].Kind != kind || got[0].Name != name || !strings.Contains(got[0].What, want) {
		t.Fatalf("failures = %+v, want one on %s %s containing %q", got, kind, name, want)
	}
}

func TestCheck_GoodPasses(t *testing.T) {
	if got := fails(checkDir(t, "good")); len(got) != 0 {
		t.Fatalf("failures = %+v", got)
	}
}

func TestCheck_GuestIPChanged(t *testing.T) {
	oneFail(t, checkDir(t, "guestip"), "VPCVirtualMachine", "vm1", "ipConfig of network n2 differs")
}

func TestCheck_LocalNetAutoRefused(t *testing.T) {
	oneFail(t, checkDir(t, "auto"), "VPCVirtualMachine", "vm1", "uses an automatic address on LocalNet network vm-net; use mode static")
}

func TestCheck_Layer2GatewayAddressChanged(t *testing.T) {
	oneFail(t, checkDir(t, "l2addr"), "VPCNetworkGateway", "gw1", "address of network app-l2 differs")
}

func TestCheck_VLANChanged(t *testing.T) {
	oneFail(t, checkDir(t, "vlan"), "ClusterUserDefinedNetwork", "vm-net", "VLAN differs")
}

func TestCheck_SitesNotMirrored(t *testing.T) {
	got := fails(checkDir(t, "sites"))
	if len(got) != 2 {
		t.Fatalf("failures = %+v, want 2", got)
	}
	var both, conns bool
	for _, f := range got {
		both = both || strings.Contains(f.What, "both sites are Active")
		conns = conns || strings.Contains(f.What, "connection IDs do not mirror")
	}
	if !both || !conns {
		t.Fatalf("failures = %+v", got)
	}
}

func TestCheck_SharedCIDRNotInSharedPrefixes(t *testing.T) {
	oneFail(t, checkDir(t, "shared"), "ClusterUserDefinedNetwork", "vm-net", "10.254.10.0/24 is held at both sites but is not in sharedPrefixes")
}

func TestCheck_OnlyInOneSiteWarns(t *testing.T) {
	fs := checkDir(t, "onlyone")
	if len(fails(fs)) != 0 {
		t.Fatalf("failures = %+v", fails(fs))
	}
	var warned bool
	for _, f := range fs {
		warned = warned || (!f.Fail && f.Name == "gw2" && f.What == "only in prod")
	}
	if !warned {
		t.Fatalf("findings = %+v, want a warning for gw2", fs)
	}
}

func TestMain_ExitCodes(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "sitecheck")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	code := func(args ...string) int {
		err := exec.Command(bin, args...).Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		if err != nil {
			t.Fatal(err)
		}
		return 0
	}
	if c := code("prod=testdata/good/prod.yaml", "dr=testdata/good/dr.yaml"); c != 0 {
		t.Errorf("good: exit %d, want 0", c)
	}
	if c := code("prod=testdata/guestip/prod.yaml", "dr=testdata/guestip/dr.yaml"); c != 1 {
		t.Errorf("guestip: exit %d, want 1", c)
	}
	if c := code("prod=testdata/good/prod.yaml"); c != 2 {
		t.Errorf("one argument: exit %d, want 2", c)
	}
}

// Minor 5: a LocalNet network held at both sites with no cidr annotation cannot
// be checked against sharedPrefixes, so it fails.
func TestCheck_LocalNetWithoutCIDRFails(t *testing.T) {
	oneFail(t, checkDir(t, "nocidr"), "ClusterUserDefinedNetwork", "vm-net", "has no vpc.rovs.ibm.com/cidr annotation")
}
