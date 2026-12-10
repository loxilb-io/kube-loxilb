package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
)

func TestCapabilitiesReady(t *testing.T) {
	c := readBackClient(t, certAnswer(t, http.MethodGet, "/netlox/v1/status/capabilities", http.StatusOK,
		`{"capabilities":[
			{"name":"frontend_client_ca_cert_id","ready":true},
			{"name":"backend_tls_verify","ready":false,"reason_code":"BACKEND_TLS_NOT_BUILT","reason":"built without client-certificate support"},
			{"name":"lb_allowed_sources","ready":true,"limit":29,"in_use":3}]}`, nil))

	list, err := c.Capabilities().Get(context.Background())
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	for name, want := range map[string]bool{
		CapabilityFrontendClientCACertID: true,
		CapabilityBackendTLSVerify:       false,
		"kv_exact_vllm":                  false, // not in the list
	} {
		if got := list.Ready(name); got != want {
			t.Errorf("Ready(%s) = %v, want %v", name, got, want)
		}
	}
	if s := list.Capabilities[2]; s.Limit == nil || *s.Limit != 29 || s.InUse == nil || *s.InUse != 3 {
		t.Errorf("budget = %+v", s)
	}
	if s := list.Capabilities[1]; s.ReasonCode != "BACKEND_TLS_NOT_BUILT" {
		t.Errorf("reason code = %q", s.ReasonCode)
	}
}

// A build without the endpoint answers 404: none of the capabilities.
func TestCapabilitiesNotFound(t *testing.T) {
	c := readBackClient(t, certAnswer(t, http.MethodGet, "/netlox/v1/status/capabilities", http.StatusNotFound,
		`{"code":404,"message":"path /netlox/v1/status/capabilities was not found"}`, nil))

	list, err := c.Capabilities().Get(context.Background())
	if !IsNotFound(err) || list != nil {
		t.Fatalf("Get = %v, %v", list, err)
	}
	if list.Ready(CapabilityFrontendClientCACertID) {
		t.Error("a nil list is ready")
	}
}

// The effective TLS is read from a rule and never sent with one; the CA ID is
// sent only when set.
func TestTLSEffectiveFields(t *testing.T) {
	var model LoadBalancerModel
	if err := json.Unmarshal([]byte(`{"serviceArguments":{
		"mtls_frontend":{"client_cert_mode":"required","client_ca_cert_id":"loxilb-ingress-443-client-ca"},
		"frontend_tls_effective":{"status":"applied","client_ca":"loxilb-ingress-443-client-ca","client_cert_mode":"required","require_client_cn":false,"generation":2},
		"backend_tls_effective":{"status":"unsupported","verify":false,"ca":"none","client_cert":false,"generation":0},
		"backend_tls_server_name":"model.internal"}}`), &model); err != nil {
		t.Fatal(err)
	}
	s := model.Service
	if s.MtlsFrontend == nil || s.MtlsFrontend.ClientCaCertId != "loxilb-ingress-443-client-ca" {
		t.Errorf("mtls_frontend = %+v", s.MtlsFrontend)
	}
	if e := s.FrontendTLSEffective; e == nil || e.Status != TLSEffectiveApplied || e.ClientCa != "loxilb-ingress-443-client-ca" || e.Generation != 2 {
		t.Errorf("frontend_tls_effective = %+v", e)
	}
	if e := s.BackendTLSEffective; e == nil || e.Status != TLSEffectiveUnsupported || e.Ca != "none" {
		t.Errorf("backend_tls_effective = %+v", e)
	}
	if s.BackendTLSServerName != "model.internal" {
		t.Errorf("backend_tls_server_name = %q", s.BackendTLSServerName)
	}

	raw, err := json.Marshal(&LoadBalancerModel{Service: LoadBalancerService{MtlsFrontend: &MtlsFrontend{ClientCaCertData: "Y2E="}}})
	if err != nil {
		t.Fatal(err)
	}
	var sent struct {
		Service map[string]json.RawMessage `json:"serviceArguments"`
	}
	if err := json.Unmarshal(raw, &sent); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"frontend_tls_effective", "backend_tls_effective", "backend_tls_server_name"} {
		if _, ok := sent.Service[key]; ok {
			t.Errorf("%s went out unset", key)
		}
	}
	if string(sent.Service["mtls_frontend"]) != `{"client_ca_cert_data":"Y2E="}` {
		t.Errorf("mtls_frontend = %s", sent.Service["mtls_frontend"])
	}
}
