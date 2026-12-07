package networkgateway

import (
	"context"
	"fmt"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// vvmWith builds a VPCVirtualMachine whose spec attaches the named network
// (CUDN) and whose status carries the address the operator assigned.
func vvmWith(name, ns, cudn, mac, ip string) *v1alpha1.VPCVirtualMachine {
	return &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec:       v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{{Name: "nic0", CUDNRef: cudn}}},
		Status:     v1alpha1.VPCVirtualMachineStatus{Networks: []v1alpha1.VPCVMNetworkStatus{{Name: "nic0", MAC: mac, IP: ip}}},
	}
}

func bindingsClient(objs ...client.Object) client.Client {
	return fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(objs...).Build()
}

const (
	testCIDR   = "10.100.0.0/24"
	testRouter = "10.100.0.1"
)

func TestDiscoverBindings_FromStatus(t *testing.T) {
	c := bindingsClient(
		vvmWith("vm-b", "default", "app-net", "fa:16:3e:10:20:31", "10.100.0.51"),
		vvmWith("vm-a", "default", "app-net", "fa:16:3e:10:20:30", "10.100.0.50"),
	)
	good, rejected, err := discoverBindings(context.Background(), c, "default", "app-net", testCIDR, testRouter, nil)
	if err != nil || len(rejected) != 0 {
		t.Fatalf("err=%v rejected=%v", err, rejected)
	}
	want := []binding{
		{MAC: "fa:16:3e:10:20:30", IP: "10.100.0.50", Hostname: "vm-a"},
		{MAC: "fa:16:3e:10:20:31", IP: "10.100.0.51", Hostname: "vm-b"},
	}
	if fmt.Sprint(good) != fmt.Sprint(want) {
		t.Errorf("bindings (sorted by VM name, hostname = VM name)\n got: %v\nwant: %v", good, want)
	}
}

func TestDiscoverBindings_OtherNetworkAndNamespaceIgnored(t *testing.T) {
	c := bindingsClient(
		vvmWith("vm-other-net", "default", "different-net", "fa:16:3e:10:20:30", "10.100.0.50"),
		vvmWith("vm-other-ns", "team-b", "app-net", "fa:16:3e:10:20:31", "10.100.0.51"),
	)
	good, rejected, err := discoverBindings(context.Background(), c, "default", "app-net", testCIDR, testRouter, nil)
	if err != nil || len(good) != 0 || len(rejected) != 0 {
		t.Errorf("want nothing, got good=%v rejected=%v err=%v", good, rejected, err)
	}
}

func TestDiscoverBindings_EmptyIPSkippedWithoutRejection(t *testing.T) {
	for _, ip := range []string{"", "0.0.0.0"} {
		c := bindingsClient(vvmWith("vm-new", "default", "app-net", "fa:16:3e:10:20:30", ip))
		good, rejected, err := discoverBindings(context.Background(), c, "default", "app-net", testCIDR, testRouter, nil)
		if err != nil || len(good) != 0 || len(rejected) != 0 {
			t.Errorf("ip %q: an address not yet assigned is skipped quietly, got good=%v rejected=%v err=%v", ip, good, rejected, err)
		}
	}
}

