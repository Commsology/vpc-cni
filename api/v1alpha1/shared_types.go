package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
)

// RouterPodSpec defines pod-level overrides for gateway/router pods.
type RouterPodSpec struct {
	// Resources defines CPU and memory requests/limits for the router container.
	// +optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`

	// NodeSelector constrains the router pod to nodes matching these labels.
	// +optional
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// Tolerations allows the router pod to schedule on tainted nodes.
	// +optional
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`

	// RuntimeClassName specifies the RuntimeClass for CPU pinning or other runtime features.
	// +optional
	RuntimeClassName *string `json:"runtimeClassName,omitempty"`

	// PriorityClassName specifies the priority class for pod scheduling priority.
	// +optional
	PriorityClassName string `json:"priorityClassName,omitempty"`
}

// GatewayFirewall defines firewall configuration for a gateway or router.
type GatewayFirewall struct {
	// Enabled controls whether the firewall is active.
	// +kubebuilder:default=false
	Enabled bool `json:"enabled"`

	// Rules are the firewall rules. They apply lowest priority first; rules
	// with the same priority apply in list order.
	// +optional
	Rules []FirewallRule `json:"rules,omitempty"`
}

// FirewallRule defines a single firewall rule.
type FirewallRule struct {
	// Name is the human-readable name of this rule.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// Action is the action to take when the rule matches.
	// +kubebuilder:validation:Enum=allow;deny
	Action string `json:"action"`

	// Direction is the traffic direction this rule applies to.
	// +kubebuilder:validation:Enum=ingress;egress
	Direction string `json:"direction"`

	// Source is the source CIDR or address to match.
	// +optional
	// +kubebuilder:validation:MaxLength=18
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}(/[0-9]{1,2})?$`
	Source string `json:"source,omitempty"`

	// Destination is the destination CIDR or address to match.
	// +optional
	// +kubebuilder:validation:MaxLength=18
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}(/[0-9]{1,2})?$`
	Destination string `json:"destination,omitempty"`

	// Protocol is the IP protocol to match.
	// +kubebuilder:validation:Enum=tcp;udp;icmp;any
	// +kubebuilder:default=any
	Protocol string `json:"protocol"`

	// Port is the port number to match (for TCP/UDP).
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port *int32 `json:"port,omitempty"`

	// Priority controls the evaluation order (lower = higher priority).
	// +kubebuilder:default=100
	Priority int32 `json:"priority"`
}

// GatewayNAT defines NAT rules for the gateway.
type GatewayNAT struct {
	// SNAT defines source NAT rules.
	// +optional
	SNAT []SNATRule `json:"snat,omitempty"`

	// DNAT defines destination NAT rules.
	// +optional
	DNAT []DNATRule `json:"dnat,omitempty"`

	// NoNAT defines exceptions to NAT processing.
	// +optional
	NoNAT []NoNATRule `json:"noNAT,omitempty"`

	// OneToOne gives a VM its own public address from the gateway's public
	// address range: everything sent to the external address reaches the VM, and
	// everything the VM sends leaves from the external address.
	// +optional
	OneToOne []OneToOneRule `json:"oneToOne,omitempty"`
}

// OneToOneRule maps one public address to one VM address, in both directions.
type OneToOneRule struct {
	// ExternalAddress is the public address. It must be inside the gateway's
	// public address range and must not be the range's base address, which stays
	// the shared address for VMs without a mapping.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=15
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`
	ExternalAddress string `json:"externalAddress"`

	// InternalAddress is the VM's address on one of the gateway's networks.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=15
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`
	InternalAddress string `json:"internalAddress"`
}

// SNATRule defines a source NAT rule.
type SNATRule struct {
	// Source is the source CIDR to match for SNAT.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=18
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}(/[0-9]{1,2})?$`
	Source string `json:"source"`

	// TranslatedAddress is the address to translate the source to.
	// If empty, the gateway's floating IP is used.
	// +optional
	// +kubebuilder:validation:MaxLength=15
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`
	TranslatedAddress string `json:"translatedAddress,omitempty"`

	// Priority controls the evaluation order (lower = higher priority).
	// +kubebuilder:default=100
	Priority int32 `json:"priority"`
}

// DNATRule defines a destination NAT rule.
type DNATRule struct {
	// ExternalAddress is the external address to match. If empty, matches the gateway's floating IP.
	// +optional
	// +kubebuilder:validation:MaxLength=15
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`
	ExternalAddress string `json:"externalAddress,omitempty"`

	// ExternalPort is the external port to match.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	ExternalPort int32 `json:"externalPort"`

	// InternalAddress is the internal address to forward to.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=15
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`
	InternalAddress string `json:"internalAddress"`

	// InternalPort is the internal port to forward to.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	InternalPort int32 `json:"internalPort"`

	// Protocol is the IP protocol for the DNAT rule.
	// +kubebuilder:validation:Enum=tcp;udp
	// +kubebuilder:default=tcp
	Protocol string `json:"protocol"`

	// Priority controls the evaluation order (lower = higher priority).
	// +kubebuilder:default=50
	Priority int32 `json:"priority"`
}

// NoNATRule defines an exception to NAT processing.
type NoNATRule struct {
	// Source is the source CIDR to exempt from NAT.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=18
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}(/[0-9]{1,2})?$`
	Source string `json:"source"`

	// Destination is the destination CIDR to exempt from NAT.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=18
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}(/[0-9]{1,2})?$`
	Destination string `json:"destination"`

	// Priority controls the evaluation order (lower = higher priority).
	// +kubebuilder:default=10
	Priority int32 `json:"priority"`
}

// GatewayPublicAddressRange controls VPC Public Address Range provisioning.
// A PAR provides a contiguous block of IBM-assigned public IPs bound to the
// VPC zone, routed via an ingress routing table to the gateway's uplink VNI.
type GatewayPublicAddressRange struct {
	// Enabled controls whether a PAR is provisioned for this gateway.
	// +kubebuilder:default=false
	Enabled bool `json:"enabled"`

	// PrefixLength is the CIDR prefix for the PAR (/28=16, /29=8, /30=4, /31=2, /32=1 IPs).
	// +kubebuilder:validation:Enum=28;29;30;31;32
	// +kubebuilder:default=32
	// +optional
	PrefixLength int `json:"prefixLength,omitempty"`

	// ID is an existing PAR ID to adopt instead of creating a new one.
	// When set, the operator will not create or delete the PAR, only manage
	// the ingress routing table and routes.
	// +optional
	ID string `json:"id,omitempty"`
}

// GatewayFloatingIP controls floating IP allocation for the gateway.
type GatewayFloatingIP struct {
	// Enabled controls whether a floating IP is allocated for the gateway.
	// +kubebuilder:default=false
	Enabled bool `json:"enabled"`

	// ID is an existing floating IP ID to use instead of creating a new one.
	// +optional
	ID string `json:"id,omitempty"`
}

// VPCRouteSpec defines a VPC route to be created for the gateway.
type VPCRouteSpec struct {
	// Destination is the destination CIDR for the route.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=18
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}/[0-9]{1,2}$`
	Destination string `json:"destination"`
}

