// Package httpclient performs engine calls over HTTP against an OpenAPI described API.
//
// Security schemes are applied from Call.Security with secrets looked up per
// call by scheme name; see SecretFunc. Mutual-TLS certificates come only from
// SecretFunc or CertificateFunc, never from the *http.Client, its transport or
// the system.
//
// When a security scheme was applied, a redirect to another origin (scheme,
// host or port) is not followed: the redirect response is the result. Other
// redirects follow the *http.Client's policy.
//
// A step's Cookie header parameter replaces its cookie parameters and any
// apiKey cookie.
package httpclient

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/bckground/go-arazzo/engine"
	"github.com/speakeasy-api/openapi/openapi"
)

// ErrSecretNotFound is returned by a SecretFunc or CertificateFunc that has no value for a key.
var ErrSecretNotFound = errors.New("secret not found")

// SecretFunc returns the secret stored under key, a security scheme name. By
// scheme type the secret is:
//
//   - apiKey: the key;
//   - http basic: user:password, split at the first colon;
//   - http bearer, oauth2, openIdConnect: the token;
//   - mutualTLS, without a CertificateFunc: one PEM text holding the
//     certificate chain, leaf first, and its unencrypted private key.
//
// It returns ErrSecretNotFound when key has no secret.
type SecretFunc func(ctx context.Context, key string) (string, error)

// CertificateFunc returns the client certificate for key, a mutualTLS scheme
// name. When set, it alone serves every mutualTLS scheme. It returns
// ErrSecretNotFound when key has no certificate.
type CertificateFunc func(ctx context.Context, key string) (*tls.Certificate, error)

type options struct {
	baseURL string
	client  *http.Client
	secrets SecretFunc
	certs   CertificateFunc
}

// Option configures a Client.
type Option func(*options)

// WithBaseURL overrides the document's servers.
func WithBaseURL(u string) Option { return func(o *options) { o.baseURL = u } }

// WithHTTPClient sets the underlying HTTP client.
func WithHTTPClient(c *http.Client) Option { return func(o *options) { o.client = c } }

// WithSecrets sets the secret lookup.
func WithSecrets(f SecretFunc) Option { return func(o *options) { o.secrets = f } }

// WithCertificates sets the client certificate lookup for mutualTLS schemes.
func WithCertificates(f CertificateFunc) Option { return func(o *options) { o.certs = f } }

// Client implements engine.Client over HTTP.
type Client struct {
	doc     *openapi.OpenAPI
	baseURL string
	hc      *http.Client
	secrets SecretFunc
	certs   CertificateFunc

	mu   sync.Mutex
	mtls map[string]*http.Client
}

var _ engine.Client = (*Client)(nil)

// New returns a Client for doc.
func New(doc *openapi.OpenAPI, opts ...Option) (*Client, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	base := o.baseURL
	if base == "" {
		base = serverURL(doc)
	}
	if base == "" {
		return nil, errors.New("httpclient: no base URL: set WithBaseURL or declare a server")
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("httpclient: base URL %q is not absolute", base)
	}
	hc := o.client
	if hc == nil {
		hc = &http.Client{}
	}
	c := &Client{
		doc:     doc,
		baseURL: strings.TrimRight(base, "/"),
		hc:      hc,
		secrets: o.secrets,
		certs:   o.certs,
		mtls:    map[string]*http.Client{},
	}
	if declaresMutualTLS(doc) {
		if _, err := c.baseTransport(); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func serverURL(doc *openapi.OpenAPI) string {
	servers := doc.GetServers()
	if len(servers) == 0 {
		return ""
	}
	s := servers[0]
	u := s.GetURL()
	if vars := s.GetVariables(); vars != nil {
		for name, v := range vars.All() {
			u = strings.ReplaceAll(u, "{"+name+"}", v.GetDefault())
		}
	}
	return u
}

func declaresMutualTLS(doc *openapi.OpenAPI) bool {
	schemes := doc.GetComponents().GetSecuritySchemes()
	if schemes == nil {
		return false
	}
	for _, ref := range schemes.All() {
		if s := ref.GetObject(); s != nil && s.GetType() == openapi.SecuritySchemeTypeMutualTLS {
			return true
		}
	}
	return false
}

// Do performs call, which must be of kind engine.KindHTTP.
func (c *Client) Do(ctx context.Context, call engine.Call) (engine.Result, error) {
	if call.Kind != engine.KindHTTP {
		return engine.Result{}, fmt.Errorf("httpclient: call kind %q, want %q", call.Kind, engine.KindHTTP)
	}
	req, err := c.buildRequest(ctx, call)
	if err != nil {
		return engine.Result{}, err
	}
	hc := c.hc
	if len(call.Security) > 0 {
		sec, err := c.resolveSecurity(ctx, call.Security)
		if err != nil {
			return engine.Result{}, err
		}
		sec.apply(req)
		if sec.mtlsKey != "" {
			if req.URL.Scheme != "https" {
				return engine.Result{}, fmt.Errorf("httpclient: mutualTLS scheme %q needs an https URL", sec.mtlsKey)
			}
			if hc, err = c.mutualTLSClient(sec.mtlsKey); err != nil {
				return engine.Result{}, err
			}
		}
		if len(sec.steps) > 0 || sec.mtlsKey != "" {
			hc = sameOrigin(hc, req.URL)
		}
	}
	req.commit()
	resp, err := hc.Do(req.Request)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = &url.Error{Op: ue.Op, URL: redactedURL(ue.URL, req.redact), Err: ue.Err}
		}
		return engine.Result{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return engine.Result{}, err
	}
	return engine.Result{
		Status:      resp.StatusCode,
		Headers:     resp.Header,
		Body:        body,
		ContentType: resp.Header.Get("Content-Type"),
		URL:         redactedURL(resp.Request.URL.String(), req.redact),
	}, nil
}

// sameOrigin returns a copy of hc that does not follow a redirect leaving
// origin's scheme, host and port: the redirect response is the result.
// Other redirects keep hc's policy.
func sameOrigin(hc *http.Client, origin *url.URL) *http.Client {
	c := *hc
	c.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if !strings.EqualFold(r.URL.Scheme, origin.Scheme) || !strings.EqualFold(r.URL.Hostname(), origin.Hostname()) ||
			port(r.URL) != port(origin) {
			return http.ErrUseLastResponse
		}
		if hc.CheckRedirect != nil {
			return hc.CheckRedirect(r, via)
		}
		if len(via) >= 10 { // net/http's default policy
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	return &c
}

func port(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}