func TestDiscoverBindings_Rejections(t *testing.T) {
	cases := []struct {
		name   string
		vms    []client.Object
		manual []v1alpha1.DHCPStaticReservation
		vm     string
		reason string
	}{
		{"outside the CIDR", []client.Object{vvmWith("vm-x", "default", "app-net", "fa:16:3e:10:20:30", "10.200.0.5")}, nil, "vm-x", "outside"},
		{"router address", []client.Object{vvmWith("vm-x", "default", "app-net", "fa:16:3e:10:20:30", testRouter)}, nil, "vm-x", "router"},
		{"bad MAC", []client.Object{vvmWith("vm-x", "default", "app-net", "zz", "10.100.0.50")}, nil, "vm-x", "mac"},
		{"duplicate MAC between VMs", []client.Object{
			vvmWith("vm-a", "default", "app-net", "fa:16:3e:10:20:30", "10.100.0.50"),
			vvmWith("vm-b", "default", "app-net", "fa:16:3e:10:20:30", "10.100.0.51"),
		}, nil, "vm-b", "duplicate"},
		{"duplicate IP between VMs", []client.Object{
			vvmWith("vm-a", "default", "app-net", "fa:16:3e:10:20:30", "10.100.0.50"),
			vvmWith("vm-b", "default", "app-net", "fa:16:3e:10:20:31", "10.100.0.50"),
		}, nil, "vm-b", "duplicate"},
		{"MAC already reserved manually", []client.Object{vvmWith("vm-x", "default", "app-net", "fa:16:3e:10:20:30", "10.100.0.60")},
			[]v1alpha1.DHCPStaticReservation{{MAC: "fa:16:3e:10:20:30", IP: "10.100.0.50"}}, "vm-x", "manual"},
		{"IP already reserved manually", []client.Object{vvmWith("vm-x", "default", "app-net", "fa:16:3e:10:20:99", "10.100.0.50")},
			[]v1alpha1.DHCPStaticReservation{{MAC: "fa:16:3e:10:20:30", IP: "10.100.0.50"}}, "vm-x", "manual"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			good, rejected, err := discoverBindings(context.Background(), bindingsClient(tc.vms...), "default", "app-net", testCIDR, testRouter, tc.manual)
			if err != nil {
				t.Fatal(err)
			}
			if len(rejected) != 1 || rejected[0].VM != tc.vm || !strings.Contains(strings.ToLower(rejected[0].Reason), tc.reason) {
				t.Errorf("want one rejection of %s mentioning %q, got %+v", tc.vm, tc.reason, rejected)
			}
			for _, b := range good {
				if b.Hostname == tc.vm {
					t.Errorf("rejected VM %s must not be bound", tc.vm)
				}
			}
		})
	}
}

func TestDiscoverBindings_OneBadVMDoesNotBlockTheOthers(t *testing.T) {
	c := bindingsClient(
		vvmWith("vm-bad", "default", "app-net", "fa:16:3e:10:20:30", "10.200.0.5"),
		vvmWith("vm-good", "default", "app-net", "fa:16:3e:10:20:31", "10.100.0.51"),
	)
	good, rejected, err := discoverBindings(context.Background(), c, "default", "app-net", testCIDR, testRouter, nil)
	if err != nil || len(good) != 1 || good[0].Hostname != "vm-good" || len(rejected) != 1 {
		t.Errorf("good=%v rejected=%v err=%v", good, rejected, err)
	}
}

func TestDiscoverBindings_ListErrorFailsTheReconcile(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(newTestScheme()).WithInterceptorFuncs(interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return fmt.Errorf("apiserver down")
		},
	}).Build()
	_, _, err := discoverBindings(context.Background(), c, "default", "app-net", testCIDR, testRouter, nil)
	if err == nil || !strings.Contains(err.Error(), "apiserver down") {
		t.Errorf("a list error must be returned, got %v", err)
	}
}

// The old source was an annotation any VM editor could write. It must not be read.
func TestDiscoverBindings_AnnotationIgnored(t *testing.T) {
	vm := vvmWith("vm-x", "default", "app-net", "", "")
	vm.Status.Networks = nil
	vm.Annotations = map[string]string{
		"vpc.rovs.ibm.com/network-interfaces": `[{"networkName":"app-net","macAddress":"fa:16:3e:10:20:30","reservedIp":"10.100.0.50"}]`,
	}
	good, rejected, err := discoverBindings(context.Background(), bindingsClient(vm), "default", "app-net", testCIDR, testRouter, nil)
	if err != nil || len(good) != 0 || len(rejected) != 0 {
		t.Errorf("annotation must be ignored, got good=%v rejected=%v err=%v", good, rejected, err)
	}
}
