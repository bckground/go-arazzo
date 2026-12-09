package httpclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/bckground/go-arazzo/engine"
)

const mtlsDoc = `
openapi: 3.1.0
info: {title: t, version: "1"}
paths: {}
components:
  securitySchemes:
    mtls: {type: mutualTLS}
`

type testCert struct {
	cert    tls.Certificate
	x509    *x509.Certificate
	pemText string
}

func newTestCert(t *testing.T, cn string) testCert {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	text := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})) +
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
	return testCert{
		cert:    tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf},
		x509:    leaf,
		pemText: text,
	}
}

type mtlsServer struct {
	*httptest.Server
	mu  sync.Mutex
	cns []string
}

func (s *mtlsServer) peers() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.cns...)
}

func newMTLSServer(t *testing.T, trusted ...testCert) *mtlsServer {
	t.Helper()
	pool := x509.NewCertPool()
	for _, c := range trusted {
		pool.AddCert(c.x509)
	}
	s := &mtlsServer{}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.cns = append(s.cns, r.TLS.PeerCertificates[0].Subject.CommonName)
		s.mu.Unlock()
	}))
	s.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool}
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

func mtlsCall() engine.Call {
	return engine.Call{
		Operation: engine.Operation{Method: "get", Path: "/"},
		Security:  []engine.SecurityRequirement{{{Key: "mtls", Type: "mutualTLS"}}},
	}
}

func TestMutualTLSFromCertificateFunc(t *testing.T) {
	a := newTestCert(t, "a")
	srv := newMTLSServer(t, a)
	certs := func(_ context.Context, key string) (*tls.Certificate, error) {
		if key != "mtls" {
			return nil, ErrSecretNotFound
		}
		return &a.cert, nil
	}
	c, err := New(parseDoc(t, mtlsDoc), WithBaseURL(srv.URL), WithHTTPClient(srv.Client()), WithCertificates(certs),
		WithSecrets(func(context.Context, string) (string, error) {
			t.Error("secrets consulted")
			return "", ErrSecretNotFound
		}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(context.Background(), mtlsCall()); err != nil {
		t.Fatal(err)
	}
	if got := srv.peers(); len(got) != 1 || got[0] != "a" {
		t.Fatalf("peers = %v", got)
	}
}

func TestMutualTLSFromPEMSecret(t *testing.T) {
	a := newTestCert(t, "a")
	srv := newMTLSServer(t, a)
	c, err := New(parseDoc(t, mtlsDoc), WithBaseURL(srv.URL), WithHTTPClient(srv.Client()),
		WithSecrets(secrets(map[string]string{"mtls": a.pemText})))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(context.Background(), mtlsCall()); err != nil {
		t.Fatal(err)
	}
	if got := srv.peers(); len(got) != 1 || got[0] != "a" {
		t.Fatalf("peers = %v", got)
	}
}

func TestMutualTLSMalformedPEM(t *testing.T) {
	a := newTestCert(t, "a")
	srv := newMTLSServer(t, a)
	c, err := New(parseDoc(t, mtlsDoc), WithBaseURL(srv.URL), WithHTTPClient(srv.Client()),
		WithSecrets(secrets(map[string]string{"mtls": "not pem"})))
	if err != nil {
		t.Fatal(err)
	}
	call := mtlsCall()
	call.Security = append(call.Security, engine.SecurityRequirement{})
	if _, err := c.Do(context.Background(), call); err == nil {
		t.Fatal("want error")
	}
	if len(srv.peers()) != 0 {
		t.Fatal("request was sent")
	}
}

func TestMutualTLSNoFallbackToBaseTransportCertificates(t *testing.T) {
	a, b := newTestCert(t, "a"), newTestCert(t, "b")
	srv := newMTLSServer(t, a, b)
	hc := srv.Client()
	hc.Transport.(*http.Transport).TLSClientConfig.Certificates = []tls.Certificate{a.cert}

	t.Run("no injected certificate", func(t *testing.T) {
		c, err := New(parseDoc(t, mtlsDoc), WithBaseURL(srv.URL), WithHTTPClient(hc))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Do(context.Background(), mtlsCall()); err == nil {
			t.Fatal("want error")
		}
		if len(srv.peers()) != 0 {
			t.Fatalf("server saw %v", srv.peers())
		}
	})
	t.Run("injected certificate wins", func(t *testing.T) {
		c, err := New(parseDoc(t, mtlsDoc), WithBaseURL(srv.URL), WithHTTPClient(hc),
			WithSecrets(secrets(map[string]string{"mtls": b.pemText})))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Do(context.Background(), mtlsCall()); err != nil {
			t.Fatal(err)
		}
		if got := srv.peers(); len(got) != 1 || got[0] != "b" {
			t.Fatalf("peers = %v", got)
		}
	})
}

func TestMutualTLSRotation(t *testing.T) {
	a, b := newTestCert(t, "a"), newTestCert(t, "b")
	srv := newMTLSServer(t, a, b)
	hc := srv.Client()
	hc.Transport.(*http.Transport).DisableKeepAlives = true
	var mu sync.Mutex
	current := &a
	certs := func(context.Context, string) (*tls.Certificate, error) {
		mu.Lock()
		defer mu.Unlock()
		return &current.cert, nil
	}
	c, err := New(parseDoc(t, mtlsDoc), WithBaseURL(srv.URL), WithHTTPClient(hc), WithCertificates(certs))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(context.Background(), mtlsCall()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	current = &b
	mu.Unlock()
	if _, err := c.Do(context.Background(), mtlsCall()); err != nil {
		t.Fatal(err)
	}
	if got := srv.peers(); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("peers = %v", got)
	}
}

func TestMutualTLSCertificateFuncNotFound(t *testing.T) {
	a := newTestCert(t, "a")
	srv := newMTLSServer(t, a)
	certs := func(context.Context, string) (*tls.Certificate, error) { return nil, ErrSecretNotFound }
	c, err := New(parseDoc(t, mtlsDoc), WithBaseURL(srv.URL), WithHTTPClient(srv.Client()), WithCertificates(certs))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(context.Background(), mtlsCall()); err == nil {
		t.Fatal("want error")
	}
}

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNewTransportRequirement(t *testing.T) {
	custom := &http.Client{Transport: rtFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("x") })}
	tests := []struct {
		name    string
		doc     string
		hc      *http.Client
		wantErr bool
	}{
		{"mutualTLS with custom transport", mtlsDoc, custom, true},
		{"mutualTLS with default client", mtlsDoc, nil, false},
		{"mutualTLS with http.Transport", mtlsDoc, &http.Client{Transport: &http.Transport{}}, false},
		{"no mutualTLS with custom transport", emptyDoc, custom, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := []Option{WithBaseURL("http://x.test")}
			if tt.hc != nil {
				opts = append(opts, WithHTTPClient(tt.hc))
			}
			_, err := New(parseDoc(t, tt.doc), opts...)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
