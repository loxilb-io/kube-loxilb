package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

const testCAPem = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"

// certAnswer - a handler that checks the method and path, keeps the body it
// was sent, and answers with status and body.
func certAnswer(t *testing.T, method, path string, status int, body string, sent *map[string]any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method || r.URL.Path != path {
			t.Errorf("got %s %s, want %s %s", r.Method, r.URL.Path, method, path)
		}
		if sent != nil {
			raw, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(raw, sent); err != nil {
				t.Errorf("request body %q: %v", raw, err)
			}
		}
		if body != "" {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func TestCertCreateReturnsTheIDOf201(t *testing.T) {
	var sent map[string]any
	c := readBackClient(t, certAnswer(t, http.MethodPost, "/netlox/v1/config/cert",
		http.StatusCreated, `{"certId":"loxilb-ingress-443-client-ca"}`, &sent))

	id, err := c.Cert().Create(context.Background(), &Cert{
		CertId: "loxilb-ingress-443-client-ca", Usage: CertUsageCA, CertPem: testCAPem,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if id != "loxilb-ingress-443-client-ca" {
		t.Errorf("id = %q", id)
	}
	// A CA has no key, and the gateway still requires the member.
	if key, ok := sent["keyPem"]; !ok || key != "" {
		t.Errorf("keyPem = %v (sent: %v), want the empty string", key, ok)
	}
	if sent["usage"] != CertUsageCA || sent["certPem"] != testCAPem {
		t.Errorf("sent %v", sent)
	}
	if _, ok := sent["hostnames"]; ok {
		t.Error("hostnames went out")
	}
}

func TestCertCreateReturnsTheIDTheGatewayMadeUp(t *testing.T) {
	var sent map[string]any
	c := readBackClient(t, certAnswer(t, http.MethodPost, "/netlox/v1/config/cert",
		http.StatusCreated, `{"certId":"5b0e6f1c-minted"}`, &sent))

	id, err := c.Cert().Create(context.Background(), &Cert{Usage: CertUsageCA, CertPem: testCAPem})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if id != "5b0e6f1c-minted" {
		t.Errorf("id = %q", id)
	}
	if _, ok := sent["certId"]; ok {
		t.Error("an empty certId went out")
	}
}

// The refusals keep their status and the gateway's reason, from `result`.
func TestCertCreateRefusals(t *testing.T) {
	for _, tc := range []struct {
		status             int
		body               string
		conflict, notFound bool
		message            string
	}{
		{http.StatusConflict,
			`{"code":409,"message":"certId \"a\" is registered; use PUT to rotate it","result":"certId \"a\" is registered; use PUT to rotate it"}`,
			true, false, `certId "a" is registered; use PUT to rotate it`},
		{http.StatusBadRequest,
			`{"code":400,"message":"Bad Request","result":"cert: keyPem must be empty for usage \"ca\", a CA bundle holds no private key"}`,
			false, false, `cert: keyPem must be empty for usage "ca", a CA bundle holds no private key`},
	} {
		c := readBackClient(t, certAnswer(t, http.MethodPost, "/netlox/v1/config/cert", tc.status, tc.body, nil))
		id, err := c.Cert().Create(context.Background(), &Cert{CertId: "a", Usage: CertUsageCA, CertPem: testCAPem})
		if err == nil || id != "" {
			t.Fatalf("HTTP %d: Create = %q, %v", tc.status, id, err)
		}
		if IsConflict(err) != tc.conflict || IsNotFound(err) != tc.notFound || StatusCodeOf(err) != tc.status {
			t.Errorf("HTTP %d: %v: conflict %v, not found %v", tc.status, err, IsConflict(err), IsNotFound(err))
		}
		if apiErr, ok := err.(*APIError); !ok || apiErr.Message != tc.message {
			t.Errorf("HTTP %d: message %q, want %q", tc.status, err, tc.message)
		}
	}
}

func TestCertGet(t *testing.T) {
	c := readBackClient(t, certAnswer(t, http.MethodGet, "/netlox/v1/config/cert/a",
		http.StatusOK, `{"certId":"a","usage":"ca","certPem":"`+strings.ReplaceAll(testCAPem, "\n", `\n`)+`","keyPem":null}`, nil))

	cert, err := c.Cert().Get(context.Background(), "a")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if cert.CertId != "a" || cert.Usage != CertUsageCA || cert.CertPem != testCAPem || cert.KeyPem != "" {
		t.Errorf("Get = %+v", cert)
	}
}

// 404 comes with no body on GET, PUT and DELETE alike.
func TestCertNotFoundWithoutABody(t *testing.T) {
	cert := &Cert{CertId: "a", Usage: CertUsageCA, CertPem: testCAPem}
	for method, call := range map[string]func(*LoxiClient) error{
		http.MethodGet: func(c *LoxiClient) error {
			got, err := c.Cert().Get(context.Background(), "a")
			if got != nil {
				t.Errorf("GET 404 read as %+v", got)
			}
			return err
		},
		http.MethodPut:    func(c *LoxiClient) error { return c.Cert().Update(context.Background(), cert) },
		http.MethodDelete: func(c *LoxiClient) error { return c.Cert().Delete(context.Background(), "a") },
	} {
		c := readBackClient(t, certAnswer(t, method, "/netlox/v1/config/cert/a", http.StatusNotFound, "", nil))
		err := call(c)
		if !IsNotFound(err) || IsConflict(err) {
			t.Errorf("%s: %v: not found %v, conflict %v", method, err, IsNotFound(err), IsConflict(err))
		}
	}
}

func TestCertUpdateTakes200WithoutABody(t *testing.T) {
	var sent map[string]any
	c := readBackClient(t, certAnswer(t, http.MethodPut, "/netlox/v1/config/cert/a", http.StatusOK, "", &sent))

	if err := c.Cert().Update(context.Background(), &Cert{CertId: "a", Usage: CertUsageCA, CertPem: testCAPem}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if sent["certPem"] != testCAPem || sent["keyPem"] != "" {
		t.Errorf("sent %v", sent)
	}
}

// A rotation the gateway stored and some listeners could not load: 400, with
// the rules in `result`. One it stored without pushing the rules again: 500.
func TestCertUpdateRefusals(t *testing.T) {
	for status, body := range map[int]string{
		http.StatusBadRequest:          `{"code":400,"message":"Bad Request","result":"cert: certId \"a\" is stored, but the data plane could not load it for r1, r2; those rules keep the previous material until the certificate is written again"}`,
		http.StatusInternalServerError: `{"code":500,"message":"Internal service error","result":"cert: certId \"a\" is stored, but the rules that refer to it could not be pushed again; they keep the previous material until the certificate is written again"}`,
	} {
		c := readBackClient(t, certAnswer(t, http.MethodPut, "/netlox/v1/config/cert/a", status, body, nil))
		err := c.Cert().Update(context.Background(), &Cert{CertId: "a", CertPem: testCAPem})
		if StatusCodeOf(err) != status || IsConflict(err) || IsNotFound(err) {
			t.Errorf("HTTP %d: %v", status, err)
		}
		if status == http.StatusBadRequest && !strings.Contains(err.Error(), "r1, r2") {
			t.Errorf("HTTP 400 lost the rules: %v", err)
		}
	}
}

func TestCertDelete(t *testing.T) {
	c := readBackClient(t, certAnswer(t, http.MethodDelete, "/netlox/v1/config/cert/a", http.StatusNoContent, "", nil))
	if err := c.Cert().Delete(context.Background(), "a"); err != nil {
		t.Fatalf("Delete 204: %v", err)
	}

	c = readBackClient(t, certAnswer(t, http.MethodDelete, "/netlox/v1/config/cert/a", http.StatusBadRequest,
		`{"code":400,"message":"Bad Request","result":"cert: certId \"a\" is in use by rule r1"}`, nil))
	err := c.Cert().Delete(context.Background(), "a")
	if !IsClientError(err) || IsNotFound(err) || IsConflict(err) || !strings.Contains(err.Error(), "in use by rule r1") {
		t.Errorf("Delete 400: %v", err)
	}
}

// An ID that, joined into the path, would name another resource is refused
// before anything is sent.
func TestCertRefusesAnIDThatLeavesThePath(t *testing.T) {
	c := readBackClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("%s %s went out", r.Method, r.URL.Path)
	})
	for _, id := range []string{"", "..", "../loadbalancer", "a/b", `a\b`, "a\x00b", strings.Repeat("x", 64)} {
		if _, err := c.Cert().Get(context.Background(), id); err == nil {
			t.Errorf("Get(%q) went through", id)
		}
		if err := c.Cert().Delete(context.Background(), id); err == nil {
			t.Errorf("Delete(%q) went through", id)
		}
		if err := c.Cert().Update(context.Background(), &Cert{CertId: id, CertPem: testCAPem}); err == nil {
			t.Errorf("Update(%q) went through", id)
		}
	}
	if err := validateCertID(strings.Repeat("x", 63)); err != nil {
		t.Errorf("63 bytes: %v", err)
	}
}

// ByStatus is the certificate API's own: an older endpoint still reads 201 as
// a refusal, as it did.
func TestOtherRequestsStillWantSuccess(t *testing.T) {
	c := readBackClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	})
	if err := c.JWTAuthProfile().Create(context.Background(), &JWTAuthProfileModel{Name: "kc"}); StatusCodeOf(err) != http.StatusCreated {
		t.Errorf("Create = %v", err)
	}
}
