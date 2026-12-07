package handler

import (
	"net/http"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// AddressPrefixHandler handles VPC address prefix operations.
type AddressPrefixHandler struct {
	vpcClient    vpc.ExtendedClient
	defaultVPCID string
}

// NewAddressPrefixHandler creates a new AddressPrefixHandler.
func NewAddressPrefixHandler(vpcClient vpc.ExtendedClient, defaultVPCID string) *AddressPrefixHandler {
	return &AddressPrefixHandler{
		vpcClient:    vpcClient,
		defaultVPCID: defaultVPCID,
	}
}

// ListAddressPrefixes returns address prefixes for a VPC.
func (h *AddressPrefixHandler) ListAddressPrefixes(w http.ResponseWriter, r *http.Request) {
	prefixes, err := h.vpcClient.ListVPCAddressPrefixes(r.Context(), h.defaultVPCID)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}

	resp := make([]model.AddressPrefixResponse, len(prefixes))
	for i, p := range prefixes {
		resp[i] = model.AddressPrefixResponse{
			ID:        p.ID,
			Name:      p.Name,
			CIDR:      p.CIDR,
			Zone:      p.Zone,
			IsDefault: p.IsDefault,
		}
	}

	WriteJSON(w, http.StatusOK, resp)
}

// CreateAddressPrefix creates a new VPC address prefix.
func (h *AddressPrefixHandler) CreateAddressPrefix(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CIDR string `json:"cidr"`
		Zone string `json:"zone"`
		Name string `json:"name"`
	}
	if err := ReadJSON(r, &req); err != nil {
		writeBadBody(w, err)
		return
	}

	if req.CIDR == "" {
		WriteError(w, http.StatusBadRequest, "cidr is required", "MISSING_CIDR")
		return
	}
	if req.Zone == "" {
		WriteError(w, http.StatusBadRequest, "zone is required", "MISSING_ZONE")
		return
	}

	prefix, err := h.vpcClient.CreateVPCAddressPrefix(r.Context(), vpc.CreateAddressPrefixOptions{
		VPCID: h.defaultVPCID,
		CIDR:  req.CIDR,
		Zone:  req.Zone,
		Name:  req.Name,
	})
	if err != nil {
		writeInternalError(w, r, err)
		return
	}

	WriteJSON(w, http.StatusCreated, model.AddressPrefixResponse{
		ID:        prefix.ID,
		Name:      prefix.Name,
		CIDR:      prefix.CIDR,
		Zone:      prefix.Zone,
		IsDefault: prefix.IsDefault,
	})
}
