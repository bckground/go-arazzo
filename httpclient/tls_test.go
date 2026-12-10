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
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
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
	return newMTLSServerAuth(t, tls.RequireAndVerifyClientCert, trusted...)
}

func newMTLSServerAuth(t *testing.T, auth tls.ClientAuthType, trusted ...testCert) *mtlsServer {
	t.Helper()
	pool := x509.NewCertPool()
	for _, c := range trusted {
		pool.AddCert(c.x509)
	}
	s := &mtlsServer{}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		cn := ""
		if len(r.TLS.PeerCertificates) > 0 {
			cn = r.TLS.PeerCertificates[0].Subject.CommonName
		}
		s.cns = append(s.cns, cn)
		s.mu.Unlock()
	}))
	s.TLS = &tls.Config{ClientAuth: auth, ClientCAs: pool}
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

func mtlsCall() engine.Call {
	return engine.Call{
		Kind:      engine.KindHTTP,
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
	c, err := New(
		parseDoc(t, mtlsDoc),
		ClientOptions.BaseURL(srv.URL),
		ClientOptions.HTTPClient(srv.Client()),
		ClientOptions.Certificates(certs),
		ClientOptions.Secrets(func(context.Context, string) (string, error) {
			t.Error("secrets consulted")
			return "", ErrSecretNotFound
		}),
	)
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
	c, err := New(parseDoc(t, mtlsDoc), ClientOptions.BaseURL(srv.URL), ClientOptions.HTTPClient(srv.Client()),
		ClientOptions.Secrets(secrets(map[string]string{"mtls": a.pemText})))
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
	srv := newMTLSServerAuth(t, tls.VerifyClientCertIfGiven, a)
	c, err := New(parseDoc(t, mtlsDoc), ClientOptions.BaseURL(srv.URL), ClientOptions.HTTPClient(srv.Client()),
		ClientOptions.Secrets(secrets(map[string]string{"mtls": "not pem", "bearer": "t"})))
	if err != nil {
		t.Fatal(err)
	}
	call := mtlsCall()
	call.Security = append(
		call.Security,
		engine.SecurityRequirement{{Key: "bearer", Type: "http", Scheme: "bearer"}},
		engine.SecurityRequirement{},
	)
	_, err = c.Do(context.Background(), call)
	if err == nil {
		t.Fatal("want error")
	}
	if !strings.Contains(err.Error(), "PEM") || strings.Contains(err.Error(), "unmet") {
		t.Fatalf("err = %v, want a PEM failure", err)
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
		c, err := New(parseDoc(t, mtlsDoc), ClientOptions.BaseURL(srv.URL), ClientOptions.HTTPClient(hc))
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
		c, err := New(parseDoc(t, mtlsDoc), ClientOptions.BaseURL(srv.URL), ClientOptions.HTTPClient(hc),
			ClientOptions.Secrets(secrets(map[string]string{"mtls": b.pemText})))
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
	c, err := New(
		parseDoc(t, mtlsDoc),
		ClientOptions.BaseURL(srv.URL),
		ClientOptions.HTTPClient(hc),
		ClientOptions.Certificates(certs),
	)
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
	srv, rec := newServer(t)
	certs := func(context.Context, string) (*tls.Certificate, error) { return nil, ErrSecretNotFound }
	c, err := New(parseDoc(t, mtlsDoc), ClientOptions.BaseURL(srv.URL), ClientOptions.Certificates(certs),
		ClientOptions.Secrets(secrets(map[string]string{"bearer": "t"})))
	if err != nil {
		t.Fatal(err)
	}
	call := mtlsCall()
	if _, err := c.Do(context.Background(), call); err == nil || !strings.Contains(err.Error(), "mtls") {
		t.Fatalf("err = %v", err)
	}
	if rec.count() != 0 {
		t.Fatal("request was sent")
	}
	call.Security = append(call.Security, engine.SecurityRequirement{{Key: "bearer", Type: "http", Scheme: "bearer"}})
	if _, err := c.Do(context.Background(), call); err != nil {
		t.Fatal(err)
	}
	if req, _ := rec.last(t); req.Header.Get("Authorization") != "Bearer t" {
		t.Fatalf("Authorization = %q", req.Header.Get("Authorization"))
	}
}

func TestMutualTLSConnectionsStayApart(t *testing.T) {
	a, b := newTestCert(t, "a"), newTestCert(t, "b")
	srv := newMTLSServerAuth(t, tls.VerifyClientCertIfGiven, a, b)
	certs := func(_ context.Context, key string) (*tls.Certificate, error) {
		switch key {
		case "m1":
			return &a.cert, nil
		case "m2":
			return &b.cert, nil
		}
		return nil, ErrSecretNotFound
	}
	c, err := New(
		parseDoc(t, mtlsDoc),
		ClientOptions.BaseURL(srv.URL),
		ClientOptions.HTTPClient(srv.Client()),
		ClientOptions.Certificates(certs),
	)
	if err != nil {
		t.Fatal(err)
	}
	call := func(key string) engine.Call {
		cl := engine.Call{Kind: engine.KindHTTP, Operation: engine.Operation{Method: "get", Path: "/"}}
		if key != "" {
			cl.Security = []engine.SecurityRequirement{{{Key: key, Type: "mutualTLS"}}}
		}
		return cl
	}
	for _, key := range []string{"m1", "m2", "m1", "", "m2"} {
		if _, err := c.Do(context.Background(), call(key)); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"a", "b", "a", "", "b"}
	got := srv.peers()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("peers = %v, want %v", got, want)
	}
}

func TestMutualTLSIgnoresBaseTransportCertificates(t *testing.T) {
	a, b := newTestCert(t, "a"), newTestCert(t, "b")
	srv := newMTLSServer(t, a) // trusts only a
	hc := srv.Client()
	base := hc.Transport.(*http.Transport)
	base.TLSClientConfig.Certificates = []tls.Certificate{a.cert}
	certs := func(context.Context, string) (*tls.Certificate, error) { return &b.cert, nil }
	c, err := New(
		parseDoc(t, mtlsDoc),
		ClientOptions.BaseURL(srv.URL),
		ClientOptions.HTTPClient(hc),
		ClientOptions.Certificates(certs),
	)
	if err != nil {
		t.Fatal(err)
	}
	m, err := c.mutualTLSClient("mtls")
	if err != nil {
		t.Fatal(err)
	}
	if n := len(m.Transport.(*http.Transport).TLSClientConfig.Certificates); n != 0 {
		t.Fatalf("clone keeps %d base certificates", n)
	}
	if len(base.TLSClientConfig.Certificates) != 1 {
		t.Fatal("base transport was modified")
	}
	// b is not trusted: the base certificate a must not be used instead.
	if _, err := c.Do(context.Background(), mtlsCall()); err == nil {
		t.Fatal("want handshake failure")
	}
	if got := srv.peers(); len(got) != 0 {
		t.Fatalf("server accepted %v", got)
	}
}

// TestMutualTLSCloneTLSNextProto: the clone drops an external HTTP/2
// implementation and keeps the empty map that disables HTTP/2.
func TestMutualTLSCloneTLSNextProto(t *testing.T) {
	type protos = map[string]func(string, *tls.Conn) http.RoundTripper
	external := protos{"h2": func(string, *tls.Conn) http.RoundTripper { return nil }}
	tests := []struct {
		name      string
		base      protos
		wantEmpty bool // a non-nil, empty map; else nil
	}{
		{"nil", nil, false},
		{"empty", protos{}, true},
		{"external", external, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := &http.Transport{TLSNextProto: tt.base}
			c, err := New(
				parseDoc(t, mtlsDoc),
				ClientOptions.BaseURL("https://x.test"),
				ClientOptions.HTTPClient(&http.Client{Transport: base}),
			)
			if err != nil {
				t.Fatal(err)
			}
			m, err := c.mutualTLSClient("mtls")
			if err != nil {
				t.Fatal(err)
			}
			got := m.Transport.(*http.Transport).TLSNextProto
			if (got != nil) != tt.wantEmpty || len(got) != 0 {
				t.Fatalf("TLSNextProto = %v, want empty %v", got, tt.wantEmpty)
			}
		})
	}
}

