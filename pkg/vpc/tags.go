package vpc

import (
	"regexp"
	"strings"
)

// Tag key constants for operator-managed VPC resources.
const (
	TagOperatorManaged = "rovs-operator:true"
	TagClusterPrefix   = "rovs-cluster:"
	TagResourcePrefix  = "rovs-resource-type:"
	TagOwnerPrefix     = "rovs-owner:"
	TagTenantPrefix    = "rovs-tenant:"
)

// validTagValueRe matches IBM Cloud tag-safe characters: lowercase alphanumeric, dash, underscore, colon, dot.
var validTagValueRe = regexp.MustCompile(`[^a-z0-9\-_:.]`)

// BuildTags constructs the standard set of tags for an operator-managed VPC resource.
func BuildTags(clusterID, resourceType, ownerKind, ownerName string) []string {
	tags := []string{TagOperatorManaged}

	if clusterID != "" {
		tags = append(tags, TagClusterPrefix+sanitizeTagValue(clusterID))
	}
	if resourceType != "" {
		tags = append(tags, TagResourcePrefix+sanitizeTagValue(resourceType))
	}
	if ownerKind != "" && ownerName != "" {
		tags = append(tags, OwnerTag(ownerKind, ownerName))
	}

	return tags
}

// OwnerTag is the tag that records which custom resource made a VPC resource.
func OwnerTag(ownerKind, ownerName string) string {
	return TagOwnerPrefix + sanitizeTagValue(ownerKind) + ":" + sanitizeTagValue(ownerName)
}

// HasTag reports whether tags contains want, ignoring case and surrounding spaces.
func HasTag(tags []string, want string) bool {
	want = strings.ToLower(want)
	for _, t := range tags {
		if strings.ToLower(strings.TrimSpace(t)) == want {
			return true
		}
	}
	return false
}

// sanitizeTagValue normalizes a value for IBM Cloud tag format compliance.
// IBM Cloud user tags must be lowercase, 1-128 characters, and may contain
// alphanumeric characters, dashes, underscores, colons, and dots.
func sanitizeTagValue(s string) string {
	s = strings.ToLower(s)
	s = validTagValueRe.ReplaceAllString(s, "-")
	if len(s) > 128 {
		s = s[:128]
	}
	return s
}
