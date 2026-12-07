package vpcvm

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/idcheck"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/finalizers"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const vvmFinalizer = "vpc.rovs.ibm.com/vvm-protection"

// kubevirtVMGVK is the GroupVersionKind for kubevirt.io/v1 VirtualMachine.
var kubevirtVMGVK = schema.GroupVersionKind{
	Group:   "kubevirt.io",
	Version: "v1",
	Kind:    "VirtualMachine",
}

// Reconciler reconciles VPCVirtualMachine objects.
type Reconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder
	VPC      vpc.Client
	// IDs checks the VPC IDs a spec names. nil skips the checks; main.go must set it.
	IDs       *idcheck.Checker
	ClusterID string
	// VPCID is the VPC the firewall's security groups live in. Empty skips the
	// firewall group lookup.
	VPCID string
	Zone  string
	Mode      rovs.ClusterMode
	// DNSServers are the resolver addresses injected into each LocalNet guest's
	// cloud-init. LocalNet runs with IPAM disabled, so without them the guest
	// boots with an empty resolver: IP traffic works, name resolution does not.
	// Resolved once at startup from VPC_DNS_SERVERS or the VPC's own resolver.
	DNSServers      []string
	NetworkResolver func(ctx context.Context, ref, namespace string) (network.ResolvedNetwork, error)
	BMServerPicker  func(ctx context.Context) (string, error)
	// Tenants decides whether a tenant's namespace may hold this VM. nil skips
	// the check, as does a namespace that belongs to no tenant.
	Tenants *tenant.Admitter
}

// withFirewallGroup returns the security groups for a new VNI: the ones the
// spec names, plus the firewall's group for the network when it has one that a
// new VM may carry. With no groups named, the firewall group stands alone,
// because the VPC default group would allow more than the firewall does.
//
// When a rule that asks for the VPC layer applies to the network, the VNI waits
// for the group: the firewall builds it only after it sees this VM, and it does
// not add the group to a VNI that already exists. wait then says what the VNI waits for.
func (r *Reconciler) withFirewallGroup(ctx context.Context, n v1alpha1.VPCVMNetwork) (sgs []string, wait string, err error) {
	if r.VPC == nil || r.VPCID == "" {
		return n.SecurityGroups, "", nil
	}
	want, err := r.wantedPerimeter(ctx, n.CUDNRef)
	if err != nil {
		return nil, "", err
	}
	if want != nil && (want.Open || want.NoVPC) {
		return n.SecurityGroups, "", nil
	}
	groups, err := r.VPC.ListSecurityGroups(ctx, r.VPCID)
	if err != nil {
		return nil, "", fmt.Errorf("find the firewall security group for %s: %w", n.CUDNRef, err)
	}
	name := firewall.PerimeterGroupName(r.ClusterID, n.CUDNRef)
	for _, g := range groups {
		if g.Name != name {
			continue
		}
		rules, err := r.VPC.ListSecurityGroupRules(ctx, g.ID)
		if err != nil {
			return nil, "", fmt.Errorf("read the rules of firewall security group %s: %w", name, err)
		}
		switch {
		case want != nil && !firewall.Covers(rules, want.Rules):
			return nil, fmt.Sprintf("waiting for the firewall to add this VM's rules to security group %s", name), nil
		case want == nil && !firewall.AttachableGroup(rules):
			return n.SecurityGroups, "", nil
		}
		return append(append([]string(nil), n.SecurityGroups...), g.ID), "", nil
	}
	if want != nil {
		return nil, fmt.Sprintf("waiting for the firewall to create security group %s", name), nil
	}
	return n.SecurityGroups, "", nil
}

// specChanged reports whether the spec changed since the last pass wrote the
// Ready condition.
func specChanged(vvm *v1alpha1.VPCVirtualMachine) bool {
	c := apimeta.FindStatusCondition(vvm.Status.Conditions, "Ready")
	return c == nil || c.ObservedGeneration != vvm.Generation
}

// followSecurityGroups sets the child VNI's groups to what the spec and the
// firewall now ask for; the VNI reconciler applies them to the VPC VNI. While
// the firewall is still building its group, the VNI keeps the groups it has and
// waiting is true, so the caller retries without marking the change seen. An
// empty list means the VPC default group, as it does when the VNI is created.
func (r *Reconciler) followSecurityGroups(ctx context.Context, vni *v1alpha1.VirtualNetworkInterface, n v1alpha1.VPCVMNetwork) (waiting bool, err error) {
	want, wait, err := r.withFirewallGroup(ctx, n)
	if err != nil || wait != "" {
		return wait != "", err
	}
	if len(want) == 0 {
		if r.VPC == nil || r.VPCID == "" {
			return false, nil
		}
		vpcs, ok := r.VPC.(interface {
			GetVPC(ctx context.Context, vpcID string) (*vpc.VPC, error)
		})
		if !ok {
			return false, fmt.Errorf("find the VPC default security group: the VPC client cannot read the VPC")
		}
		v, err := vpcs.GetVPC(ctx, r.VPCID)
		if err != nil {
			return false, fmt.Errorf("find the VPC default security group: %w", err)
		}
		want = []string{v.DefaultSGID}
	}
	if slices.Equal(want, vni.Spec.SecurityGroupIDs) {
		return false, nil
	}
	// Patch, not update: the VNI's status changes often, and an update that
	// carries an older version keeps losing the race.
	patch := client.MergeFrom(vni.DeepCopy())
	vni.Spec.SecurityGroupIDs = want
	return false, r.Patch(ctx, vni, patch)
}

