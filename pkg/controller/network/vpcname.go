package network

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const (
	vpcNameMaxLen  = 63
	vpcNameHashLen = 16
)

// VPCName builds the name of a VPC resource the operator creates for a
// Kubernetes object: rovs-<cluster>-<kind>-<namespace>-<name>-<hash>. kind is
// a fixed per-controller segment (for example "ng-fip" or "vni"), so
// different controllers never overlap. Uniqueness comes from the hash of
// cluster, kind, namespace and name, not from the readable part, so "a-b"/"c"
// and "a"/"b-c" stay distinct. namespace is empty for cluster-scoped owners.
// The readable part is cut to fit the 63-character VPC limit; the hash is not.
func VPCName(clusterID, kind, namespace, name string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{clusterID, kind, namespace, name}, "\x00")))
	tail := "-" + hex.EncodeToString(sum[:])[:vpcNameHashLen]

	head := vpc.NamePrefix(clusterID) + vpc.NameSegment(kind)
	if len(head)+len(tail) > vpcNameMaxLen {
		head = strings.TrimRight(head[:vpcNameMaxLen-len(tail)], "-")
		return head + tail
	}

	readable := vpc.NameSegment(namespace + "-" + name)
	room := vpcNameMaxLen - len(head) - len(tail) - 1
	if room <= 0 || readable == "" {
		return head + tail
	}
	if len(readable) > room {
		readable = strings.TrimRight(readable[:room], "-")
	}
	if readable == "" {
		return head + tail
	}
	return head + "-" + readable + tail
}