// RouterDHCP controls DHCP server functionality on the router.
type RouterDHCP struct {
	// Enabled controls whether the router acts as a DHCP server.
	// +kubebuilder:default=false
	Enabled bool `json:"enabled"`

	// LeaseTime is the default DHCP lease duration (e.g. "12h", "1h", "30m").
	// Defaults to "12h" if not specified.
	// +optional
	// +kubebuilder:validation:MaxLength=12
	// +kubebuilder:validation:Pattern=`^([0-9]{1,9}[mhdw]?|infinite)$`
	LeaseTime string `json:"leaseTime,omitempty"`

	// DNS configures DNS settings for DHCP responses.
	// +optional
	DNS *DHCPDNSConfig `json:"dns,omitempty"`

	// Options configures additional DHCP options.
	// +optional
	Options *DHCPOptions `json:"options,omitempty"`

	// LeasePersistence configures persistent storage for DHCP lease files.
	// +optional
	LeasePersistence *DHCPLeasePersistence `json:"leasePersistence,omitempty"`

	// AutoReservations enables automatic DHCP reservations from VM annotations.
	// When true, the router reconciler watches VMs and auto-populates MAC→IP
	// reservations from vpc.rovs.ibm.com/network-interfaces annotations.
	// +kubebuilder:default=false
	// +optional
	AutoReservations bool `json:"autoReservations,omitempty"`
}

