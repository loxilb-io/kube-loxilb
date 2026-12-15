package api

import (
	"context"
	"fmt"
	"net/http"
)

type EpSelect uint

const (
	// LbSelRr - select the lb end-points based on round-robin
	LbSelRr EpSelect = iota
	// LbSelHash - select the lb end-points based on hashing
	LbSelHash
	// LbSelPrio - select the lb based on weighted round-robin
	LbSelPrio
	// LbSelRrPersist - persist connectons from same client
	LbSelRrPersist
	// LbSelLeastConnections - select client based on least connections
	LbSelLeastConnections
	// LbSelN2 - select client based on N2 interface contents
	LbSelN2
	// LbSelN3 - select client based on N3 interface contents
	LbSelN3
	// 7 - reserved by loxilb (was QUIC selection). Kept as a hole so the
	// constants below keep the values loxilb actually assigns.
	_
	// LbSelCHWBL - Consistent Hash with Bounded Loads, for prefix-cache aware
	// routing. loxilb-inference-gateway only, and fullproxy only.
	LbSelCHWBL
	// LbSelGPUAware - GPU-aware selection for LLM workloads.
	// loxilb-inference-gateway only, and fullproxy only.
	LbSelGPUAware
	// LbSelWRRHash - Weighted Consistent Hash with Bounded Loads.
	// loxilb-inference-gateway only, and fullproxy only.
	LbSelWRRHash
)

// IsInferenceGatewayOnly - whether this selector exists only in
// loxilb-inference-gateway. These also require mode=fullproxy: they are
// implemented in the userspace sockproxy, and outside fullproxy the kernel
// selector matches no case and black-holes every connection.
func (s EpSelect) IsInferenceGatewayOnly() bool {
	return s == LbSelCHWBL || s == LbSelGPUAware || s == LbSelWRRHash
}

type LbMode int32

const (
	LBModeNotSupported = iota - 1
	LBModeDefault
	LBModeOneArm
	LBModeFullNat
	LBModeDsr
	LBModeFullProxy
	LBModeHostOneArm
)

type LbOP int32

const (
	// LBOPAdd - Add te LB rule (replace if existing)
	LBOPAdd LbOP = iota
	// LBOPAttach - Attach End-Points
	LBOPAttach
	// LBOPDetach - Detach End-Points
	LBOPDetach
)

type BackendProtocolType string

const (
	// BackendProtocolHTTP1 - HTTP/1.1 protocol
	BackendProtocolHTTP1 BackendProtocolType = "http1"
	// BackendProtocolHTTP2 - HTTP/2 protocol
	BackendProtocolHTTP2 BackendProtocolType = "http2"
)

// IsValid checks if the backend protocol is valid
func (b BackendProtocolType) IsValid() bool {
	return b == "" || b == BackendProtocolHTTP1 || b == BackendProtocolHTTP2
}

type PathMatchModeType string

const (
	// PathMatchModePrefix - prefix match mode
	PathMatchModePrefix PathMatchModeType = "prefix"
	// PathMatchModeExact - exact match mode
	PathMatchModeExact PathMatchModeType = "exact"
)

// IsValid checks if the path match mode is valid
func (p PathMatchModeType) IsValid() bool {
	return p == "" || p == PathMatchModePrefix || p == PathMatchModeExact
}

// MtlsFrontend - Frontend mTLS configuration (client certificate verification)
type MtlsFrontend struct {
	// ClientCertMode - Client certificate mode: "disabled", "optional", "required"
	ClientCertMode *string `json:"client_cert_mode,omitempty"`
	// ClientCaPath - Client CA certificate file path
	ClientCaPath string `json:"client_ca_path,omitempty"`
	// ClientCaCertData - Base64 encoded client CA certificate data (for K8s secrets)
	ClientCaCertData string `json:"client_ca_cert_data,omitempty"`
	// ClientCaCertId - loxilb-inference-gateway only: the /config/cert ID
	// (usage "ca") of the CA bundle. The gateway refuses it with 400 alongside
	// ClientCaPath or ClientCaCertData. A build takes it when it reports
	// CapabilityFrontendClientCACertID ready.
	ClientCaCertId string `json:"client_ca_cert_id,omitempty"`
	// RequireClientCn - Enable Common Name (CN) verification
	RequireClientCn *bool `json:"require_client_cn,omitempty"`
	// ClientCnPattern - CN pattern for verification (supports wildcard, e.g., "*.corp.com")
	ClientCnPattern string `json:"client_cn_pattern,omitempty"`
}

