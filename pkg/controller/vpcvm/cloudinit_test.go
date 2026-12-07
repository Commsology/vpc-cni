package vpcvm

import (
	"strings"
	"testing"
)

func extractNetworkData(t *testing.T, vm map[string]interface{}) string {
	t.Helper()
	volumes, _ := getNestedSlice(vm, "spec", "template", "spec", "volumes")
	for _, vol := range volumes {
		volMap, ok := vol.(map[string]interface{})
		if !ok {
			continue
		}
		if ci, ok := volMap["cloudInitNoCloud"].(map[string]interface{}); ok {
			nd, ok := ci["networkData"].(string)
			if !ok {
				t.Fatal("networkData not set or not a string")
			}
			return nd
		}
	}
	t.Fatal("cloudinitdisk volume not found")
	return ""
}

func cloudinitVM() map[string]interface{} {
	return map[string]interface{}{
		"spec": map[string]interface{}{
			"template": map[string]interface{}{
				"spec": map[string]interface{}{
					"volumes": []interface{}{
						map[string]interface{}{
							"name":             "cloudinitdisk",
							"cloudInitNoCloud": map[string]interface{}{"userData": "#cloud-config\n"},
						},
					},
				},
			},
		},
	}
}

// LocalNet CUDNs run with IPAM disabled, so the guest gets no DHCP and IBM's
// own docs make static DNS configuration the caller's responsibility. Without a
// nameservers block the guest boots with an empty resolver and every lookup by
// hostname fails, while IP traffic keeps working — so the breakage is silent.
func TestInjectCloudInitNetwork_EmitsNameservers(t *testing.T) {
	vm := cloudinitVM()

	InjectCloudInitNetwork(vm, []CloudInitIP{{
		IP: "172.22.194.4", MAC: "02:00:01:C9:59:78", Name: "vpcnet",
		PrefixLength: 26, Gateway: "172.22.194.1",
		Nameservers:  []string{"161.26.0.7", "161.26.0.8"},
	}})

	networkData := extractNetworkData(t, vm)
	want := "    nameservers:\n      addresses:\n        - 161.26.0.7\n        - 161.26.0.8\n"
	if !strings.Contains(networkData, want) {
		t.Errorf("networkData missing nameservers block.\nwant:\n%s\ngot:\n%s", want, networkData)
	}
}

// No known servers must leave the block out entirely rather than emit an empty
// one — a malformed nameservers key makes cloud-init drop the whole interface
// config, which would take the IP and default route down with it.
func TestInjectCloudInitNetwork_OmitsNameserversWhenUnknown(t *testing.T) {
	vm := cloudinitVM()

	InjectCloudInitNetwork(vm, []CloudInitIP{{
		IP: "172.22.194.4", MAC: "02:00:01:C9:59:78", Name: "vpcnet",
		PrefixLength: 26, Gateway: "172.22.194.1",
	}})

	networkData := extractNetworkData(t, vm)
	if strings.Contains(networkData, "nameservers") {
		t.Errorf("expected no nameservers block, got:\n%s", networkData)
	}
}

func TestInjectCloudInitNetwork(t *testing.T) {
	vm := cloudinitVM()

	entries := []CloudInitIP{
		{IP: "10.0.0.5", MAC: "02:00:01:AA:BB:CC", Name: "blue", Gateway: "10.0.0.1"},
	}

	InjectCloudInitNetwork(vm, entries)

	networkData := extractNetworkData(t, vm)
	if networkData == "" {
		t.Error("networkData is empty")
	}
	// Verify it contains the MAC (lowercased) and IP
	if !strings.Contains(networkData, "02:00:01:aa:bb:cc") {
		t.Errorf("networkData missing lowercased MAC, got:\n%s", networkData)
	}
	if !strings.Contains(networkData, "10.0.0.5/24") {
		t.Errorf("networkData missing IP/prefix, got:\n%s", networkData)
	}
	// Default route should appear when Gateway is set
	if !strings.Contains(networkData, "0.0.0.0/0") {
		t.Errorf("networkData missing default route, got:\n%s", networkData)
	}
}

func TestInjectCloudInitNetwork_HonorsPrefixAndGateway(t *testing.T) {
	vm := cloudinitVM()
	InjectCloudInitNetwork(vm, []CloudInitIP{{
		IP: "192.168.10.20", MAC: "02:00:00:00:00:0a", Name: "nrt", PrefixLength: 25, Gateway: "192.168.10.1",
	}})
	nd := extractNetworkData(t, vm)
	if !strings.Contains(nd, "192.168.10.20/25") {
		t.Fatalf("want /25 address, got:\n%s", nd)
	}
	if !strings.Contains(nd, "via: 192.168.10.1") {
		t.Fatalf("want explicit gateway, got:\n%s", nd)
	}
}

func TestInjectCloudInitNetwork_DefaultsPrefix24NoGateway(t *testing.T) {
	vm := cloudinitVM()
	InjectCloudInitNetwork(vm, []CloudInitIP{{IP: "10.0.0.5", MAC: "02:00:00:00:00:0b", Name: "n"}})
	nd := extractNetworkData(t, vm)
	if !strings.Contains(nd, "10.0.0.5/24") {
		t.Fatalf("want default /24, got:\n%s", nd)
	}
	if strings.Contains(nd, "routes:") {
		t.Fatalf("want no route when Gateway empty, got:\n%s", nd)
	}
}
