package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Cert usages: what a /config/cert entry is for, fixed when it is created.
const (
	// CertUsageServer - a listener certificate and key, offered by SNI.
	CertUsageServer = "server"
	// CertUsageCA - a CA bundle that client or backend certificates are
	// verified against. It holds no key.
	CertUsageCA = "ca"
	// CertUsageClient - the certificate and key the gateway presents to
	// backends.
	CertUsageClient = "client"
)

// certIDMaxLen - the longest certId loxilb-inference-gateway takes, in bytes.
const certIDMaxLen = 63

// Cert - a /config/cert entry of loxilb-inference-gateway.
type Cert struct {
	// CertId - the handle. On Create the gateway makes one up when it is
	// empty; on Update the ID is the one in the path.
	CertId string `json:"certId,omitempty"`
	// Usage - one of the CertUsage values; the gateway reads "" as server.
	// A rotation cannot change it.
	Usage string `json:"usage,omitempty"`
	// CertPem - PEM text, not base64. For usage "ca", the CA bundle.
	CertPem  string `json:"certPem"`
	ChainPem string `json:"chainPem,omitempty"`
	// KeyPem - the key in PEM. The gateway requires the member on Create and
	// Update, as the empty string for usage "ca", so it is always sent. Get
	// does not return it.
	KeyPem string `json:"keyPem"`
	// Hostnames - the names the gateway derived from a server certificate.
	// Only in what Get returns.
	Hostnames []string `json:"hostnames,omitempty"`
}

func (c *Cert) GetKeyStruct() LoxiModel {
	return nil
}

// certCreated - the body of a 201 to a Create.
type certCreated struct {
	CertId string `json:"certId"`
}

// CertAPI - the certificate store of loxilb-inference-gateway,
// /netlox/v1/config/cert. Gateway only: plain loxilb has no such resource.
//
// The answers are judged by their status (ByStatus): 201 to a Create, 200
// with no body to an Update and 204 to a Delete are success. Any other answer
// is an *APIError carrying the status and the gateway's `result`, so
// IsNotFound and IsConflict tell the refusals apart: 404, with no body, is an
// ID the gateway does not have, and 409 one it has already.
type CertAPI struct {
	resource string
	client   *RESTClient
}

func newCertAPI(r *RESTClient) *CertAPI {
	return &CertAPI{resource: "config/cert", client: r}
}

// Create - add an entry. Returns the ID it is stored under: cert.CertId, or
// the one the gateway made up when that is empty.
//
// 409 (IsConflict) is an ID already in use, whose material is left as it is;
// 400 is material the gateway refuses.
func (a *CertAPI) Create(ctx context.Context, cert *Cert) (string, error) {
	if cert.CertId != "" {
		if err := validateCertID(cert.CertId); err != nil {
			return "", err
		}
	}
	resp := a.client.POST(a.resource).Body(cert).ByStatus().Do(ctx)
	if resp.err != nil {
		return "", resp.err
	}

	created := certCreated{}
	if len(resp.body) > 0 {
		if err := json.Unmarshal(resp.body, &created); err != nil {
			return "", fmt.Errorf("cert: the answer to the create is not a certificate ID: %w", err)
		}
	}
	if created.CertId != "" {
		return created.CertId, nil
	}
	if cert.CertId != "" {
		return cert.CertId, nil
	}

	return "", fmt.Errorf("cert: the gateway created a certificate and did not say its ID")
}

// Get - read an entry, without its key. 404 (IsNotFound) is an ID the
// gateway does not have.
func (a *CertAPI) Get(ctx context.Context, certID string) (*Cert, error) {
	if err := validateCertID(certID); err != nil {
		return nil, err
	}
	cert := &Cert{}
	resp := a.client.GET(a.resource).SubResource(certID).Do(ctx).requireOK().UnMarshal(cert)
	if resp.err != nil {
		return nil, resp.err
	}

	return cert, nil
}

// Update - replace the material of cert.CertId. The usage cannot change.
//
// 404 (IsNotFound) is an ID the gateway does not have. 400 is material it
// refuses, or material it stored that the listeners of some rules could not
// load: those keep what they had, and the message names them. 500 is
// material it stored without pushing the rules that refer to it again.
func (a *CertAPI) Update(ctx context.Context, cert *Cert) error {
	if err := validateCertID(cert.CertId); err != nil {
		return err
	}

	return a.client.PUT(a.resource).SubResource(cert.CertId).Body(cert).ByStatus().Do(ctx).err
}

// Delete - remove an entry. 404 (IsNotFound) is an ID the gateway does not
// have; 400 one a rule still refers to.
func (a *CertAPI) Delete(ctx context.Context, certID string) error {
	if err := validateCertID(certID); err != nil {
		return err
	}

	return a.client.DELETE(a.resource).SubResource(certID).ByStatus().Do(ctx).err
}

// validateCertID - refuse an ID the gateway would refuse, and above all one
// that, joined into the request path, would name another resource.
func validateCertID(id string) error {
	switch {
	case id == "":
		return fmt.Errorf("cert: certId is empty")
	case len(id) > certIDMaxLen:
		return fmt.Errorf("cert: certId %q is longer than %d bytes", id, certIDMaxLen)
	case strings.ContainsAny(id, "/\\\x00"), strings.Contains(id, ".."):
		return fmt.Errorf("cert: certId %q holds a path separator, a NUL or \"..\"", id)
	}

	return nil
}
