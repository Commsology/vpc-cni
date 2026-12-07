package vpcvm

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// The resolver addresses the reconciler discovered must reach the guest's
// cloud-init, otherwise the VM boots with an empty resolver.
func TestBuildVM_InjectsNameservers(t *testing.T) {
	tmpl := []byte(`{"template":{"spec":{"domain":{"devices":{"interfaces":[]}},"networks":[],` +
		`"volumes":[{"name":"cloudinitdisk","cloudInitNoCloud":{"userData":"#cloud-config\n"}}]}}}`)
	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			VirtualMachineTemplate: runtime.RawExtension{Raw: tmpl},
			Networks:               []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan310"}},
		},
	}

	vm, err := BuildVM(vvm, map[string]NetMACIP{"blue": {
		MAC: "02:00:01:aa:bb:cc", IP: "172.22.194.4",
		PrefixLength: 26, Gateway: "172.22.194.1",
		Nameservers: []string{"161.26.0.7", "161.26.0.8"},
	}})
	if err != nil {
		t.Fatalf("BuildVM: %v", err)
	}

	networkData := extractNetworkData(t, vm.Object)
	for _, want := range []string{"nameservers:", "161.26.0.7", "161.26.0.8"} {
		if !strings.Contains(networkData, want) {
			t.Errorf("networkData missing %q, got:\n%s", want, networkData)
		}
	}
}

// virtualMachineTemplate holds the VirtualMachine *spec*, but a full VM object
// is the natural thing to paste in. BuildVM uses the field verbatim as the
// spec, so nesting one buries runStrategy at spec.spec.runStrategy and KubeVirt
// rejects the VM with "RunStrategy must be specified" — an error that points at
// the wrong problem entirely. Catch it here with a message that names the fix.
func TestBuildVM_RejectsFullVirtualMachineObject(t *testing.T) {
	tmpl := []byte(`{"apiVersion":"kubevirt.io/v1","kind":"VirtualMachine",` +
		`"metadata":{"name":"web01"},"spec":{"runStrategy":"Always","template":{"spec":{}}}}`)
	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			VirtualMachineTemplate: runtime.RawExtension{Raw: tmpl},
			Networks:               []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan310"}},
		},
	}

	_, err := BuildVM(vvm, map[string]NetMACIP{"blue": {MAC: "02:00:01:aa:bb:cc", IP: "10.0.0.5"}})
	if err == nil {
		t.Fatal("expected an error for a full VirtualMachine object, got nil")
	}
	for _, want := range []string{"virtualMachineTemplate", "spec"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q should mention %q", err, want)
		}
	}
}

func TestBuildVM_InjectsMACAndOwner(t *testing.T) {
	tmpl := []byte(`{"running":false,"template":{"spec":{"domain":{"devices":{"interfaces":[]},"resources":{"requests":{"memory":"2Gi"}}},"networks":[]}}}`)
	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			VirtualMachineTemplate: runtime.RawExtension{Raw: tmpl},
			Networks:               []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250"}},
		},
	}
	vm, err := BuildVM(vvm, map[string]NetMACIP{"blue": {MAC: "02:00:01:aa:bb:cc", IP: "172.22.192.10"}})
	if err != nil {
		t.Fatalf("BuildVM: %v", err)
	}
	if vm.GetName() != "web01" || vm.GetKind() != "VirtualMachine" {
		t.Errorf("unexpected VM meta: %s/%s", vm.GetKind(), vm.GetName())
	}
	if len(vm.GetOwnerReferences()) != 1 || vm.GetOwnerReferences()[0].Kind != "VPCVirtualMachine" {
		t.Errorf("VM must be owned by the vvm")
	}
	ifaces, _, _ := unstructured.NestedSlice(vm.Object, "spec", "template", "spec", "domain", "devices", "interfaces")
	if len(ifaces) != 1 || ifaces[0].(map[string]interface{})["macAddress"] != "02:00:01:aa:bb:cc" {
		t.Errorf("expected one interface with injected MAC, got %v", ifaces)
	}
	if ifaces[0].(map[string]interface{})["name"] != "blue" {
		t.Errorf("expected interface name 'blue', got %v", ifaces[0].(map[string]interface{})["name"])
	}

	nets, _, _ := unstructured.NestedSlice(vm.Object, "spec", "template", "spec", "networks")
	if len(nets) != 1 {
		t.Fatalf("expected one network entry, got %d", len(nets))
	}
	netEntry := nets[0].(map[string]interface{})
	if netEntry["name"] != "blue" {
		t.Errorf("expected network name 'blue', got %v", netEntry["name"])
	}
	multus, _ := netEntry["multus"].(map[string]interface{})
	if multus == nil {
		t.Fatal("expected multus entry in network")
	}
	if multus["networkName"] != "vlan250" {
		t.Errorf("expected multus.networkName 'vlan250' (CUDNRef), got %v", multus["networkName"])
	}
}
