package vpcvm

import (
	"fmt"
	"strings"
)

// CloudInitIP is one interface's IP config for cloud-init networkData.
type CloudInitIP struct {
	IP           string
	MAC          string
	Name         string
	PrefixLength int      // 0 falls back to 24
	Gateway      string   // empty omits the default route
	Nameservers  []string // empty omits the nameservers block
}

// InjectCloudInitNetwork injects IP config into the VM's cloudInitNoCloud networkData.
func InjectCloudInitNetwork(vmObj map[string]interface{}, entries []CloudInitIP) {
	if len(entries) == 0 {
		return
	}

	// Build cloud-init v2 network config for all LocalNet interfaces.
	// Use MAC-based matching so the config works regardless of guest interface
	// naming (eth0 vs enp1s0 etc).
	var ethernets strings.Builder
	for i, entry := range entries {
		if entry.IP == "" || entry.MAC == "" {
			continue
		}
		// Use network name as the config ID (or fallback to index-based name)
		ifID := entry.Name
		if ifID == "" {
			ifID = fmt.Sprintf("localnet%d", i)
		}
		prefix := entry.PrefixLength
		if prefix == 0 {
			prefix = 24
		}

		fmt.Fprintf(&ethernets, "  %s:\n", ifID)
		ethernets.WriteString("    match:\n")
		fmt.Fprintf(&ethernets, "      macaddress: \"%s\"\n", strings.ToLower(entry.MAC))
		ethernets.WriteString("    addresses:\n")
		fmt.Fprintf(&ethernets, "      - %s/%d\n", entry.IP, prefix)
		if entry.Gateway != "" {
			ethernets.WriteString("    routes:\n")
			ethernets.WriteString("      - to: 0.0.0.0/0\n")
			fmt.Fprintf(&ethernets, "        via: %s\n", entry.Gateway)
		}
		// LocalNet guests get no DHCP (IPAM is disabled), so the resolver has to
		// be configured statically or name resolution silently fails while IP
		// traffic keeps working. Omit the key entirely when we know no servers —
		// an empty nameservers block invalidates the whole interface config.
		if len(entry.Nameservers) > 0 {
			ethernets.WriteString("    nameservers:\n")
			ethernets.WriteString("      addresses:\n")
			for _, ns := range entry.Nameservers {
				fmt.Fprintf(&ethernets, "        - %s\n", ns)
			}
		}
	}

	if ethernets.Len() == 0 {
		return
	}

	networkConfig := "version: 2\nethernets:\n" + ethernets.String()

	// Find cloudInitNoCloud volume
	volumes, _ := getNestedSlice(vmObj, "spec", "template", "spec", "volumes")
	for i, vol := range volumes {
		volMap, ok := vol.(map[string]interface{})
		if !ok {
			continue
		}
		if _, ok := volMap["cloudInitNoCloud"]; ok {
			cloudInit, _ := volMap["cloudInitNoCloud"].(map[string]interface{})
			if cloudInit == nil {
				cloudInit = map[string]interface{}{}
			}
			cloudInit["networkData"] = networkConfig
			volMap["cloudInitNoCloud"] = cloudInit
			volumes[i] = volMap
			setNestedSlice(vmObj, volumes, "spec", "template", "spec", "volumes")
			return
		}
	}
}

func getNestedSlice(obj map[string]interface{}, fields ...string) ([]interface{}, bool) {
	cur := obj
	for i, f := range fields {
		if i == len(fields)-1 {
			s, ok := cur[f].([]interface{})
			return s, ok
		}
		next, ok := cur[f].(map[string]interface{})
		if !ok {
			return nil, false
		}
		cur = next
	}
	return nil, false
}

func setNestedSlice(obj map[string]interface{}, val []interface{}, fields ...string) {
	cur := obj
	for i, f := range fields {
		if i == len(fields)-1 {
			cur[f] = val
			return
		}
		next, ok := cur[f].(map[string]interface{})
		if !ok {
			return
		}
		cur = next
	}
}
