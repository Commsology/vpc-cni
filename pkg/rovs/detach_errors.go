package rovs

import "strings"

// IsAlreadyDetached reports whether a detach error means the VNI is not
// attached. "Not found" counts only when it names the attachment or the VNI;
// a missing worker or cluster is a real failure.
func IsAlreadyDetached(err error) bool {
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "not attached") {
		return true
	}
	if !strings.Contains(msg, "not found") {
		return false
	}
	return strings.Contains(msg, "attachment") || strings.Contains(msg, "network interface") || strings.Contains(msg, "vni")
}
