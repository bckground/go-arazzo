package httpclient

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
)

// baseTransport returns the underlying *http.Transport.
func (c *Client) baseTransport() (*http.Transport, error) {
	rt := c.hc.Transport
	if rt == nil {
		rt = http.DefaultTransport
	}
	t, ok := rt.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("httpclient: mutualTLS needs an *http.Transport, got %T", rt)
	}
	if t.DialTLSContext != nil || t.DialTLS != nil { //nolint:staticcheck // legacy hook also bypasses TLSClientConfig
		return nil, errors.New("httpclient: mutualTLS needs a transport without DialTLS or DialTLSContext")
	}
	return t, nil
}

// certificate returns the client certificate for key from the injected functions only.
func (c *Client) certificate(ctx context.Context, key string) (*tls.Certificate, error) {
	if c.certs != nil {
		cert, err := c.certs(ctx, key)
		if err == nil && cert == nil {
			return nil, errors.New("certificate function returned nil")
		}
		return cert, err
	}
	pem, err := c.secret(ctx, key)
	if err != nil {
		return nil, err
	}
	cert, err := tls.X509KeyPair([]byte(pem), []byte(pem))
	if err != nil {
		return nil, fmt.Errorf("parse PEM: %w", err)
	}
	return &cert, nil
}

// mutualTLSClient returns the client for key; its transport presents only the injected certificate,
// looked up when a connection is established.
func (c *Client) mutualTLSClient(key string) (*http.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if hc, ok := c.mtls[key]; ok {
		return hc, nil
	}
	base, err := c.baseTransport()
	if err != nil {
		return nil, err
	}
	t := base.Clone()
	if len(t.TLSNextProto) > 0 {
		t.TLSNextProto = nil // no pool shared with an external HTTP/2 implementation; an empty map (HTTP/2 off) stays
	}
	cfg := t.TLSClientConfig
	if cfg == nil {
		cfg = &tls.Config{}
	}
	cfg.Certificates = nil
	cfg.GetClientCertificate = func(info *tls.CertificateRequestInfo) (*tls.Certificate, error) {
		return c.certificate(info.Context(), key)
	}
	t.TLSClientConfig = cfg
	hc := *c.hc
	hc.Transport = t
	c.mtls[key] = &hc
	return &hc, nil
}