// MtlsBackend - Backend mTLS configuration (backend server authentication for E2E HTTPS)
type MtlsBackend struct {
	// VerifyServerCert - Enable backend server certificate verification
	VerifyServerCert *bool `json:"verify_server_cert,omitempty"`
	// BackendCaPath - Backend CA certificate file path
	BackendCaPath string `json:"backend_ca_path,omitempty"`
	// ClientCertPath - LoxiLB client certificate file path
	ClientCertPath string `json:"client_cert_path,omitempty"`
	// ClientKeyPath - LoxiLB client key file path
	ClientKeyPath string `json:"client_key_path,omitempty"`
	// ClientCertData - Base64 encoded client certificate data
	ClientCertData string `json:"client_cert_data,omitempty"`
	// ClientKeyData - Base64 encoded client key data
	ClientKeyData string `json:"client_key_data,omitempty"`
}

// TLS effective status values: whether a rule's listener runs the TLS policy
// the rule asks for.
const (
	// TLSEffectiveApplied - it does.
	TLSEffectiveApplied = "applied"
	// TLSEffectivePending - the rule has no listener in the data plane yet.
	TLSEffectivePending = "pending"
	// TLSEffectiveFailed - the listener runs another policy, which the other
	// members describe: it could not load material replaced under the same
	// ID, or a restored rule disagrees with the rules on its listener.
	TLSEffectiveFailed = "failed"
	// TLSEffectiveUnsupported - the gateway was built without
	// client-certificate support.
	TLSEffectiveUnsupported = "unsupported"
)

// FrontendTLSEffective - how the listener of a rule verifies its clients, as
// loxilb-inference-gateway reports it on GET for mode=4 rules with security 1
// or 2. Read only: the gateway ignores it on input. Rules that share a listener
// report the same one.
type FrontendTLSEffective struct {
	// Status - one of the TLSEffective values.
	Status string `json:"status,omitempty"`
	// ClientCa - the certificate ID of the CA bundle, "inline" for one sent in
	// client_ca_cert_data, otherwise its file path; "none" when no client
	// certificate is verified.
	ClientCa        string `json:"client_ca,omitempty"`
	ClientCertMode  string `json:"client_cert_mode,omitempty"`
	RequireClientCn bool   `json:"require_client_cn"`
	ClientCnPattern string `json:"client_cn_pattern,omitempty"`
	// Generation - how many times the listener's frontend context was
	// replaced in place.
	Generation int64 `json:"generation"`
}

// BackendTLSEffective - the TLS policy of the leg from a rule's listener to
// its endpoints, as loxilb-inference-gateway reports it on GET for mode=4
// rules with security=2. Read only, like FrontendTLSEffective.
type BackendTLSEffective struct {
	// Status - one of the TLSEffective values.
	Status string `json:"status,omitempty"`
	// Verify - endpoint certificates are verified.
	Verify bool `json:"verify"`
	// Ca - the certificate ID of the CA bundle in use, or "none".
	Ca string `json:"ca,omitempty"`
	// ClientCert - a client certificate is presented to endpoints.
	ClientCert   bool   `json:"client_cert"`
	ClientCertId string `json:"client_cert_id,omitempty"`
	// ServerName - sent as SNI and expected of an endpoint's certificate;
	// empty when the endpoint's address is expected.
	ServerName string `json:"server_name,omitempty"`
	// Generation - how many times the listener's backend context was
	// replaced in place.
	Generation int64 `json:"generation"`
}

type LoadBalancerListModel struct {
	Item []LoadBalancerModel `json:"lbAttr"`
}

func (lbListModel *LoadBalancerListModel) GetKeyStruct() LoxiModel {
	return nil
}

type LbAllowedSrcIPArg struct {
	// Prefix - Allowed Prefix
	Prefix string `json:"prefix"`
}

type LoadBalancerModel struct {
	Service      LoadBalancerService    `json:"serviceArguments"`
	SecondaryIPs []LoadBalancerSecIp    `json:"secondaryIPs"`
	SrcIPs       []LbAllowedSrcIPArg    `json:"allowedSources"`
	Endpoints    []LoadBalancerEndpoint `json:"endpoints"`
}

func (lbModel *LoadBalancerModel) GetKeyStruct() LoxiModel {
	return &lbModel.Service
}