func TestMutualTLSRequiresHTTPS(t *testing.T) {
	a := newTestCert(t, "a")
	srv, rec := newServer(t)
	certs := func(context.Context, string) (*tls.Certificate, error) { return &a.cert, nil }
	c, err := New(parseDoc(t, mtlsDoc), ClientOptions.BaseURL(srv.URL), ClientOptions.Certificates(certs))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(context.Background(), mtlsCall()); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("err = %v", err)
	}
	if rec.count() != 0 {
		t.Fatal("request was sent")
	}
}

func TestTwoMutualTLSSchemesInOneAlternative(t *testing.T) {
	srv, rec := newServer(t)
	c, err := New(parseDoc(t, mtlsDoc), ClientOptions.BaseURL(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	call := engine.Call{
		Kind:      engine.KindHTTP,
		Operation: engine.Operation{Method: "get", Path: "/"},
		Security: []engine.SecurityRequirement{
			{{Key: "m1", Type: "mutualTLS"}, {Key: "m2", Type: "mutualTLS"}},
			{},
		},
	}
	if _, err := c.Do(context.Background(), call); err == nil || !strings.Contains(err.Error(), "mutualTLS") {
		t.Fatalf("err = %v", err)
	}
	if rec.count() != 0 {
		t.Fatal("request was sent")
	}
}

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNewTransportRequirement(t *testing.T) {
	custom := &http.Client{
		Transport: rtFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("x") }),
	}
	dialer := &http.Client{
		Transport: &http.Transport{
			DialTLSContext: func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("x") },
		},
	}
	//nolint:staticcheck // legacy hook under test
	legacyDialer := &http.Client{
		Transport: &http.Transport{DialTLS: func(string, string) (net.Conn, error) { return nil, errors.New("x") }},
	}
	tests := []struct {
		name    string
		doc     string
		hc      *http.Client
		wantErr bool
	}{
		{"mutualTLS with DialTLSContext", mtlsDoc, dialer, true},
		{"mutualTLS with DialTLS", mtlsDoc, legacyDialer, true},
		{"no mutualTLS with DialTLSContext", emptyDoc, dialer, false},
		{"mutualTLS with custom transport", mtlsDoc, custom, true},
		{"mutualTLS with default client", mtlsDoc, nil, false},
		{"mutualTLS with http.Transport", mtlsDoc, &http.Client{Transport: &http.Transport{}}, false},
		{"no mutualTLS with custom transport", emptyDoc, custom, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := []ClientOption{ClientOptions.BaseURL("http://x.test")}
			if tt.hc != nil {
				opts = append(opts, ClientOptions.HTTPClient(tt.hc))
			}
			_, err := New(parseDoc(t, tt.doc), opts...)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestMutualTLSRedirectToPlainHTTP(t *testing.T) {
	a := newTestCert(t, "a")
	plain, plainRec := newServer(t)
	pool := x509.NewCertPool()
	pool.AddCert(a.x509)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/final", http.StatusFound)
	}))
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	certs := func(context.Context, string) (*tls.Certificate, error) { return &a.cert, nil }
	c, err := New(
		parseDoc(t, mtlsDoc),
		ClientOptions.BaseURL(srv.URL),
		ClientOptions.HTTPClient(srv.Client()),
		ClientOptions.Certificates(certs),
	)
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Do(context.Background(), mtlsCall())
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != http.StatusFound || plainRec.count() != 0 {
		t.Fatalf(
			"status = %d, plain server saw %d requests; want the redirect unfollowed",
			res.Status,
			plainRec.count(),
		)
	}
}
