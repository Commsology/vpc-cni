package vpcvm

import (
	"crypto/rand"
	"fmt"
)

// generateMAC returns a random locally-administered, unicast MAC (02:xx:...).
func generateMAC() string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return fmt.Sprintf("02:%02x:%02x:%02x:%02x:%02x", b[0], b[1], b[2], b[3], b[4])
}