// NetworkDHCP provides per-network DHCP overrides.
type NetworkDHCP struct {
	// Enabled overrides the global DHCP enabled setting for this network.
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// Range defines a custom DHCP address range for this network.
	// +optional
	Range *NetworkDHCPRange `json:"range,omitempty"`

	// LeaseTime overrides the global lease duration for this network.
	// +optional
	// +kubebuilder:validation:MaxLength=12
	// +kubebuilder:validation:Pattern=`^([0-9]{1,9}[mhdw]?|infinite)$`
	LeaseTime string `json:"leaseTime,omitempty"`

	// Reservations defines static MAC→IP reservations for this network.
	// +optional
	Reservations []DHCPStaticReservation `json:"reservations,omitempty"`

	// DNS overrides the global DNS settings for this network.
	// +optional
	DNS *DHCPDNSConfig `json:"dns,omitempty"`

	// Options overrides the global DHCP options for this network.
	// +optional
	Options *DHCPOptions `json:"options,omitempty"`

	// Mode is Server (default) or Relay. A relay segment forwards requests to
	// relay.servers and holds no bindings.
	// +optional
	// +kubebuilder:validation:Enum=Server;Relay
	Mode string `json:"mode,omitempty"`

	// Relay names the DHCP servers a Relay segment forwards to.
	// +optional
	Relay *DHCPRelay `json:"relay,omitempty"`
}

// DHCPRelay lists the DHCP servers a relay segment forwards requests to.
type DHCPRelay struct {
	// Servers are the IPv4 addresses of the DHCP servers.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=3
	// +kubebuilder:validation:items:MaxLength=15
	// +kubebuilder:validation:items:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`
	Servers []string `json:"servers"`
}

// GatewayDNS configures the DNS forwarder on the gateway's segments. It
// listens on each segment's router address only, never on the uplink.
type GatewayDNS struct {
	// Enabled turns the forwarder on.
	// +kubebuilder:default=false
	Enabled bool `json:"enabled"`

	// Upstream are the servers for the default zone (at most 3). Empty means
	// the operator's resolvers (VPC_DNS_SERVERS, or the VPC's advertised ones).
	// +optional
	// +kubebuilder:validation:MaxItems=3
	// +kubebuilder:validation:items:MaxLength=15
	// +kubebuilder:validation:items:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`
	Upstream []string `json:"upstream,omitempty"`

	// Zones send names under a suffix to other servers.
	// +optional
	// +kubebuilder:validation:MaxItems=32
	Zones []DNSZone `json:"zones,omitempty"`

	// CacheSize is the number of cached names. Defaults to 1000; 0 turns the cache off.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=10000
	CacheSize *int32 `json:"cacheSize,omitempty"`

	// Domain is the local domain for VM names. Unknown names under it get
	// NXDOMAIN and are not sent upstream.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Domain string `json:"domain,omitempty"`

	// RegisterVMs answers for the names of bound VMs as <hostname>.<domain>.
	// Defaults to true.
	// +optional
	RegisterVMs *bool `json:"registerVMs,omitempty"`

	// Publish also writes the names of bound VMs into an IBM Cloud DNS
	// Services private zone, so VPC resources outside the cluster can resolve
	// them. The operator's service ID needs the Manager role on the instance.
	// Only the names of bound VMs are published (the same ones dnsmasq answers
	// for), and only records the operator made are changed or removed.
	// +optional
	Publish *DNSPublish `json:"publish,omitempty"`
}

// DNSPublish names the DNS Services private zone that receives VM names.
type DNSPublish struct {
	// InstanceID is the DNS Services instance (its GUID).
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	InstanceID string `json:"instanceID"`
	// ZoneID is the private zone's ID. A VM named vm1 becomes vm1.<zone name>.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	ZoneID string `json:"zoneID"`
}

// DNSZone sends names under Name to Servers.
type DNSZone struct {
	// Name is the FQDN suffix, for example corp.example.com.
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// Servers are the IPv4 addresses to ask (1 to 3).
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=3
	// +kubebuilder:validation:items:MaxLength=15
	// +kubebuilder:validation:items:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`
	Servers []string `json:"servers"`
}

// NetworkDNS overrides the gateway's DNS forwarder settings for one segment.
type NetworkDNS struct {
	// Enabled overrides spec.dns.enabled for this segment.
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// Upstream replaces the gateway's default-zone servers for this segment.
	// +optional
	// +kubebuilder:validation:MaxItems=3
	// +kubebuilder:validation:items:MaxLength=15
	// +kubebuilder:validation:items:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`
	Upstream []string `json:"upstream,omitempty"`

	// Zones replace the gateway's zone list for this segment.
	// +optional
	// +kubebuilder:validation:MaxItems=32
	Zones []DNSZone `json:"zones,omitempty"`
}

