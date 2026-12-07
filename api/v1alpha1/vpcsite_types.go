package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ForceActivateAnnotation, set to the value of spec.epoch, lets an activation
// go on when the peer's connection cannot be changed (its region is down). A
// value for an older epoch does nothing.
const ForceActivateAnnotation = "vpc.rovs.ibm.com/force-activate"

// VPCSiteSpec says which site this cluster is and whether it is active. The
// same fact lives in Git for both sites; each operator reads only its own.
type VPCSiteSpec struct {
	// Name is this site's name. It must equal the chart's site.name.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^[a-z][a-z0-9-]*$`
	Name string `json:"name"`

	// State is Active or Standby. Only the Active site's shared ranges route.
	// +kubebuilder:validation:Enum=Active;Standby
	State string `json:"state"`

	// Epoch is raised by hand on every change of active site. An epoch lower
	// than the one already applied is refused.
	// +kubebuilder:validation:Minimum=0
	Epoch int64 `json:"epoch"`

	// StandbyMode is Warm or PilotLight; it applies when State is Standby.
	// +kubebuilder:validation:Enum=Warm;PilotLight
	// +kubebuilder:default=Warm
	// +optional
	StandbyMode string `json:"standbyMode,omitempty"`

	// Link is the Transit Gateway that carries the shared ranges.
	// +optional
	Link *SiteLink `json:"link,omitempty"`

	// DNS lists the public DNS records this site points at itself when it is
	// Active. Each site lists its own targets.
	// +optional
	DNS *SiteDNS `json:"dns,omitempty"`
}

// SiteDNS names a CIS zone and the records the Active site points at itself.
// The operator only updates these records; it never creates or deletes one.
type SiteDNS struct {
	// CISInstanceCRN is the CRN of the IBM Cloud Internet Services instance.
	// +kubebuilder:validation:MinLength=1
	CISInstanceCRN string `json:"cisInstanceCRN"`
	// ZoneID is the CIS zone (domain) ID.
	// +kubebuilder:validation:MinLength=1
	ZoneID string `json:"zoneID"`
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=20
	Records []SiteDNSRecord `json:"records"`
}

// SiteDNSRecord is one record and this site's target for it.
// +kubebuilder:validation:XValidation:rule="has(self.address) != has(self.gateway)",message="set exactly one of address and gateway"
// +kubebuilder:validation:XValidation:rule="self.type == 'A' || !has(self.gateway)",message="a gateway target needs type A"
type SiteDNSRecord struct {
	// Name is the full record name, for example app.example.com.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// +kubebuilder:validation:Enum=A;CNAME
	Type string `json:"type"`
	// Address is this site's target: an IP address (A) or a host name (CNAME).
	// +optional
	Address string `json:"address,omitempty"`
	// Gateway takes this site's target from the gateway's floating IP.
	// +optional
	Gateway *GatewayRef `json:"gateway,omitempty"`
	// TTL in seconds. Keep it short, so clients follow a failover quickly.
	// +kubebuilder:validation:Minimum=60
	// +kubebuilder:validation:Maximum=86400
	// +kubebuilder:default=60
	// +optional
	TTL int64 `json:"ttl,omitempty"`
}