type LoadBalancerService struct {
	ExternalIP      string              `json:"externalIP" key:"externalipaddress"`
	PrivateIP       string              `json:"privateIP" key:"privateipaddress"`
	Port            uint16              `json:"port" key:"port"`
	Protocol        string              `json:"protocol" key:"protocol"`
	Sel             EpSelect            `json:"sel"`
	Mode            LbMode              `json:"mode"`
	BGP             bool                `json:"BGP" options:"bgp"`
	Monitor         bool                `json:"Monitor"`
	Timeout         uint32              `json:"inactiveTimeOut"`
	Block           uint32              `json:"block" options:"block"`
	Managed         bool                `json:"managed,omitempty"`
	ProbeType       string              `json:"probetype"`
	ProbePort       uint16              `json:"probeport"`
	ProbeReq        string              `json:"probereq"`
	ProbeResp       string              `json:"proberesp"`
	ProbeRetries    int32               `json:"probeRetries,omitempty"`
	ProbeTimeout    uint32              `json:"probeTimeout,omitempty"`
	Security        int32               `json:"security,omitempty"`
	Name            string              `json:"name,omitempty"`
	ID              string              `json:"id,omitempty"` // gateway only; set per peer by installLB
	Oper            LbOP                `json:"oper,omitempty"`
	Host            string              `json:"host,omitempty" key:"hosturl"`
	PpV2            bool                `json:"proxyprotocolv2,omitempty"`
	Egress          bool                `json:"egress,omitempty"`
	Snat            bool                `json:"snat,omitempty"`
	PathPrefix      string              `json:"path_prefix,omitempty"`
	BackendProtocol BackendProtocolType `json:"backend_protocol,omitempty"`
	PathMatchMode   PathMatchModeType   `json:"path_match_mode,omitempty"`
	MtlsFrontend    *MtlsFrontend       `json:"mtls_frontend,omitempty"`
	MtlsBackend     *MtlsBackend        `json:"mtls_backend,omitempty"`
	// FrontendTLSEffective, BackendTLSEffective - what the gateway's listener
	// runs, on GET only. Never set them on a rule sent: the gateway ignores
	// them, and they say nothing about what was asked for, so a rule read back
	// is not compared on them.
	FrontendTLSEffective *FrontendTLSEffective `json:"frontend_tls_effective,omitempty"`
	BackendTLSEffective  *BackendTLSEffective  `json:"backend_tls_effective,omitempty"`
	// GatewayRoute - the rule serves an HTTPRoute directly on a Gateway
	// listener. Never sent: kube-loxilb keeps it to send such a rule to
	// loxilb-inference-gateway peers only.
	GatewayRoute bool `json:"-"`
	// NoEndpointStatus - for a gateway route sent without endpoints, the
	// status the gateway answers the requests it matches with: 503 when its
	// backend has no ready endpoint, 500 when its backend is invalid. Sent
	// only with no endpoints, to a peer listing FeatureNoEndpointRule.
	NoEndpointStatus int32 `json:"no_endpoint_status,omitempty"`
	// ForwardedFor - the gateway writes X-Forwarded-For, X-Forwarded-Proto and
	// X-Forwarded-Host on every request the rule takes: the client socket's
	// peer address, the scheme of the client connection and the request's
	// own Host, after removing what the client sent under those names. The
	// value belongs to the rule, so rules sharing a listener may differ.
	// Only a fullproxy, IPv4, tcp rule whose backend_protocol is http1 may
	// set it, and not with sockMapMode both or request; the gateway refuses
	// any other (400). Read back true when set and absent otherwise. It is
	// for the caller to send it only to a peer listing FeatureForwardedFor.
	ForwardedFor bool `json:"forwarded_for,omitempty"`

	// AIArgs - loxilb-inference-gateway-only fields. Embedded, not named,
	// because they sit flat inside serviceArguments on the wire. Promoted
	// access means callers write svc.KvExactMode as if it were declared here.
	AIArgs
	// GatewayArgs - gateway-only limits, member timeouts and TLS/HSTS policy.
	GatewayArgs
	// GatewayTLSLists - the two gateway-only list fields, kept apart so the
	// two structs above stay comparable.
	GatewayTLSLists
}

func (lbService *LoadBalancerService) GetKeyStruct() LoxiModel {
	return lbService
}

type LoadBalancerEndpoint struct {
	EndpointIP string `json:"endpointIP"`
	TargetPort uint16 `json:"targetPort"`
	Weight     uint8  `json:"weight"`
	State      string `json:"state"`
	Counter    string `json:"counter"`

	// --- loxilb-inference-gateway only: P/D disaggregation ---

	// EpRole - 0=normal, 1=prefill, 2=decode. Only meaningful when the service
	// sets pd_disagg_mode.
	//
	// Keep this (and every other field here) a value type: StripAIFields relies
	// on a shallow slices.Clone to detach the per-client payload, which only
	// holds while the element contains no pointers.
	EpRole int32 `json:"ep_role,omitempty"`
	// NixlPort - NIXL side-channel port for KV-cache transfer. 0 means reuse
	// TargetPort. Must match the engine's VLLM_NIXL_SIDE_CHANNEL_PORT.
	NixlPort int32 `json:"nixl_port,omitempty"`

	// EndpointProbe - gateway-only health-monitor fields. Embedded because the
	// wire shape is flat inside each endpoint object.
	EndpointProbe
}