// NetworkDHCPRange defines custom start/end addresses for a DHCP pool.
type NetworkDHCPRange struct {
	// Start is the first IP address in the DHCP pool.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=15
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`
	Start string `json:"start"`

	// End is the last IP address in the DHCP pool.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=15
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`
	End string `json:"end"`
}

// DHCPStaticReservation maps a MAC address to a fixed IP.
type DHCPStaticReservation struct {
	// MAC is the hardware address (e.g. "fa:16:3e:aa:bb:cc").
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=17
	// +kubebuilder:validation:Pattern=`^([0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2}$`
	MAC string `json:"mac"`

	// IP is the reserved IP address (e.g. "10.100.0.50").
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=15
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`
	IP string `json:"ip"`

	// Hostname is an optional hostname for the reservation.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Hostname string `json:"hostname,omitempty"`

	// Gateway is the default gateway for this client (DHCP option 3).
	// +optional
	// +kubebuilder:validation:MaxLength=15
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`
	Gateway string `json:"gateway,omitempty"`

	// DNS lists the DNS servers for this client (DHCP option 6), at most 3.
	// +optional
	// +kubebuilder:validation:MaxItems=3
	// +kubebuilder:validation:items:MaxLength=15
	// +kubebuilder:validation:items:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`
	DNS []string `json:"dns,omitempty"`

	// LeaseTime is this client's lease duration, in the same form as the
	// segment's.
	// +optional
	// +kubebuilder:validation:MaxLength=12
	// +kubebuilder:validation:Pattern=`^([0-9]{1,9}[mhdw]?|infinite)$`
	LeaseTime string `json:"leaseTime,omitempty"`

	// Options are extra DHCP options for this client, in the same form as
	// spec.dhcp.options.custom.
	// +optional
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MaxLength=128
	// +kubebuilder:validation:items:Pattern=`^(dhcp-option=)?(option6?:[a-z][a-z0-9-]*|[0-9]{1,3})(,[A-Za-z0-9._:/-]+)*$`
	Options []string `json:"options,omitempty"`
}

// DHCPDNSConfig configures DNS settings for DHCP responses.
type DHCPDNSConfig struct {
	// Nameservers is a list of DNS server IP addresses (DHCP option 6).
	// +optional
	// +kubebuilder:validation:MaxItems=8
	// +kubebuilder:validation:items:MaxLength=15
	// +kubebuilder:validation:items:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`
	Nameservers []string `json:"nameservers,omitempty"`

	// SearchDomains is a list of DNS search domains (DHCP option 119).
	// +optional
	// +kubebuilder:validation:MaxItems=3
	// +kubebuilder:validation:items:MaxLength=253
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	SearchDomains []string `json:"searchDomains,omitempty"`

	// LocalDomain sets the local domain name for DHCP clients.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	LocalDomain string `json:"localDomain,omitempty"`
}