// GatewayRef names a VPCNetworkGateway.
type GatewayRef struct {
	// +kubebuilder:validation:MinLength=1
	Namespace string `json:"namespace"`
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// SiteLink names the Transit Gateway, this site's and the peer's connections,
// and the VM ranges both sites hold.
// +kubebuilder:validation:XValidation:rule="self.connectionID != self.peerConnectionID",message="connectionID and peerConnectionID must differ"
type SiteLink struct {
	// +kubebuilder:validation:MinLength=1
	TransitGatewayID string `json:"transitGatewayID"`
	// ConnectionID is this site's VPC connection on the gateway.
	// +kubebuilder:validation:MinLength=1
	ConnectionID string `json:"connectionID"`
	// PeerConnectionID is the other site's VPC connection on the gateway.
	// +kubebuilder:validation:MinLength=1
	PeerConnectionID string `json:"peerConnectionID"`
	// SharedPrefixes are the VM ranges held at both sites. Only the Active
	// site announces them.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=10
	// +kubebuilder:validation:items:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}/[0-9]{1,2}$`
	SharedPrefixes []string `json:"sharedPrefixes"`
	// VPNConnectionIDs are VPC VPN connections that back the Transit Gateway up.
	// The operator only reports them: it never changes a VPN connection, a
	// route or a filter for them. The VPN spec owns the tunnels.
	// +kubebuilder:validation:MaxItems=4
	// +kubebuilder:validation:items:MinLength=1
	// +optional
	VPNConnectionIDs []string `json:"vpnConnectionIDs,omitempty"`
}

// VPCSiteStatus reports what the operator has applied.
type VPCSiteStatus struct {
	// Phase is Ready, Activating or Blocked.
	// +optional
	Phase string `json:"phase,omitempty"`
	// State is the state fully applied.
	// +optional
	State string `json:"state,omitempty"`
	// Epoch is the epoch fully applied.
	// +optional
	Epoch int64 `json:"epoch,omitempty"`
	// +optional
	Link SiteLinkStatus `json:"link,omitempty"`
	// +optional
	LastActivation *SiteActivation `json:"lastActivation,omitempty"`
	// Readiness lists, in plain words, what blocks the site.
	// +optional
	Readiness []string `json:"readiness,omitempty"`
	// NetworksReady is true when the site is Active and every gateway on this
	// cluster is live and Ready. A replication tool can wait for it before it
	// starts VMs.
	NetworksReady bool `json:"networksReady"`
	// Gateways is each gateway on this cluster as the site sees it.
	// +optional
	Gateways []SiteGateway `json:"gateways,omitempty"`
	// PublicAddresses is each DNS record, this site's target for it, and
	// whether the record points there.
	// +optional
	PublicAddresses []SitePublicAddress `json:"publicAddresses,omitempty"`
	// Warnings lists, in plain words, what the admin should know but that
	// never blocks the site, such as both sites being in one region.
	// +optional
	Warnings []string `json:"warnings,omitempty"`
	// Heartbeat is what the operator last saw of the other site's heartbeat.
	// Empty when the heartbeat is not configured on this cluster.
	// +optional
	Heartbeat *SiteHeartbeatStatus `json:"heartbeat,omitempty"`
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// SiteLinkStatus is the link as the operator last saw and changed it.
type SiteLinkStatus struct {
	// Healthy is true when both connections are attached.
	Healthy bool `json:"healthy"`
	// DeniedOwn are the shared prefixes denied on this site's connection.
	// +optional
	DeniedOwn []string `json:"deniedOwn,omitempty"`
	// DeniedPeer are the shared prefixes denied on the peer's connection.
	// +optional
	DeniedPeer []string `json:"deniedPeer,omitempty"`
	// PeerDeniedAt is when the operator last added a deny to the peer's connection.
	// +optional
	PeerDeniedAt *metav1.Time `json:"peerDeniedAt,omitempty"`
	// PeerDeniedEpoch is the epoch for which the peer's connection was denied.
	// An Active site denies the peer once per epoch, so two sites set Active by
	// mistake do not take the range from each other in turn.
	// +optional
	PeerDeniedEpoch int64 `json:"peerDeniedEpoch,omitempty"`
	// Report is the route report the operator waits for.
	// +optional
	Report *PendingReport `json:"report,omitempty"`
	// Backup is the VPN backup link as last read; empty when none is named.
	// +optional
	Backup *SiteBackupStatus `json:"backup,omitempty"`
}

// SiteHeartbeatStatus is the other site's heartbeat as the operator last read it.
type SiteHeartbeatStatus struct {
	// Demoted is true while this site acts as Standby because the other site was
	// Active at a higher epoch. It holds until a fresh, signed beat from the
	// other site shows it is Standby or at an epoch no higher than this site's,
	// or until someone changes this site's spec.state or spec.epoch. A missing,
	// old or unreadable beat never ends it.
	Demoted bool `json:"demoted"`
	// DemotedEpoch is this site's spec.epoch when it was demoted. A different
	// epoch means a person changed the site, and ends the demotion.
	// +optional
	DemotedEpoch int64 `json:"demotedEpoch,omitempty"`
	// PeerState and PeerEpoch are the other site's, from a trusted fresh beat.
	// +optional
	PeerState string `json:"peerState,omitempty"`
	// +optional
	PeerEpoch int64 `json:"peerEpoch,omitempty"`
	// PeerSeenAt is when the other site made that beat.
	// +optional
	PeerSeenAt *metav1.Time `json:"peerSeenAt,omitempty"`
	// Message says, in plain words, why no trusted beat was used or why a
	// write or read failed. The heartbeat never blocks the site.
	// +optional
	Message string `json:"message,omitempty"`
}

// SiteBackupStatus is the VPN backup link as the operator last read it.
type SiteBackupStatus struct {
	// Up is true when every named VPN connection is up.
	Up bool `json:"up"`
	// +optional
	Connections []SiteBackupConnection `json:"connections,omitempty"`
	// Message says, in plain words, why the backup could not be read.
	// +optional
	Message string `json:"message,omitempty"`
}

// SiteBackupConnection is one named VPN connection: up, down, or missing when
// no VPN gateway in the VPC has it.
type SiteBackupConnection struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// SitePublicAddress is one DNS record as the site sees it.
type SitePublicAddress struct {
	Name string `json:"name"`
	Type string `json:"type"`
	// Address is this site's target.
	// +optional
	Address string `json:"address,omitempty"`
	// Applied is true when the record points at Address.
	Applied bool `json:"applied"`
}

// SiteGateway is one gateway on this cluster as the site sees it.
type SiteGateway struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Ready     bool   `json:"ready"`
	// Held is the gateway's status.siteHold: Warm, PilotLight, or empty when live.
	// +optional
	Held string `json:"held,omitempty"`
}

// PendingReport is a requested route report.
type PendingReport struct {
	ID          string      `json:"id"`
	RequestedAt metav1.Time `json:"requestedAt"`
}

// SiteActivation records the last completed activation.
type SiteActivation struct {
	Epoch int64       `json:"epoch"`
	Time  metav1.Time `json:"time"`
	// Seconds is from when this site denied the peer for this epoch (or found
	// it already denied) to the last removal on this site.
	Seconds int64 `json:"seconds"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=vst
// +kubebuilder:printcolumn:name="State",type=string,JSONPath=`.spec.state`
// +kubebuilder:printcolumn:name="Epoch",type=integer,JSONPath=`.status.epoch`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// VPCSite is this cluster's site in a prod and DR pair.
type VPCSite struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   VPCSiteSpec   `json:"spec,omitempty"`
	Status VPCSiteStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// VPCSiteList contains a list of VPCSite.
type VPCSiteList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []VPCSite `json:"items"`
}

func init() {
	SchemeBuilder.Register(&VPCSite{}, &VPCSiteList{})
}
