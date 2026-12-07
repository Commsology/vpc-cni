package loadbalancer

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const (
	// maxVPCNameLength is the longest name the VPC accepts.
	maxVPCNameLength = 63
	// nameHashLen is the length of the hash at the end of the name: 64 bits,
	// too long for anyone to find another namespace and name that collide.
	nameHashLen = 16
)

// GeneratedName is the VPC name of the load balancer for namespace/name:
// rovs-<cluster>-lb-<namespace>-<name>-<hash>. The hash of namespace/name
// keeps two load balancers apart when the VPC drops characters from their
// names or when the name must be cut. The operator deletes only a VPC load
// balancer with exactly this name.
func GeneratedName(clusterID, namespace, name string) string {
	sum := sha256.Sum256([]byte(namespace + "/" + name))
	suffix := "-" + hex.EncodeToString(sum[:])[:nameHashLen]
	head := vpc.NamePrefix(clusterID) + "lb-"
	seg := vpc.NameSegment(namespace) + "-" + vpc.NameSegment(name)
	if room := maxVPCNameLength - len(head) - len(suffix); len(seg) > room {
		seg = strings.TrimRight(seg[:max(room, 0)], "-")
	}
	return head + seg + suffix
}