// DHCPOptions configures additional DHCP options.
type DHCPOptions struct {
	// Router overrides the default gateway (DHCP option 3).
	// +optional
	// +kubebuilder:validation:MaxLength=15
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`
	Router string `json:"router,omitempty"`

	// MTU sets the interface MTU for DHCP clients (DHCP option 26).
	// +optional
	// +kubebuilder:validation:Minimum=68
	// +kubebuilder:validation:Maximum=65535
	MTU *int32 `json:"mtu,omitempty"`

	// NTPServers is a list of NTP server addresses (DHCP option 42).
	// +optional
	// +kubebuilder:validation:MaxItems=3
	// +kubebuilder:validation:items:MaxLength=253
	// +kubebuilder:validation:items:Pattern=`^[A-Za-z0-9.-]+$`
	NTPServers []string `json:"ntpServers,omitempty"`

	// Routes are classless static routes sent to clients (DHCP option 121).
	// +optional
	// +kubebuilder:validation:MaxItems=16
	Routes []ClasslessRoute `json:"routes,omitempty"`

	// DomainName is the domain name sent to clients (DHCP option 15).
	// +optional
	// +kubebuilder:validation:MaxLength=253
	DomainName string `json:"domainName,omitempty"`

	// TFTPServer is the boot server for network boot (DHCP option 66): an IPv4
	// address or a name.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	TFTPServer string `json:"tftpServer,omitempty"`

	// BootFile is the boot file name for network boot (DHCP option 67).
	// +optional
	// +kubebuilder:validation:MaxLength=128
	BootFile string `json:"bootFile,omitempty"`

	// Custom is a list of raw dnsmasq --dhcp-option values for passthrough.
	// +optional
	// +kubebuilder:validation:items:MaxLength=128
	// +kubebuilder:validation:items:Pattern=`^(dhcp-option=)?(option6?:[a-z][a-z0-9-]*|[0-9]{1,3})(,[A-Za-z0-9._:/-]+)*$`
	Custom []string `json:"custom,omitempty"`
}

// ClasslessRoute is one route sent to DHCP clients in option 121.
type ClasslessRoute struct {
	// Destination is the network the route reaches, as an IPv4 CIDR.
	// +kubebuilder:validation:MaxLength=18
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}/[0-9]{1,2}$`
	Destination string `json:"destination"`

	// Via is the next hop.
	// +kubebuilder:validation:MaxLength=15
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`
	Via string `json:"via"`
}

// DHCPLeasePersistence configures persistent storage for DHCP lease files.
type DHCPLeasePersistence struct {
	// Enabled controls whether DHCP leases are persisted across pod restarts.
	// +kubebuilder:default=false
	Enabled bool `json:"enabled"`

	// StorageSize is the PVC size for lease storage.
	// +kubebuilder:default="100Mi"
	// +optional
	StorageSize string `json:"storageSize,omitempty"`

	// StorageClassName is the StorageClass to use. Empty string uses the cluster default.
	// +optional
	StorageClassName string `json:"storageClassName,omitempty"`
}

// DHCPNetworkStatus reports the DHCP status of a single network.
type DHCPNetworkStatus struct {
	// Enabled indicates whether DHCP is active on this network.
	Enabled bool `json:"enabled"`

	// PoolStart is the first IP in the DHCP range.
	// +optional
	PoolStart string `json:"poolStart,omitempty"`

	// PoolEnd is the last IP in the DHCP range.
	// +optional
	PoolEnd string `json:"poolEnd,omitempty"`

	// ReservationCount is the number of static reservations configured.
	// +optional
	ReservationCount int32 `json:"reservationCount,omitempty"`
}

// RouterNetworkStatus reports the status of a network attached to the router.
type RouterNetworkStatus struct {
	// Name is the network name.
	Name string `json:"name"`

	// Address is the router's IP address on this network.
	Address string `json:"address"`

	// Connected indicates whether the router has connectivity to this network.
	Connected bool `json:"connected"`

	// DHCP reports the DHCP status of this network.
	// +optional
	DHCP *DHCPNetworkStatus `json:"dhcp,omitempty"`

	// Dnsmasq reports the DHCP and DNS server of this network, as the router
	// itself sees it. Empty when nothing runs here or the router cannot be read.
	// +optional
	Dnsmasq *DnsmasqNetworkStatus `json:"dnsmasq,omitempty"`
}

// DnsmasqNetworkStatus is the state of the dnsmasq on one segment.
type DnsmasqNetworkStatus struct {
	// Running is true while dnsmasq is up.
	Running bool `json:"running"`
	// DNS is true when the segment forwards DNS.
	// +optional
	DNS bool `json:"dns,omitempty"`
	// Restarts counts restarts in the last five minutes.
	// +optional
	Restarts int32 `json:"restarts,omitempty"`
	// Leases is the number of DHCP leases held.
	// +optional
	Leases int32 `json:"leases,omitempty"`
}

// TenantCounts is an amount of each resource kind a tenant holds or may hold.
// The JSON names match TenantQuota.
type TenantCounts struct {
	VMs                 int32 `json:"vms,omitempty"`
	Gateways            int32 `json:"gateways,omitempty"`
	VNIs                int32 `json:"vnis,omitempty"`
	FloatingIPs         int32 `json:"floatingIPs,omitempty"`
	PublicAddressRanges int32 `json:"publicAddressRanges,omitempty"`
	// LoadBalancers counts VPC load balancers only. A gateway-engine load
	// balancer makes no VPC resource and counts zero.
	LoadBalancers int32 `json:"loadBalancers,omitempty"`
	// SiteVPNs counts VPC VPN gateways: site VPNs run by the VPC service.
	SiteVPNs int32 `json:"siteVPNs,omitempty"`
	// Networks counts the networks the tenant made itself, from the networks
	// that carry its tenant label.
	Networks int32 `json:"networks,omitempty"`
}

// TenantGrant records what the operator admitted for one object on behalf of a
// tenant. It lives in the object's own status, so counts survive an operator
// restart.
type TenantGrant struct {
	// Tenant is the name of the Tenant the object was admitted under.
	Tenant string `json:"tenant"`

	// Counts is what this object holds against the tenant's quota.
	Counts TenantCounts `json:"counts"`
}