// wantedPerimeter is the security group the firewall wants on the network, as
// its own pass computes it, or nil when no rule there asks for the VPC layer.
// For a network that cannot carry a group, the Perimeter is marked NoVPC.
func (r *Reconciler) wantedPerimeter(ctx context.Context, network string) (*firewall.Perimeter, error) {
	var policies v1alpha1.FirewallPolicyList
	if err := r.List(ctx, &policies); err != nil {
		return nil, fmt.Errorf("list firewall policies: %w", err)
	}
	if len(policies.Items) == 0 {
		return nil, nil
	}
	var groups v1alpha1.WorkloadGroupList
	if err := r.List(ctx, &groups); err != nil {
		return nil, fmt.Errorf("list workload groups: %w", err)
	}
	var vms v1alpha1.VPCVirtualMachineList
	if err := r.List(ctx, &vms); err != nil {
		return nil, fmt.Errorf("list VMs: %w", err)
	}
	kinds, err := firewall.LoadNetworkKinds(ctx, r)
	if err != nil {
		return nil, fmt.Errorf("read network kinds: %w", err)
	}
	// Only a LocalNet network reaches here, and this reconciler has already
	// resolved it as one. So if the kinds do not list it, it is a LocalNet:
	// a VM must never skip the wait for its group because a kind was unreadable.
	if _, ok := kinds[network]; !ok {
		kinds[network] = "LocalNet"
	}
	workloads := firewall.WorkloadsFromVPCVMs(vms.Items)
	plan := firewall.NewPlan(groups.Items, policies.Items, workloads)
	for _, p := range firewall.CompilePerimeter(r.ClusterID, plan.Valid, plan.Resolved, workloads, kinds) {
		if p.Network == network {
			return &p, nil
		}
	}
	return nil, nil
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	vvm := &v1alpha1.VPCVirtualMachine{}
	if err := r.Get(ctx, req.NamespacedName, vvm); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	if !vvm.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, vvm)
	}
	if err := finalizers.EnsureAdded(ctx, r.Client, vvm, vvmFinalizer); err != nil {
		return ctrl.Result{}, err
	}

	// Check every ID the spec names before anything is created. A VM that
	// already runs and now breaks a rule keeps running: only the phase changes.
	if err := r.checkIDs(ctx, vvm); err != nil {
		if idcheck.IsRefused(err) {
			if r.Recorder != nil {
				r.Recorder.Eventf(vvm, "Warning", "RefusedReference", "%s", err.Error())
			}
			return r.setPhaseReason(ctx, vvm, "Failed", "RefusedReference", err.Error())
		}
		if _, uerr := r.setPhase(ctx, vvm, "Pending", err.Error()); uerr != nil {
			return ctrl.Result{}, uerr
		}
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	// Ensure one owned child VNI per LocalNet network; generate a MAC for Layer2.
	// topoByNetwork and cidrByNetwork cache resolved values so the RYO binding and
	// FloatingIP loops below can reuse them without calling NetworkResolver again.
	topoByNetwork := make(map[string]string, len(vvm.Spec.Networks))
	cidrByNetwork := make(map[string]string, len(vvm.Spec.Networks))
	resolvedVLANIDs := make(map[string]int64, len(vvm.Spec.Networks))
	allSynced := true
	netStatus := make([]v1alpha1.VPCVMNetworkStatus, 0, len(vvm.Spec.Networks))

	// Resolve every network once, up front: the tenant check needs the
	// topologies before any child is created.
	resolved := make(map[string]network.ResolvedNetwork, len(vvm.Spec.Networks))
	topoByCUDN := make(map[string]string, len(vvm.Spec.Networks))
	for _, n := range vvm.Spec.Networks {
		rn, err := r.NetworkResolver(ctx, n.CUDNRef, vvm.Namespace)
		if err != nil {
			r.setPhase(ctx, vvm, "Failed", fmt.Sprintf("resolve network %q: %v", n.CUDNRef, err)) //nolint:errcheck
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		resolved[n.Name] = rn
		topoByCUDN[n.CUDNRef] = rn.Topology
	}
	if res, stop, err := r.admitTenant(ctx, vvm, topoByCUDN); stop || err != nil {
		return res, err
	}

	for _, n := range vvm.Spec.Networks {
		rn := resolved[n.Name]
		topoByNetwork[n.Name] = rn.Topology
		cidrByNetwork[n.Name] = rn.CIDR
		// Per-mode validation.
		if rn.Topology == "Layer2" {
			if n.FloatingIP {
				return r.setPhase(ctx, vvm, "Failed", "floating IP requires a LocalNet (VPC) network")
			}
			if len(n.SecurityGroups) > 0 {
				return r.setPhase(ctx, vvm, "Failed", "security groups require a LocalNet network")
			}
		}
		if n.IPConfig != nil && n.IPConfig.Mode == "static" && n.IPConfig.Address == "" {
			return r.setPhase(ctx, vvm, "Failed", "static IP mode requires an address")
		}
		if rn.Topology == "Layer2" && n.IPConfig != nil && n.IPConfig.Mode == "static" && n.IPConfig.PrefixLength == 0 {
			return r.setPhase(ctx, vvm, "Failed", "static IP on a Layer2 network requires a prefix length")
		}

		// Layer2: no VNI, no VLAN attachment, no FIP — generate/reuse a MAC and record status.
		if rn.Topology == "Layer2" {
			mac := existingMAC(vvm, n.Name)
			if mac == "" {
				mac = generateMAC()
			}
			st := v1alpha1.VPCVMNetworkStatus{Name: n.Name, MAC: mac, Attached: true}
			if n.IPConfig != nil && n.IPConfig.Mode == "static" {
				st.IP = n.IPConfig.Address
			}
			netStatus = append(netStatus, st)
			continue
		}

		// ---- LocalNet path (VNI create/lookup) ----
		subnetID := rn.SubnetID
		vlanID := rn.VLANID
		resolvedVLANIDs[n.Name] = vlanID
		vniName := fmt.Sprintf("%s-%s", vvm.Name, n.Name)
		vni := &v1alpha1.VirtualNetworkInterface{}
		err := r.Get(ctx, client.ObjectKey{Name: vniName, Namespace: vvm.Namespace}, vni)
		if errors.IsNotFound(err) {
			// The firewall group is decided here, when the VNI is made: the firewall
			// does not add it later. If it cannot be read, fail: a VNI made without
			// it would stay without it until the spec changes.
			securityGroups, wait, err := r.withFirewallGroup(ctx, n)
			if err != nil {
				return ctrl.Result{}, err
			}
			if wait != "" {
				return r.setPhase(ctx, vvm, "Provisioning", wait)
			}
			vni = &v1alpha1.VirtualNetworkInterface{
				ObjectMeta: metav1.ObjectMeta{
					Name:            vniName,
					Namespace:       vvm.Namespace,
					OwnerReferences: ownerRef(vvm),
				},
				Spec: v1alpha1.VNISpec{
					// SubnetRef is a required field on VirtualNetworkInterface (MinLength=1);
					// the VNI reconciler prefers SubnetID, so set both to the resolved id.
					SubnetRef: subnetID,
					SubnetID:  subnetID,
					VLANID:    vlanID,
					// RequestedIP pins the primary reserved IP for static mode; "" = auto.
					RequestedIP: requestedIPFor(n),
					// A VPCVirtualMachine's VNI is a single VM endpoint that uses the VNI's
					// own IP+MAC, so the VPC fabric must handle its L3 (routing, gateway,
					// DHCP): EnableInfrastructureNat=true. Spoofing is off — the VM never
					// sources traffic from other IPs. (These override the CRD defaults of
					// spoofing=true/NAT=false, which are for carrier/router VNIs, not VM
					// endpoints, and would leave the VM's IP unroutable.)
					EnableInfrastructureNat: true,
					AllowIPSpoofing:         false,
					SecurityGroupIDs:        securityGroups,
					ClusterID:               r.ClusterID,
					VMRef:                   &v1alpha1.VMReference{Namespace: vvm.Namespace, Name: vvm.Name},
				},
			}
			if err := r.Create(ctx, vni); err != nil {
				return ctrl.Result{}, err
			}
			logger.Info("Created child VNI", "vni", vniName)
			allSynced = false
			netStatus = append(netStatus, v1alpha1.VPCVMNetworkStatus{Name: n.Name, VNIName: vniName})
			continue
		} else if err != nil {
			return ctrl.Result{}, err
		}
		if specChanged(vvm) {
			waiting, err := r.followSecurityGroups(ctx, vni, n)
			if err != nil {
				return ctrl.Result{}, err
			}
			if waiting {
				// Leave the status alone so the next pass still sees the change.
				return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
			}
		}
		st := v1alpha1.VPCVMNetworkStatus{
			Name:     n.Name,
			VNIName:  vniName,
			MAC:      vni.Status.MACAddress,
			IP:       vni.Status.PrimaryIPv4,
			Attached: vni.Status.Attached,
		}
		// Preserve the attachment identity recorded at bind time — this loop
		// rebuilds status from the child CRs on every reconcile, while the bind
		// (which records the identity) only runs before the VM is generated.
		// Losing the IDs would downgrade teardown to the name-scan fallback.
		for _, prev := range vvm.Status.Networks {
			if prev.Name == n.Name {
				st.AttachmentID = prev.AttachmentID
				st.BMServerID = prev.BMServerID
				break
			}
		}
		// If a FloatingIP CR exists for this network with a provisioned address, report it.
		if n.FloatingIP {
			fipName := fmt.Sprintf("%s-%s-fip", vvm.Name, n.Name)
			fip := &v1alpha1.FloatingIP{}
			if err := r.Get(ctx, client.ObjectKey{Name: fipName, Namespace: vvm.Namespace}, fip); err == nil {
				st.FIPAddress = fip.Status.Address
			}
		}
		netStatus = append(netStatus, st)
		if vni.Status.SyncStatus != "Synced" || st.MAC == "" || st.IP == "" {
			allSynced = false
		}
	}

	vvm.Status.Networks = netStatus
	if !allSynced {
		return r.setPhase(ctx, vvm, "Provisioning", "waiting for VNIs to attach")
	}

	// RYO mode: bind each child VNI to the bare-metal server via a VLAN attachment.
	// Skip the RYO VLAN binding once the VM has been generated — the bind already
	// succeeded on the pass that generated it. This keeps re-reconciles idempotent.
	// Also skip when there are no LocalNet networks — pure-Layer2 VMs need no VLAN
	// attachment, so calling BMServerPicker for them is wrong and would set Failed.
	if r.Mode == rovs.ModeUnmanaged && vvm.Status.VirtualMachineName == "" && len(resolvedVLANIDs) > 0 {
		bmID, err := r.BMServerPicker(ctx)
		if err != nil {
			r.setPhase(ctx, vvm, "Failed", fmt.Sprintf("pick BM server: %v", err)) //nolint:errcheck
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		for _, n := range vvm.Spec.Networks {
			// Skip non-LocalNet networks — no VLAN attachment for Layer2.
			// Reuse vlanID resolved in the first loop — no second NetworkResolver call.
			if topoByNetwork[n.Name] != "LocalNet" {
				continue
			}
			vlanID := resolvedVLANIDs[n.Name]
			vniName := fmt.Sprintf("%s-%s", vvm.Name, n.Name)
			vni := &v1alpha1.VirtualNetworkInterface{}
			if err := r.Get(ctx, client.ObjectKey{Name: vniName, Namespace: vvm.Namespace}, vni); err != nil {
				r.setPhase(ctx, vvm, "Failed", fmt.Sprintf("get child VNI %q: %v", vniName, err)) //nolint:errcheck
				return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
			}
			attName := vvmAttachmentName(r.ClusterID, vvm.Namespace, vvm.Name, n.Name, vlanID)
			att, err := r.VPC.CreateVLANAttachmentForExistingVNI(ctx, vpc.CreateVLANAttachmentForExistingVNIOptions{
				BMServerID: bmID,
				Name:       attName,
				VLANID:     vlanID,
				VNIID:      vni.Status.VNIID,
			})
			if err != nil {
				// The VPC API reports an existing attachment variously ("already
				// attached", "already exists", "Multiple network interfaces with
				// name ... requested").
				lerr := strings.ToLower(err.Error())
				alreadyExists := strings.Contains(lerr, "already") ||
					strings.Contains(lerr, "multiple network interfaces with name")
				if !alreadyExists {
					r.setPhase(ctx, vvm, "Failed", fmt.Sprintf("create VLAN attachment for VNI %q: %v", vniName, err)) //nolint:errcheck
					return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
				}
				// The name is unique to this vvm (cluster + namespace + name +
				// network + VLAN), so a conflict is normally our own attachment
				// from an earlier interrupted reconcile. Adopt it only after
				// confirming an exact-name match on this server — blind tolerance
				// would leave no ID in status AND could claim another vvm's
				// attachment (different VNI).
				atts, lerr2 := r.VPC.ListVLANAttachments(ctx, bmID)
				if lerr2 != nil {
					r.setPhase(ctx, vvm, "Failed", fmt.Sprintf("attach VNI %q: name conflict, and listing attachments to adopt failed: %v", vniName, lerr2)) //nolint:errcheck
					return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
				}
				for _, a := range atts {
					if a.Name == attName {
						att = &vpc.VMAttachmentResult{AttachmentID: a.ID, BMServerID: bmID}
						break
					}
				}
				if att == nil {
					r.setPhase(ctx, vvm, "Failed", fmt.Sprintf("attach VNI %q: %v", vniName, err)) //nolint:errcheck
					return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
				}
			}
			// Record the attachment identity into the matching netStatus entry so
			// reconcileDelete can tear the attachment down by exact ID.
			for j := range netStatus {
				if netStatus[j].Name == n.Name {
					netStatus[j].AttachmentID = att.AttachmentID
					netStatus[j].BMServerID = att.BMServerID
					break
				}
			}
		}
		vvm.Status.Networks = netStatus
		// Persist immediately: a crash before the end-of-reconcile status update
		// must not leave live VPC attachments invisible to teardown's by-ID path.
		if err := r.Status().Update(ctx, vvm); err != nil {
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
	}

	// Ensure owned child FloatingIP CRs for networks that request a floating IP.
	// This is idempotent (Get-then-create) and does not block VM generation.
	// Failures are recorded per network so the final phase can report them
	// instead of declaring the VM Ready without its floating IP.
	fipErrs := map[string]error{}
	for _, n := range vvm.Spec.Networks {
		if !n.FloatingIP {
			continue
		}
		if topoByNetwork[n.Name] != "LocalNet" {
			continue
		}
		fipName := fmt.Sprintf("%s-%s-fip", vvm.Name, n.Name)
		existing := &v1alpha1.FloatingIP{}
		err := r.Get(ctx, client.ObjectKey{Name: fipName, Namespace: vvm.Namespace}, existing)
		if errors.IsNotFound(err) {
			vniName := fmt.Sprintf("%s-%s", vvm.Name, n.Name)
			vni := &v1alpha1.VirtualNetworkInterface{}
			if err2 := r.Get(ctx, client.ObjectKey{Name: vniName, Namespace: vvm.Namespace}, vni); err2 != nil {
				logger.Error(err2, "get child VNI for FIP", "vni", vniName)
				fipErrs[n.Name] = fmt.Errorf("get VNI %q: %w", vniName, err2)
				continue
			}
			fip := &v1alpha1.FloatingIP{
				ObjectMeta: metav1.ObjectMeta{
					Name:            fipName,
					Namespace:       vvm.Namespace,
					OwnerReferences: ownerRef(vvm),
				},
				Spec: v1alpha1.FloatingIPSpec{
					Zone:  r.Zone,
					VNIID: vni.Status.VNIID,
				},
			}
			if err2 := r.Create(ctx, fip); err2 != nil && !errors.IsAlreadyExists(err2) {
				logger.Error(err2, "create FloatingIP CR", "fip", fipName)
				fipErrs[n.Name] = fmt.Errorf("create FloatingIP %q: %w", fipName, err2)
			} else {
				logger.Info("Created child FloatingIP", "fip", fipName)
			}
		} else if err != nil {
			logger.Error(err, "get FloatingIP CR", "fip", fipName)
			fipErrs[n.Name] = fmt.Errorf("get FloatingIP %q: %w", fipName, err)
		}
	}

	// Validate that each network's NetworkAttachmentDefinition (NAD) exists in the
	// VM's namespace. If a NAD is missing the generated VMI will silently stay
	// Pending with a Multus error; fail-fast here instead.
	nadGVK := schema.GroupVersionKind{Group: "k8s.cni.cncf.io", Version: "v1", Kind: "NetworkAttachmentDefinition"}
	for _, n := range vvm.Spec.Networks {
		nad := &unstructured.Unstructured{}
		nad.SetGroupVersionKind(nadGVK)
		if err := r.Get(ctx, client.ObjectKey{Name: n.CUDNRef, Namespace: vvm.Namespace}, nad); err != nil {
			if errors.IsNotFound(err) {
				r.setPhase(ctx, vvm, "Failed", fmt.Sprintf( //nolint:errcheck
					"NetworkAttachmentDefinition %q not found in namespace %q; the referenced CUDN must target this namespace",
					n.CUDNRef, vvm.Namespace,
				))
				return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
			}
			// Any other error (transient / RBAC): log and proceed — do not block.
			logger.Error(err, "get NetworkAttachmentDefinition", "nad", n.CUDNRef, "namespace", vvm.Namespace)
		}
	}

	// All LocalNet VNIs are Synced — build the owned KubeVirt VirtualMachine.
	// Populate prefix/gateway per topology so BuildVM can inject correct cloud-init.
	macIPByNetwork := make(map[string]NetMACIP, len(netStatus))
	for _, ns := range netStatus {
		// Neither topology gives the guest DHCP-supplied DNS, so the resolver is
		// set statically for both. cloud-init only writes an interface block when
		// the IP and MAC are known, so this never lands on a half-configured NIC.
		mi := NetMACIP{MAC: ns.MAC, IP: ns.IP, Nameservers: r.DNSServers}
		n := networkByName(vvm, ns.Name)
		switch topoByNetwork[ns.Name] {
		case "LocalNet":
			// Derive prefix + gateway from the VPC subnet CIDR (network address + 1).
			if cidr := cidrByNetwork[ns.Name]; cidr != "" {
				mi.PrefixLength, mi.Gateway = prefixAndGatewayFromCIDR(cidr)
			}
		case "Layer2":
			if n != nil && n.IPConfig != nil && n.IPConfig.Mode == "static" {
				mi.PrefixLength = n.IPConfig.PrefixLength
				mi.Gateway = n.IPConfig.Gateway
			}
		}
		macIPByNetwork[ns.Name] = mi
	}
	vm, err := BuildVM(vvm, macIPByNetwork)
	if err != nil {
		r.setPhase(ctx, vvm, "Failed", fmt.Sprintf("build VM: %v", err)) //nolint:errcheck
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}
	vm.SetGroupVersionKind(kubevirtVMGVK)

	// Create is idempotent, but AlreadyExists is only benign when the existing
	// VM is ours. Deleting a vvm and recreating it under the same name races
	// with garbage collection: the previous incarnation's VM is still
	// terminating, so Create fails with AlreadyExists. Reporting Ready there
	// leaves the vvm permanently Ready with no VM once GC catches up, because
	// nothing recreates it. Requeue instead and let the next pass create ours.
	if err := r.Create(ctx, vm); err != nil {
		if !errors.IsAlreadyExists(err) {
			r.setPhase(ctx, vvm, "Failed", fmt.Sprintf("create VM: %v", err)) //nolint:errcheck
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		owned, err := r.vmOwnedByThisVVM(ctx, vvm)
		if err != nil {
			return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
		}
		if !owned {
			logger.Info("A VirtualMachine of this name exists but belongs to a previous VPCVirtualMachine; waiting for it to be collected", "vm", vvm.Name)
			r.setPhase(ctx, vvm, "Provisioning", "waiting for the previous VirtualMachine to be garbage-collected") //nolint:errcheck
			return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
		}
	}
	logger.Info("KubeVirt VM created or already exists", "vm", vvm.Name)

	vvm.Status.VirtualMachineName = vvm.Name
	if pending := r.floatingIPsPending(ctx, vvm, topoByNetwork, fipErrs); pending != "" {
		return r.setPhase(ctx, vvm, "Provisioning", pending)
	}
	return r.setPhase(ctx, vvm, "Ready", "VM created")
}

// floatingIPsPending checks every requested LocalNet floating IP. It records
// each address that exists into vvm.Status.Networks and returns a message
// naming what is still missing (a create error, a failed sync, or no address
// yet), or "" when every requested floating IP has an address.
func (r *Reconciler) floatingIPsPending(ctx context.Context, vvm *v1alpha1.VPCVirtualMachine, topoByNetwork map[string]string, createErrs map[string]error) string {
	var pending []string
	for _, n := range vvm.Spec.Networks {
		if !n.FloatingIP || topoByNetwork[n.Name] != "LocalNet" {
			continue
		}
		if err := createErrs[n.Name]; err != nil {
			pending = append(pending, fmt.Sprintf("network %q: %v", n.Name, err))
			continue
		}
		fipName := fmt.Sprintf("%s-%s-fip", vvm.Name, n.Name)
		fip := &v1alpha1.FloatingIP{}
		if err := r.Get(ctx, client.ObjectKey{Name: fipName, Namespace: vvm.Namespace}, fip); err != nil {
			pending = append(pending, fmt.Sprintf("network %q: get FloatingIP %q: %v", n.Name, fipName, err))
			continue
		}
		if fip.Status.Address == "" {
			msg := fmt.Sprintf("network %q: waiting for floating IP %q to get an address", n.Name, fipName)
			if fip.Status.SyncStatus == "Failed" && fip.Status.Message != "" {
				msg += ": " + fip.Status.Message
			}
			pending = append(pending, msg)
			continue
		}
		for i := range vvm.Status.Networks {
			if vvm.Status.Networks[i].Name == n.Name {
				vvm.Status.Networks[i].FIPAddress = fip.Status.Address
			}
		}
	}
	return strings.Join(pending, "; ")
}

// vmOwnedByThisVVM reports whether the existing VirtualMachine of this name is
// owned by this vvm instance. A stale VM from a previous incarnation carries the
// old UID and is on its way out via garbage collection, so it must not be
// mistaken for ours.
func (r *Reconciler) vmOwnedByThisVVM(ctx context.Context, vvm *v1alpha1.VPCVirtualMachine) (bool, error) {
	existing := &unstructured.Unstructured{}
	existing.SetGroupVersionKind(kubevirtVMGVK)
	if err := r.Get(ctx, client.ObjectKey{Name: vvm.Name, Namespace: vvm.Namespace}, existing); err != nil {
		if errors.IsNotFound(err) {
			return false, nil // already collected — the next pass creates ours
		}
		return false, err
	}
	// A VM already being deleted is not usable even if the UID matches.
	if existing.GetDeletionTimestamp() != nil {
		return false, nil
	}
	for _, ref := range existing.GetOwnerReferences() {
		if ref.UID == vvm.UID {
			return true, nil
		}
	}
	return false, nil
}

// reconcileDelete deletes the generated KubeVirt VM (child VNIs cascade via ownerReferences)
// and removes the finalizer so the VPCVirtualMachine CR can be garbage-collected.
func (r *Reconciler) reconcileDelete(ctx context.Context, vvm *v1alpha1.VPCVirtualMachine) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	if vvm.Status.VirtualMachineName != "" {
		vm := &unstructured.Unstructured{}
		vm.SetGroupVersionKind(schema.GroupVersionKind{Group: "kubevirt.io", Version: "v1", Kind: "VirtualMachine"})
		vm.SetName(vvm.Status.VirtualMachineName)
		vm.SetNamespace(vvm.Namespace)
		if err := r.Delete(ctx, vm); err != nil && !errors.IsNotFound(err) {
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
	}

	// RYO mode: remove the VLAN attachments this vvm created on the bare-metal
	// server so the child VNIs are no longer in use and their finalizer-based
	// delete can proceed. The identity recorded in status at attach time is
	// authoritative — it targets the exact attachment on the exact server.
	// Networks without a recorded identity (legacy status, or a crash between
	// attach and persist) fall back to a strict name-form scan on the picked
	// server: exact deterministic forms only, never an open prefix that could
	// match another vvm ("vm" must never delete "vm-2"'s attachment).
	if r.Mode == rovs.ModeUnmanaged {
		recorded := map[string]bool{}
		for _, ns := range vvm.Status.Networks {
			if ns.AttachmentID == "" || ns.BMServerID == "" {
				continue
			}
			if err := r.VPC.DeleteVLANAttachment(ctx, ns.BMServerID, ns.AttachmentID); err != nil && !vpc.IsNotFoundError(err) {
				logger.Error(err, "delete VLAN attachment", "bmServerID", ns.BMServerID, "attachmentID", ns.AttachmentID)
				return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
			}
			logger.Info("Deleted RYO VLAN attachment", "network", ns.Name, "attachmentID", ns.AttachmentID)
			recorded[ns.Name] = true
		}

		var unrecorded []string
		for _, n := range vvm.Spec.Networks {
			if !recorded[n.Name] {
				unrecorded = append(unrecorded, n.Name)
			}
		}
		if len(unrecorded) > 0 {
			bmID, err := r.BMServerPicker(ctx)
			if err != nil {
				logger.Error(err, "pick BM server for teardown")
				return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
			}
			atts, err := r.VPC.ListVLANAttachments(ctx, bmID)
			if err != nil {
				logger.Error(err, "list VLAN attachments for teardown", "bmServerID", bmID)
				return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
			}
			for _, a := range atts {
				matched := false
				for _, netName := range unrecorded {
					if matchesVVMAttachmentName(a.Name, r.ClusterID, vvm.Namespace, vvm.Name, netName) {
						matched = true
						break
					}
				}
				if !matched {
					continue
				}
				if err := r.VPC.DeleteVLANAttachment(ctx, bmID, a.ID); err != nil && !vpc.IsNotFoundError(err) {
					logger.Error(err, "delete VLAN attachment", "bmServerID", bmID, "name", a.Name)
					return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
				}
				logger.Info("Deleted RYO VLAN attachment (name scan)", "name", a.Name)
			}
		}
	}

	return ctrl.Result{}, finalizers.EnsureRemoved(ctx, r.Client, vvm, vvmFinalizer)
}

// vvmAttachmentName returns the deterministic VLAN attachment name for one of
// a vvm's networks. Cluster ID and namespace disambiguate same-named vvms so a
// name conflict can safely be treated as our own earlier attachment.
func vvmAttachmentName(clusterID, namespace, name, networkName string, vlanID int64) string {
	return network.TruncateVPCName(fmt.Sprintf("vvm-%s-%s-%s-%s-vlan%d", clusterID, namespace, name, networkName, vlanID))
}

// matchesVVMAttachmentName reports whether attName is one of this vvm
// network's deterministic name forms: the current
// "vvm-<cluster>-<ns>-<name>-<network>-vlan<id>" or the legacy
// "vvm-<name>-<network>-vlan<id>". The VLAN suffix must be all digits — an
// open prefix match would also delete attachments of vvms whose name merely
// starts with this vvm's name.
func matchesVVMAttachmentName(attName, clusterID, namespace, name, networkName string) bool {
	for _, prefix := range []string{
		fmt.Sprintf("vvm-%s-%s-%s-%s-vlan", clusterID, namespace, name, networkName),
		fmt.Sprintf("vvm-%s-%s-vlan", name, networkName), // legacy pre-identity form
	} {
		rest, ok := strings.CutPrefix(attName, prefix)
		if ok && rest != "" && isAllDigits(rest) {
			return true
		}
	}
	return false
}

func isAllDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// checkIDs requires every network's security groups to be in this cluster's
// VPC. It is a no-op when no checker is configured.
func (r *Reconciler) checkIDs(ctx context.Context, vvm *v1alpha1.VPCVirtualMachine) error {
	if r.IDs == nil {
		return nil
	}
	for i, n := range vvm.Spec.Networks {
		field := fmt.Sprintf("spec.networks[%d].securityGroups", i)
		if err := idcheck.Wrap(field, r.IDs.SecurityGroupsInVPC(ctx, field, n.SecurityGroups)); err != nil {
			return err
		}
	}
	return nil
}

func (r *Reconciler) setPhase(ctx context.Context, vvm *v1alpha1.VPCVirtualMachine, phase, msg string) (ctrl.Result, error) {
	return r.setPhaseReason(ctx, vvm, phase, phase, msg)
}

// setPhaseReason is setPhase with a Ready condition reason other than the phase.
func (r *Reconciler) setPhaseReason(ctx context.Context, vvm *v1alpha1.VPCVirtualMachine, phase, reason, msg string) (ctrl.Result, error) {
	vvm.Status.Phase = phase
	condStatus := metav1.ConditionFalse
	if phase == "Ready" {
		condStatus = metav1.ConditionTrue
	}
	apimeta.SetStatusCondition(&vvm.Status.Conditions, metav1.Condition{
		Type:               "Ready",
		Status:             condStatus,
		Reason:             reason,
		Message:            msg,
		ObservedGeneration: vvm.Generation,
	})
	if err := r.Status().Update(ctx, vvm); err != nil {
		return ctrl.Result{}, err
	}
	if phase == "Provisioning" {
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}
	return ctrl.Result{}, nil
}

func ownerRef(vvm *v1alpha1.VPCVirtualMachine) []metav1.OwnerReference {
	t := true
	return []metav1.OwnerReference{{
		APIVersion:         "vpc.rovs.ibm.com/v1alpha1",
		Kind:               "VPCVirtualMachine",
		Name:               vvm.Name,
		UID:                vvm.UID,
		Controller:         &t,
		BlockOwnerDeletion: &t,
	}}
}

// requestedIPFor returns the static address for a network, or "" for auto.
func requestedIPFor(n v1alpha1.VPCVMNetwork) string {
	if n.IPConfig != nil && n.IPConfig.Mode == "static" {
		return n.IPConfig.Address
	}
	return ""
}

// existingMAC returns the MAC already recorded for a network in status, or "".
func existingMAC(vvm *v1alpha1.VPCVirtualMachine, name string) string {
	for _, s := range vvm.Status.Networks {
		if s.Name == name {
			return s.MAC
		}
	}
	return ""
}

// networkByName returns a pointer to the VPCVMNetwork with the given name, or nil.
func networkByName(vvm *v1alpha1.VPCVirtualMachine, name string) *v1alpha1.VPCVMNetwork {
	for i := range vvm.Spec.Networks {
		if vvm.Spec.Networks[i].Name == name {
			return &vvm.Spec.Networks[i]
		}
	}
	return nil
}

// SetupWithManager registers this reconciler with the controller manager.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.Recorder = mgr.GetEventRecorderFor("vpcvm-controller")
	// Watch the generated VM too: without this, a VM deleted out of band (or
	// collected after a delete/recreate race) is never noticed and the vvm sits
	// Ready with nothing running.
	ownedVM := &unstructured.Unstructured{}
	ownedVM.SetGroupVersionKind(kubevirtVMGVK)

	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.VPCVirtualMachine{}).
		Owns(&v1alpha1.VirtualNetworkInterface{}).
		Owns(&v1alpha1.FloatingIP{}).
		Owns(ownedVM).
		Watches(&v1alpha1.Tenant{}, handler.EnqueueRequestsFromMapFunc(r.vmsOfTenant)).
		Complete(r)
}

// tenantRetry is how long a VM waits when a quota or account limit refuses it.
// A change to any Tenant wakes it sooner.
const tenantRetry = 5 * time.Minute

// admitTenant asks the tenant that owns the VM's namespace whether the VM may
// hold what it wants. The bool is true when the caller must stop. A VM that
// already runs and is now refused keeps running: only its phase changes.
func (r *Reconciler) admitTenant(ctx context.Context, vvm *v1alpha1.VPCVirtualMachine, topo map[string]string) (ctrl.Result, bool, error) {
	if r.Tenants == nil {
		return ctrl.Result{}, false, nil
	}
	want, uses := tenant.WantVM(vvm, topo)
	held := tenant.HeldVM(vvm)
	holds := held != nil
	grant, err := r.Tenants.Admit(ctx, tenant.Request{
		Object: vvm, Current: vvm.Status.Tenant, Want: want, Uses: uses, Held: held,
	})
	if refusal, ok := tenant.AsRefusal(err); ok {
		if grant != nil {
			vvm.Status.Tenant = grant // what it already holds still counts
		}
		if r.Recorder != nil {
			r.Recorder.Eventf(vvm, "Warning", refusal.Reason, "%s", refusal.Message)
		}
		if refusal.Waits() {
			res, serr := r.setPhaseReason(ctx, vvm, "Pending", refusal.Reason, refusal.Message)
			res.RequeueAfter = tenantRetry
			return res, true, serr
		}
		msg := refusal.Message
		if holds {
			msg = "no longer allowed: " + msg
		}
		res, serr := r.setPhaseReason(ctx, vvm, "Failed", refusal.Reason, msg)
		return res, true, serr
	}
	if err != nil {
		return ctrl.Result{}, true, err
	}
	if grant != nil && (vvm.Status.Tenant == nil || *vvm.Status.Tenant != *grant) {
		vvm.Status.Tenant = grant
		if err := r.Status().Update(ctx, vvm); err != nil {
			return ctrl.Result{}, true, err
		}
	}
	return ctrl.Result{}, false, nil
}

// vmsOfTenant wakes every VM in the namespaces a Tenant lists.
func (r *Reconciler) vmsOfTenant(ctx context.Context, obj client.Object) []reconcile.Request {
	t, ok := obj.(*v1alpha1.Tenant)
	if !ok {
		return nil
	}
	var out []reconcile.Request
	for _, ns := range t.Spec.Namespaces {
		var vms v1alpha1.VPCVirtualMachineList
		if err := r.List(ctx, &vms, client.InNamespace(ns)); err != nil {
			continue
		}
		for _, vm := range vms.Items {
			out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: vm.Namespace, Name: vm.Name}})
		}
	}
	return out
}
