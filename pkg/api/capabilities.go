package api

import (
	"context"
)

// Capabilities that loxilb-inference-gateway reports in GET
// /netlox/v1/status/capabilities and not in the version's features.
const (
	// CapabilityFrontendClientCACertID - the gateway takes
	// mtls_frontend.client_ca_cert_id on a rule.
	CapabilityFrontendClientCACertID = "frontend_client_ca_cert_id"
	// CapabilityBackendTLSVerify - the gateway takes
	// mtls_backend.verify_server_cert, backend_ca_cert_id,
	// backend_client_cert_id and backend_tls_server_name on a rule.
	CapabilityBackendTLSVerify = "backend_tls_verify"
)

// CapabilityStatus - whether the gateway can serve one optional capability.
type CapabilityStatus struct {
	Name string `json:"name"`
	// Ready - the gateway admits use of it now. When false, every use is
	// refused with 412 until the deployment changes.
	Ready bool `json:"ready"`
	// Reason, ReasonCode - why not, when not ready.
	Reason     string `json:"reason,omitempty"`
	ReasonCode string `json:"reason_code,omitempty"`
	// Limit, InUse - for a capability with a budget, its size and how much
	// of it is held.
	Limit *int64 `json:"limit,omitempty"`
	InUse *int64 `json:"in_use,omitempty"`
}

// CapabilityStatusList - the answer to GET /netlox/v1/status/capabilities.
type CapabilityStatusList struct {
	Capabilities []CapabilityStatus `json:"capabilities"`
}

func (c *CapabilityStatusList) GetKeyStruct() LoxiModel {
	return nil
}

// Ready - whether the list has name and says it is ready. A capability not
// in the list is one this build does not have.
func (c *CapabilityStatusList) Ready(name string) bool {
	if c == nil {
		return false
	}
	for _, capability := range c.Capabilities {
		if capability.Name == name {
			return capability.Ready
		}
	}

	return false
}

// CapabilitiesAPI - GET /netlox/v1/status/capabilities of
// loxilb-inference-gateway.
type CapabilitiesAPI struct {
	resource string
	client   *RESTClient
}

func newCapabilitiesAPI(r *RESTClient) *CapabilitiesAPI {
	return &CapabilitiesAPI{resource: "status/capabilities", client: r}
}

// Get - the capabilities the gateway reports. The gateway answers 200 and
// says in each entry whether it is ready. A build without the endpoint, and
// plain loxilb, answer 404 (IsNotFound), which means none of them.
func (a *CapabilitiesAPI) Get(ctx context.Context) (*CapabilityStatusList, error) {
	list := &CapabilityStatusList{}
	resp := a.client.GET(a.resource).Do(ctx).requireOK().UnMarshal(list)
	if resp.err != nil {
		return nil, resp.err
	}

	return list, nil
}
