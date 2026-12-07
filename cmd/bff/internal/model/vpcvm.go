package model

import "encoding/json"

// CreateVPCVMRequest is the request body for POST /api/v1/vpcvms.
type CreateVPCVMRequest struct {
	Name                    string            `json:"name"`
	Namespace               string            `json:"namespace"`
	VirtualMachineTemplate  json.RawMessage   `json:"virtualMachineTemplate"`
	Networks                []VPCVMNetworkReq `json:"networks"`
}

// VPCVMNetworkReq describes one network attachment for a VPCVirtualMachine.
type VPCVMNetworkReq struct {
	Name           string            `json:"name"`
	CUDNRef        string            `json:"cudnRef"`
	FloatingIP     bool              `json:"floatingIP"`
	SecurityGroups []string          `json:"securityGroups"`
	IPConfig       *VPCVMIPConfigReq `json:"ipConfig,omitempty"`
}

// VPCVMIPConfigReq mirrors api/v1alpha1.VPCVMIPConfig for the create request.
type VPCVMIPConfigReq struct {
	Mode         string `json:"mode,omitempty"`
	Address      string `json:"address,omitempty"`
	PrefixLength int    `json:"prefixLength,omitempty"`
	Gateway      string `json:"gateway,omitempty"`
}
