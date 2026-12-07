package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// SecretKeyRef names a key of a Secret in the same namespace as the object.
type SecretKeyRef struct {
	// Name is the Secret's name.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// Key is the key of the Secret that holds the value.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Key string `json:"key"`
}

// VPNTranslate maps one local network to the address range the peer sees it as.
type VPNTranslate struct {
	// Local is the real CIDR on this side.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=18
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}/[0-9]{1,2}$`
	Local string `json:"local"`

	// Mapped is the CIDR the peer uses for Local.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=18
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}/[0-9]{1,2}$`
	Mapped string `json:"mapped"`
}

// VPNConnectionSpec is one tunnel to a peer site.
// +kubebuilder:validation:XValidation:rule="has(self.pskRef) != has(self.certRef)",message="set either pskRef or certRef"
// +kubebuilder:validation:XValidation:rule="!has(self.certRef) || (has(self.peerID) && has(self.peerCARef))",message="certRef needs peerID and peerCARef"
// +kubebuilder:validation:XValidation:rule="(!has(self.peerID) && !has(self.peerCARef)) || has(self.certRef)",message="peerID and peerCARef are for certRef"
type VPNConnectionSpec struct {
	// Name identifies the connection inside this VPCSiteVPN.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=40
	Name string `json:"name"`

	// Enabled false keeps the connection defined and brings it down: it is
	// administratively down and its routes are removed.
	// +kubebuilder:default=true
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// PeerAddress is the peer's public IP address or host name.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	PeerAddress string `json:"peerAddress"`

	// PeerNetworks are the CIDRs behind the peer. They must not overlap each
	// other or the local networks.
	// +kubebuilder:validation:MinItems=1
	PeerNetworks []string `json:"peerNetworks"`

	// PSKRef names the Secret key that holds the pre-shared key. The Secret must
	// carry the label vpc.rovs.ibm.com/psk=true; the operator reads no other.
	// Set either pskRef or certRef. Provider vpc needs pskRef.
	// +optional
	PSKRef *SecretKeyRef `json:"pskRef,omitempty"`

	// CertRef names a kubernetes.io/tls Secret (tls.crt, tls.key) that holds
	// this side's certificate and key, for provider gateway only. The Secret
	// must carry the label vpc.rovs.ibm.com/vpn-cert=true.
	// +optional
	// +kubebuilder:validation:MinLength=1
	CertRef string `json:"certRef,omitempty"`

	// PeerID is the identity the peer's certificate must carry: a DN such as
	// CN=peer.example.com or a host name. Needed with certRef.
	// +optional
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9 .,=@*_:/+-]+$`
	PeerID string `json:"peerID,omitempty"`

	// PeerCARef names a Secret with the key ca.crt: the CA that signed the
	// peer's certificate. Needed with certRef.
	// +optional
	// +kubebuilder:validation:MinLength=1
	PeerCARef string `json:"peerCARef,omitempty"`

	// Translate maps local networks to the ranges the peer sees them as, for
	// provider gateway only.
	// +optional
	// +kubebuilder:validation:MaxItems=16
	Translate []VPNTranslate `json:"translate,omitempty"`

	// IKE is the IKE (phase 1) crypto, for provider gateway only. Empty means
	// AES-256-GCM, SHA-256, groups 14 and 19.
	// +optional
	IKE *VPNIKECrypto `json:"ike,omitempty"`

	// ESP is the ESP (phase 2) crypto, for provider gateway only. Empty means
	// aes256gcm16-ecp256 and aes256gcm16-modp2048.
	// +optional
	ESP *VPNESPCrypto `json:"esp,omitempty"`

	// DPD sets dead peer detection, for provider gateway only. Absent means a
	// 10 s interval and a 30 s timeout.
	// +optional
	DPD *VPNDPD `json:"dpd,omitempty"`
}

// VPNIKECrypto is a list of IKE proposals, in order of preference, from a fixed list.
type VPNIKECrypto struct {
	// Proposals are tried in order.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=8
	// +kubebuilder:validation:items:Enum=aes128gcm16-prfsha256-modp2048;aes128gcm16-prfsha256-ecp256;aes128gcm16-prfsha256-ecp384;aes128gcm16-prfsha256-ecp521;aes128gcm16-prfsha256-curve25519;aes128gcm16-prfsha384-modp2048;aes128gcm16-prfsha384-ecp256;aes128gcm16-prfsha384-ecp384;aes128gcm16-prfsha384-ecp521;aes128gcm16-prfsha384-curve25519;aes256gcm16-prfsha256-modp2048;aes256gcm16-prfsha256-ecp256;aes256gcm16-prfsha256-ecp384;aes256gcm16-prfsha256-ecp521;aes256gcm16-prfsha256-curve25519;aes256gcm16-prfsha384-modp2048;aes256gcm16-prfsha384-ecp256;aes256gcm16-prfsha384-ecp384;aes256gcm16-prfsha384-ecp521;aes256gcm16-prfsha384-curve25519;aes128-sha256-modp2048;aes128-sha256-ecp256;aes128-sha256-ecp384;aes128-sha256-ecp521;aes128-sha256-curve25519;aes128-sha384-modp2048;aes128-sha384-ecp256;aes128-sha384-ecp384;aes128-sha384-ecp521;aes128-sha384-curve25519;aes256-sha256-modp2048;aes256-sha256-ecp256;aes256-sha256-ecp384;aes256-sha256-ecp521;aes256-sha256-curve25519;aes256-sha384-modp2048;aes256-sha384-ecp256;aes256-sha384-ecp384;aes256-sha384-ecp521;aes256-sha384-curve25519
	Proposals []string `json:"proposals"`
}

// VPNESPCrypto is a list of ESP proposals, in order of preference, from a fixed list.
type VPNESPCrypto struct {
	// Proposals are tried in order.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=8
	// +kubebuilder:validation:items:Enum=aes128gcm16-modp2048;aes128gcm16-ecp256;aes128gcm16-ecp384;aes128gcm16-ecp521;aes128gcm16-curve25519;aes256gcm16-modp2048;aes256gcm16-ecp256;aes256gcm16-ecp384;aes256gcm16-ecp521;aes256gcm16-curve25519;aes128-sha256-modp2048;aes128-sha256-ecp256;aes128-sha256-ecp384;aes128-sha256-ecp521;aes128-sha256-curve25519;aes256-sha256-modp2048;aes256-sha256-ecp256;aes256-sha256-ecp384;aes256-sha256-ecp521;aes256-sha256-curve25519;aes256-sha384-modp2048;aes256-sha384-ecp256;aes256-sha384-ecp384;aes256-sha384-ecp521;aes256-sha384-curve25519
	Proposals []string `json:"proposals"`
}

// VPNDPD sets dead peer detection.
// +kubebuilder:validation:XValidation:rule="self.timeoutSeconds >= self.intervalSeconds",message="timeoutSeconds must not be below intervalSeconds"
type VPNDPD struct {
	// IntervalSeconds is how often the peer is probed.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:default=10
	IntervalSeconds int32 `json:"intervalSeconds,omitempty"`

	// TimeoutSeconds is how long without an answer before the peer is declared dead.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:default=30
	TimeoutSeconds int32 `json:"timeoutSeconds,omitempty"`
}

// VPCSiteVPNSpec defines an encrypted site-to-site link.
// +kubebuilder:validation:XValidation:rule="self.provider != 'gateway' || has(self.gatewayRef)",message="provider gateway needs gatewayRef"
// +kubebuilder:validation:XValidation:rule="self.provider != 'gateway' || !has(self.subnetRef)",message="provider gateway does not take subnetRef"
// +kubebuilder:validation:XValidation:rule="self.provider != 'gateway' || !has(self.gatewayID)",message="provider gateway does not take gatewayID"
// +kubebuilder:validation:XValidation:rule="self.provider != 'gateway' || !has(self.routingTableID)",message="provider gateway does not take routingTableID; set routes on the gateway"
// +kubebuilder:validation:XValidation:rule="self.provider != 'vpc' || has(self.subnetRef)",message="provider vpc needs subnetRef"
// +kubebuilder:validation:XValidation:rule="self.provider != 'vpc' || !has(self.gatewayRef)",message="provider vpc does not take gatewayRef"
// +kubebuilder:validation:XValidation:rule="self.provider != 'vpc' || size(self.connections) <= 10",message="provider vpc holds at most 10 connections"
// +kubebuilder:validation:XValidation:rule="self.provider != 'vpc' || !self.connections.exists(c, has(c.ike) || has(c.esp) || has(c.dpd) || has(c.certRef) || has(c.translate))",message="ike, esp, dpd, certRef and translate are for provider gateway only"
type VPCSiteVPNSpec struct {
	// Provider is who runs the VPN: vpc (the IBM VPN for VPC service) or gateway
	// (strongSwan in the router pod of the VPCNetworkGateway named by gatewayRef).
	// +kubebuilder:validation:Enum=vpc;gateway
	// +kubebuilder:default=vpc
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="provider cannot change; delete the VPCSiteVPN and make a new one"
	Provider string `json:"provider,omitempty"`

	// Mode is route (routes decide what enters the tunnel) or policy (CIDR pairs do).
	// +kubebuilder:validation:Enum=route;policy
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="mode cannot change; delete the VPCSiteVPN and make a new one"
	Mode string `json:"mode"`

	// SubnetRef names a VPCSubnet in this namespace, of at least /28 and with
	// no other resource in it, that the VPN gateway lives in. Provider vpc only.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="subnetRef cannot change; delete the VPCSiteVPN and make a new one"
	SubnetRef string `json:"subnetRef,omitempty"`

	// GatewayRef names the VPCNetworkGateway in this namespace whose router pod
	// runs the VPN. Provider gateway only.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="gatewayRef cannot change; delete the VPCSiteVPN and make a new one"
	GatewayRef string `json:"gatewayRef,omitempty"`

	// RoutingTableID is the egress routing table that gets the routes (route
	// mode). Empty means the VPC's default routing table.
	// +optional
	RoutingTableID string `json:"routingTableID,omitempty"`

	// GatewayID adopts an existing VPN gateway. Only a gateway that carries this
	// cluster's tag is adopted, and an adopted gateway is never deleted.
	// +optional
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="gatewayID cannot change; delete the VPCSiteVPN and make a new one"
	GatewayID string `json:"gatewayID,omitempty"`

	// LocalNetworks are the CIDRs on this side that use the tunnel. They must be
	// ranges of VPC subnets.
	// +kubebuilder:validation:MinItems=1
	LocalNetworks []string `json:"localNetworks"`

	// Connections are the tunnels. Provider vpc holds at most 10, gateway at most 50.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=50
	Connections []VPNConnectionSpec `json:"connections"`
}

// VPNConnectionStatus is what the operator saw of one connection.
type VPNConnectionStatus struct {
	Name string `json:"name"`

	// ID is the VPC connection ID.
	ID string `json:"id,omitempty"`

	// State is Up, Down, Connecting or Disabled.
	State string `json:"state,omitempty"`

	// Message says why a connection waits, for example a missing Secret.
	Message string `json:"message,omitempty"`

	// Since is when State last changed.
	Since *metav1.Time `json:"since,omitempty"`

	// LastError is the last error the provider reported for this connection,
	// for example an IKE error.
	LastError string `json:"lastError,omitempty"`
}

// VPCSiteVPNStatus is the observed state of a site VPN.
type VPCSiteVPNStatus struct {
	// Phase is Pending, Provisioning, Ready, Degraded or Failed.
	Phase string `json:"phase,omitempty"`

	// Message is the human-readable detail of the phase.
	Message string `json:"message,omitempty"`

	// VPNGatewayID is the VPC VPN gateway.
	VPNGatewayID string `json:"vpnGatewayID,omitempty"`

	// Tenant records what the operator admitted for this site VPN on behalf of
	// a tenant. Only the operator writes it.
	// +optional
	Tenant *TenantGrant `json:"tenant,omitempty"`

	// CreatedName is the name the operator gave the VPN gateway. It is deleted
	// with this object only while it still has this name.
	CreatedName string `json:"createdName,omitempty"`

	// Adopted is true when the VPN gateway was not made by this operator.
	Adopted bool `json:"adopted,omitempty"`

	// Zone is the zone of the VPN gateway.
	Zone string `json:"zone,omitempty"`

	// PublicIPs are the public addresses of the VPN gateway, for the peer's configuration.
	PublicIPs []string `json:"publicIPs,omitempty"`

	// RouteIDs are the VPC routes this object made, by ID.
	RouteIDs []string `json:"routeIDs,omitempty"`

	// Gateway is the VPCNetworkGateway that runs the VPN (provider gateway).
	Gateway string `json:"gateway,omitempty"`

	// ActiveMember is the index of the gateway member that holds the tunnels
	// (provider gateway).
	ActiveMember *int32 `json:"activeMember,omitempty"`

	// Connections is the state of each connection.
	Connections []VPNConnectionStatus `json:"connections,omitempty"`

	// Conditions represent the latest available observations.
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=vsv
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Zone",type=string,JSONPath=`.status.zone`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// VPCSiteVPN is the Schema for the vpcsitevpns API. It is an encrypted
// site-to-site link, built on the IBM VPN for VPC service.
type VPCSiteVPN struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   VPCSiteVPNSpec   `json:"spec,omitempty"`
	Status VPCSiteVPNStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// VPCSiteVPNList contains a list of VPCSiteVPN.
type VPCSiteVPNList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []VPCSiteVPN `json:"items"`
}

func init() {
	SchemeBuilder.Register(&VPCSiteVPN{}, &VPCSiteVPNList{})
}