type LoadBalancerSecIp struct {
	SecondaryIP string `json:"secondaryIP"`
}

type LoadBalancerAPI struct {
	resource  string
	provider  string
	version   string
	deleteKey []string
	client    *RESTClient
	APICommonFunc
}

func newLoadBalancerAPI(r *RESTClient) *LoadBalancerAPI {
	return &LoadBalancerAPI{
		resource:  "config/loadbalancer",
		deleteKey: []string{"externalipaddress", "port", "protocol"},
		provider:  r.provider,
		version:   r.version,
		client:    r,
	}
}

func (l *LoadBalancerAPI) GetModel() LoxiModel {
	return &LoadBalancerModel{}
}

func (l *LoadBalancerAPI) GetListModel() LoxiModel {
	return &LoadBalancerListModel{}
}

func (l *LoadBalancerAPI) Get(ctx context.Context, name string) (LoxiModel, error) {
	lbModel := l.GetModel()

	resp := l.client.GET(l.resource).SubResource(name).Do(ctx).UnMarshal(lbModel)
	if resp.err != nil {
		fmt.Println(resp.err)
		return lbModel, resp.err
	}

	return lbModel, nil
}

func (l *LoadBalancerAPI) List(ctx context.Context) (*LoadBalancerListModel, error) {
	lbListModel := &LoadBalancerListModel{}

	resp := l.client.GET(l.resource).SubResource("all").Do(ctx).UnMarshal(lbListModel)
	if resp.err != nil {
		fmt.Println(resp.err)
		return lbListModel, resp.err
	}

	return lbListModel, nil
}

func (l *LoadBalancerAPI) Create(ctx context.Context, lbModel LoxiModel) error {
	resp := l.client.POST(l.resource).Body(lbModel).Do(ctx)
	if resp.err != nil {
		return resp.err
	}
	return nil
}

// deleteAnyHost - what the /hosturl/ form of a delete carries for a rule
// without a host.
const deleteAnyHost = "any"

// Delete - remove a rule from loxilb.
//
// The URL has to name every field loxilb keys the rule by, and that is more
// than the L4 tuple. AddLbRule and DeleteLbRule build the key as
// <hostUrl><port><l3><l4>, and loxilb-inference-gateway folds path_prefix,
// path_match_mode and model_name into it as well. A URL that leaves any of
// them out looks up a key that was never inserted, which comes back as 404
// "no-rule error": the rule stays programmed, and a caller that reads 404 as
// a rule already gone never learns of it.
//
// A rule with no host and no path keeps the plain L4 URL, which is every
// ordinary service. One with either goes through the /hosturl/ form, which
// carries the rest as query params, model_name among them. That is what
// separates two rules sharing a VIP and port under different model names: a
// delete that omits model_name matches only the rule naming no model, so
// sending it is what stops one pool's teardown from taking the other pool's
// rule with it.
//
// A rule with a path and no host - a route without hostnames, an inference
// rule that takes every Host - is named there by the host "any", which the
// gateway reads as none. The plain URL cannot name its path.
func (l *LoadBalancerAPI) Delete(ctx context.Context, lbModel LoxiModel) error {
	queryParam, err := l.MakeQueryParam(lbModel)
	if err != nil {
		return err
	}

	deleteKey := l.deleteKey
	keyModel := lbModel
	if service, ok := lbModel.GetKeyStruct().(*LoadBalancerService); ok && (service.Host != "" || service.PathPrefix != "") {
		deleteKey = append([]string{"hosturl"}, deleteKey...)
		queryParam["path_prefix"] = service.PathPrefix
		queryParam["path_match_mode"] = string(service.PathMatchMode)
		if service.ModelName != "" {
			queryParam["model_name"] = service.ModelName
		}
		if service.Host == "" {
			// On a copy: the caller's rule keeps no host.
			anyHost := *service
			anyHost.Host = deleteAnyHost
			keyModel = &anyHost
		}
	}

	subresources, err := l.MakeDeletedSubResource(deleteKey, keyModel)
	if err != nil {
		return err
	}

	resp := l.client.DELETE(l.resource).SubResource(subresources).Query(queryParam).Body(lbModel).Do(ctx)
	if resp.statusCode != http.StatusOK {
		if resp.err != nil {
			return resp.err
		}
	}

	return nil
}

func (l *LoadBalancerAPI) DeleteByName(ctx context.Context, name string) error {
	resp := l.client.DELETE(l.resource).SubResource("name").SubResource(name).Do(ctx)
	if resp.statusCode != http.StatusOK {
		if resp.err != nil {
			return resp.err
		}
	}

	return nil
}
