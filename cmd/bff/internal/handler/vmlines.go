package handler

import (
	"fmt"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
)

// vmLines writes the Out and In lines of a VM card from the VM's path, so the
// card and the path view always agree. For each line the first rule that
// applies wins. A pod-network interface decides a line only when every
// interface is on the pod network. A line that names a way out or in is
// not-checked, not ok, when any step in its direction is not checked, so its
// dot is the roll-up of that direction.
func vmLines(p model.VMPath, vm VMInfo) (out, in model.MapVMLine) {
	if l, ok := vmRunLine(vm); ok {
		return l, l
	}
	if len(vm.Interfaces) == 0 {
		l := model.MapVMLine{State: p.State, Text: p.Summary}
		return l, l
	}
	pods := map[string]bool{}
	allPod := true
	for _, i := range vm.Interfaces {
		pods[i.Name] = i.Pod
		allPod = allPod && i.Pod
	}
	var ifaces []model.InterfacePath
	for _, ip := range p.Interfaces {
		if !pods[ip.Interface] {
			ifaces = append(ifaces, ip)
		}
	}
	return outLine(ifaces, allPod), inLine(ifaces, allPod)
}

// vmRunLine is the line for a stopped or starting VM, which comes before any
// path rule.
func vmRunLine(vm VMInfo) (model.MapVMLine, bool) {
	h := localNetVMHop(vm, VMInterface{})
	switch {
	case h.State == model.HopNone:
		return model.MapVMLine{State: model.HopNone, Text: "stopped"}, true
	case h.Reason == reasonVMStarting:
		return model.MapVMLine{State: model.HopNotChecked, Text: "starting"}, true
	}
	return model.MapVMLine{}, false
}

func outLine(ifaces []model.InterfacePath, allPod bool) model.MapVMLine {
	for _, state := range []string{model.HopBroken, model.HopWarning} {
		if h, ok := firstHop(ifaces, outbound, state); ok {
			return model.MapVMLine{State: state, Text: h.Reason}
		}
	}
	_, unchecked := firstHop(ifaces, outbound, model.HopNotChecked)
	for _, ip := range ifaces {
		for _, h := range ip.Outbound {
			if h.Kind == "exit" && h.State == model.HopOK {
				return model.MapVMLine{State: okUnless(unchecked), Text: strings.TrimPrefix(h.Reason, "out through ")}
			}
		}
	}
	if allPod {
		return model.MapVMLine{State: model.HopNotChecked, Text: "cluster network (not checked)"}
	}
	if text, ok := notCheckedText(ifaces, outbound); ok {
		return model.MapVMLine{State: model.HopNotChecked, Text: text}
	}
	return model.MapVMLine{State: model.HopNone, Text: "internal only"}
}

func inLine(ifaces []model.InterfacePath, allPod bool) model.MapVMLine {
	var blocked, allowed []model.InboundEntry
	_, unchecked := firstHop(ifaces, inbound, model.HopNotChecked)
	for _, ip := range ifaces {
		for _, e := range ip.InboundEntries {
			switch e.State {
			case model.HopBroken:
				blocked = append(blocked, e)
			case model.HopOK:
				allowed = append(allowed, e)
			case model.HopNotChecked:
				unchecked = true
			}
		}
	}
	if len(blocked) > 0 {
		e := blocked[0]
		return model.MapVMLine{State: model.HopBroken, Text: entryLabel(e) + " blocked: " + blockedReason(e) + moreSuffix(len(blocked)-1)}
	}
	if h, ok := firstHop(ifaces, inbound, model.HopBroken); ok {
		return model.MapVMLine{State: model.HopBroken, Text: h.Reason}
	}
	if len(allowed) > 0 {
		var parts []string
		for _, e := range allowed[:min(2, len(allowed))] {
			parts = append(parts, entryLabel(e)+" via "+strings.TrimPrefix(e.Via, "floating IP "))
		}
		return model.MapVMLine{State: okUnless(unchecked), Text: strings.Join(parts, ", ") + moreSuffix(len(allowed)-2)}
	}
	if allPod {
		return model.MapVMLine{State: model.HopNotChecked, Text: "not checked"}
	}
	if text, ok := notCheckedText(ifaces, inbound); ok {
		return model.MapVMLine{State: model.HopNotChecked, Text: text}
	}
	return model.MapVMLine{State: model.HopNone, Text: "no inbound path"}
}

// okUnless is ok, or not-checked when a step in the same direction is.
func okUnless(unchecked bool) string {
	if unchecked {
		return model.HopNotChecked
	}
	return model.HopOK
}

// notCheckedText is the reason of the first not-checked hop. On a network
// this tool does not manage the line says only that; the path view keeps the
// detail of what was found.
func notCheckedText(ifaces []model.InterfacePath, hops func(model.InterfacePath) []model.Hop) (string, bool) {
	for _, ip := range ifaces {
		if h, ok := firstHop([]model.InterfacePath{ip}, hops, model.HopNotChecked); ok {
			if notManagedInterface(ip) {
				return reasonNotManaged, true
			}
			return h.Reason, true
		}
	}
	return "", false
}

// notManagedInterface: the interface is on a network that the path engine
// judges as case D (not managed, or not known).
func notManagedInterface(ip model.InterfacePath) bool {
	switch ip.Management {
	case ManagementManaged, ManagementAdopted, ManagementLayer2:
		return false
	}
	return true
}

func outbound(ip model.InterfacePath) []model.Hop { return ip.Outbound }

func inbound(ip model.InterfacePath) []model.Hop { return ip.Inbound }

// firstHop is the first hop in the given state, interface by interface in the
// VM's spec order.
func firstHop(ifaces []model.InterfacePath, hops func(model.InterfacePath) []model.Hop, state string) (model.Hop, bool) {
	for _, ip := range ifaces {
		for _, h := range hops(ip) {
			if h.State == state {
				return h, true
			}
		}
	}
	return model.Hop{}, false
}

// entryLabel is "<protocol> <port>", or the protocol alone with no port.
func entryLabel(e model.InboundEntry) string {
	if e.Port == "" {
		return e.Protocol
	}
	return e.Protocol + " " + e.Port
}

// blockedReason is the short form of what blocked an inbound entry.
func blockedReason(e model.InboundEntry) string {
	switch {
	case strings.Contains(e.Reason, "security group"):
		return "gateway security group"
	case strings.Contains(e.Reason, "firewall"):
		return "gateway firewall"
	}
	return e.Reason
}

func moreSuffix(n int) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf(" +%d more", n)
}
