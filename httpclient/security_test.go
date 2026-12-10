package httpclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/bckground/go-arazzo/engine"
)

func secrets(m map[string]string) SecretFunc {
	return func(_ context.Context, key string) (string, error) {
		if v, ok := m[key]; ok {
			return v, nil
		}
		return "", ErrSecretNotFound
	}
}

func TestSecuritySchemes(t *testing.T) {
	tests := []struct {
		name   string
		scheme engine.SecurityScheme
		secret string
		check  func(t *testing.T, got func(string) string, rawQuery string)
	}{
		{
			"apiKey header",
			engine.SecurityScheme{Key: "k", Type: "apiKey", In: "header", Name: "X-Key"},
			"s3",
			func(t *testing.T, h func(string) string, _ string) {
				if h("X-Key") != "s3" {
					t.Fatalf("X-Key = %q", h("X-Key"))
				}
			},
		},
		{
			"apiKey query",
			engine.SecurityScheme{Key: "k", Type: "apiKey", In: "query", Name: "key"},
			"a b",
			func(t *testing.T, _ func(string) string, q string) {
				if q != "key=a%20b" {
					t.Fatalf("query = %q", q)
				}
			},
		},
		{
			"apiKey cookie",
			engine.SecurityScheme{Key: "k", Type: "apiKey", In: "cookie", Name: "sid"},
			"abc",
			func(t *testing.T, h func(string) string, _ string) {
				if h("Cookie") != "sid=abc" {
					t.Fatalf("Cookie = %q", h("Cookie"))
				}
			},
		},
		{
			"basic",
			engine.SecurityScheme{Key: "k", Type: "http", Scheme: "basic"},
			"user:pa:ss",
			func(t *testing.T, h func(string) string, _ string) {
				if h("Authorization") != "Basic dXNlcjpwYTpzcw==" {
					t.Fatalf("Authorization = %q", h("Authorization"))
				}
			},
		},
		{
			"bearer",
			engine.SecurityScheme{Key: "k", Type: "http", Scheme: "Bearer"},
			"tok",
			func(t *testing.T, h func(string) string, _ string) {
				if h("Authorization") != "Bearer tok" {
					t.Fatalf("Authorization = %q", h("Authorization"))
				}
			},
		},
		{
			"oauth2",
			engine.SecurityScheme{Key: "k", Type: "oauth2"},
			"tok",
			func(t *testing.T, h func(string) string, _ string) {
				if h("Authorization") != "Bearer tok" {
					t.Fatalf("Authorization = %q", h("Authorization"))
				}
			},
		},
		{
			"openIdConnect",
			engine.SecurityScheme{Key: "k", Type: "openIdConnect"},
			"tok",
			func(t *testing.T, h func(string) string, _ string) {
				if h("Authorization") != "Bearer tok" {
					t.Fatalf("Authorization = %q", h("Authorization"))
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, rec := newServer(t)
			c, err := New(
				parseDoc(t, emptyDoc),
				ClientOptions.BaseURL(srv.URL),
				ClientOptions.Secrets(secrets(map[string]string{"k": tt.secret})),
			)
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.Do(context.Background(), engine.Call{
				Kind:      engine.KindHTTP,
				Operation: engine.Operation{Method: "get", Path: "/"},
				Security:  []engine.SecurityRequirement{{tt.scheme}},
			})
			if err != nil {
				t.Fatal(err)
			}
			req, _ := rec.last(t)
			tt.check(t, req.Header.Get, req.URL.RawQuery)
		})
	}
}

func TestSecurityAlternatives(t *testing.T) {
	basic := engine.SecurityScheme{Key: "basic", Type: "http", Scheme: "basic"}
	bearer := engine.SecurityScheme{Key: "bearer", Type: "http", Scheme: "bearer"}
	key := engine.SecurityScheme{Key: "key", Type: "apiKey", In: "header", Name: "X-Key"}
	digest := engine.SecurityScheme{Key: "digest", Type: "http", Scheme: "digest"}
	boom := errors.New("vault down")
	failing := func(_ context.Context, k string) (string, error) {
		if k == "basic" {
			return "", boom
		}
		return "x", nil
	}

	tests := []struct {
		name      string
		secrets   SecretFunc
		alts      []engine.SecurityRequirement
		wantAuth  string
		wantKey   string
		wantErrIs error
		wantErr   []string
	}{
		{"no security", secrets(nil), nil, "", "", nil, nil},
		{
			"first satisfiable wins", secrets(map[string]string{"basic": "u:p", "bearer": "t"}),
			[]engine.SecurityRequirement{{basic}, {bearer}},
			"Basic dTpw", "", nil, nil,
		},
		{
			"missing moves on", secrets(map[string]string{"bearer": "t"}),
			[]engine.SecurityRequirement{{basic}, {bearer}},
			"Bearer t", "", nil, nil,
		},
		{
			"all schemes of alternative applied", secrets(map[string]string{"bearer": "t", "key": "k"}),
			[]engine.SecurityRequirement{{bearer, key}},
			"Bearer t", "k", nil, nil,
		},
		{
			"partly missing alternative skipped", secrets(map[string]string{"bearer": "t"}),
			[]engine.SecurityRequirement{{bearer, key}, {bearer}},
			"Bearer t", "", nil, nil,
		},
		{
			"empty alternative is anonymous", secrets(nil),
			[]engine.SecurityRequirement{{basic}, {}},
			"", "", nil, nil,
		},
		{
			"none satisfiable names keys", secrets(nil),
			[]engine.SecurityRequirement{{basic}, {bearer, key}},
			"", "", nil,
			[]string{"basic", "bearer", "key"},
		},
		{
			"unsupported http scheme", secrets(map[string]string{"digest": "x", "bearer": "t"}),
			[]engine.SecurityRequirement{{digest}, {bearer}},
			"Bearer t", "", nil, nil,
		},
		{
			"only unsupported", secrets(map[string]string{"digest": "x"}),
			[]engine.SecurityRequirement{{digest}},
			"", "", nil,
			[]string{"digest"},
		},
		{
			"other error fails", failing,
			[]engine.SecurityRequirement{{basic}, {bearer}},
			"", "", boom, nil,
		},
		{
			"malformed basic fails", secrets(map[string]string{"basic": "nocolon", "bearer": "t"}),
			[]engine.SecurityRequirement{{basic}, {bearer}},
			"", "", nil,
			[]string{"basic"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, rec := newServer(t)
			c, err := New(parseDoc(t, emptyDoc), ClientOptions.BaseURL(srv.URL), ClientOptions.Secrets(tt.secrets))
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.Do(context.Background(), engine.Call{
				Kind:      engine.KindHTTP,
				Operation: engine.Operation{Method: "get", Path: "/"},
				Security:  tt.alts,
			})
			if tt.wantErrIs != nil || tt.wantErr != nil {
				if err == nil {
					t.Fatal("want error")
				}
				if tt.wantErrIs != nil && !errors.Is(err, tt.wantErrIs) {
					t.Fatalf("err = %v, want %v", err, tt.wantErrIs)
				}
				for _, k := range tt.wantErr {
					if !strings.Contains(err.Error(), k) {
						t.Fatalf("err %q does not name %q", err, k)
					}
				}
				if rec.count() != 0 {
					t.Fatal("request was sent")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			req, _ := rec.last(t)
			if got := req.Header.Get("Authorization"); got != tt.wantAuth {
				t.Fatalf("Authorization = %q, want %q", got, tt.wantAuth)
			}
			if got := req.Header.Get("X-Key"); got != tt.wantKey {
				t.Fatalf("X-Key = %q, want %q", got, tt.wantKey)
			}
		})
	}
}

func TestSecurityWithoutSecretsFunc(t *testing.T) {
	srv, _ := newServer(t)
	c, err := New(parseDoc(t, emptyDoc), ClientOptions.BaseURL(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Do(context.Background(), engine.Call{
		Kind:      engine.KindHTTP,
		Operation: engine.Operation{Method: "get", Path: "/"},
		Security:  []engine.SecurityRequirement{{{Key: "k", Type: "oauth2"}}},
	})
	if err == nil || !strings.Contains(err.Error(), "k") {
		t.Fatalf("err = %v", err)
	}
}

func TestStepParameterWinsOverSecurity(t *testing.T) {
	tests := []struct {
		name   string
		scheme engine.SecurityScheme
		param  engine.Parameter
		check  func(t *testing.T, got func(string) string, rawQuery string)
	}{
		{
			"header",
			engine.SecurityScheme{Key: "k", Type: "apiKey", In: "header", Name: "X-Key"},
			engine.Parameter{Name: "x-key", In: "header", Value: "mine"},
			func(t *testing.T, h func(string) string, _ string) {
				if h("X-Key") != "mine" {
					t.Fatalf("X-Key = %q", h("X-Key"))
				}
			},
		},
		{
			"authorization",
			engine.SecurityScheme{Key: "k", Type: "http", Scheme: "bearer"},
			engine.Parameter{Name: "Authorization", In: "header", Value: "Custom z"},
			func(t *testing.T, h func(string) string, _ string) {
				if h("Authorization") != "Custom z" {
					t.Fatalf("Authorization = %q", h("Authorization"))
				}
			},
		},
		{
			"query",
			engine.SecurityScheme{Key: "k", Type: "apiKey", In: "query", Name: "key"},
			engine.Parameter{Name: "key", In: "query", Value: "mine"},
			func(t *testing.T, _ func(string) string, q string) {
				if q != "key=mine" {
					t.Fatalf("query = %q", q)
				}
			},
		},
		{
			"cookie",
			engine.SecurityScheme{Key: "k", Type: "apiKey", In: "cookie", Name: "sid"},
			engine.Parameter{Name: "sid", In: "cookie", Value: "mine"},
			func(t *testing.T, h func(string) string, _ string) {
				if h("Cookie") != "sid=mine" {
					t.Fatalf("Cookie = %q", h("Cookie"))
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, rec := newServer(t)
			c, err := New(
				parseDoc(t, emptyDoc),
				ClientOptions.BaseURL(srv.URL),
				ClientOptions.Secrets(secrets(map[string]string{"k": "secret"})),
			)
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.Do(context.Background(), engine.Call{
				Kind:       engine.KindHTTP,
				Operation:  engine.Operation{Method: "get", Path: "/"},
				Parameters: []engine.Parameter{tt.param},
				Security:   []engine.SecurityRequirement{{tt.scheme}},
			})
			if err != nil {
				t.Fatal(err)
			}
			req, _ := rec.last(t)
			tt.check(t, req.Header.Get, req.URL.RawQuery)
		})
	}
}

func TestAPIKeyCookieIsVerbatim(t *testing.T) {
	srv, rec := newServer(t)
	c, err := New(
		parseDoc(t, emptyDoc),
		ClientOptions.BaseURL(srv.URL),
		ClientOptions.Secrets(secrets(map[string]string{"k": "a=b/c"})),
	)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Do(context.Background(), engine.Call{
		Kind:      engine.KindHTTP,
		Operation: engine.Operation{Method: "get", Path: "/"},
		Security:  []engine.SecurityRequirement{{{Key: "k", Type: "apiKey", In: "cookie", Name: "sid"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if req, _ := rec.last(t); req.Header.Get("Cookie") != "sid=a=b/c" {
		t.Fatalf("Cookie = %q", req.Header.Get("Cookie"))
	}
}

func TestCookieHeaderParameterWins(t *testing.T) {
	srv, rec := newServer(t)
	c, err := New(
		parseDoc(t, emptyDoc),
		ClientOptions.BaseURL(srv.URL),
		ClientOptions.Secrets(secrets(map[string]string{"k": "secret"})),
	)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Do(context.Background(), engine.Call{
		Kind:      engine.KindHTTP,
		Operation: engine.Operation{Method: "get", Path: "/"},
		Parameters: []engine.Parameter{
			{Name: "cookie", In: "header", Value: "mine=1"},
			{Name: "c", In: "cookie", Value: "x"},
		},
		Security: []engine.SecurityRequirement{{{Key: "k", Type: "apiKey", In: "cookie", Name: "sid"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if req, _ := rec.last(t); req.Header.Get("Cookie") != "mine=1" {
		t.Fatalf("Cookie = %q", req.Header.Get("Cookie"))
	}
}

func TestQuerystringAndAPIKeyQuery(t *testing.T) {
	tests := []struct {
		name, qs, want string
	}{
		{"scheme appended", "a=1", "a=1&key=secret"},
		{"step wins", "b=2&key=mine", "b=2&key=mine"},
		{"prefix is not a match", "keyx=1", "keyx=1&key=secret"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, rec := newServer(t)
			c, err := New(
				parseDoc(t, emptyDoc),
				ClientOptions.BaseURL(srv.URL),
				ClientOptions.Secrets(secrets(map[string]string{"k": "secret"})),
			)
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.Do(context.Background(), engine.Call{
				Kind:       engine.KindHTTP,
				Operation:  engine.Operation{Method: "get", Path: "/"},
				Parameters: []engine.Parameter{{Name: "qs", In: "querystring", Value: tt.qs}},
				Security:   []engine.SecurityRequirement{{{Key: "k", Type: "apiKey", In: "query", Name: "key"}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if req, _ := rec.last(t); req.URL.RawQuery != tt.want {
				t.Fatalf("query = %q, want %q", req.URL.RawQuery, tt.want)
			}
		})
	}
}

func TestSecretsAreRedacted(t *testing.T) {
	scheme := engine.SecurityScheme{Key: "k", Type: "apiKey", In: "query", Name: "key"}
	srv, rec := newServer(t)
	c, err := New(
		parseDoc(t, emptyDoc),
		ClientOptions.BaseURL(srv.URL),
		ClientOptions.Secrets(secrets(map[string]string{"k": "s3cr3t"})),
	)
	if err != nil {
		t.Fatal(err)
	}
	call := engine.Call{
		Kind:       engine.KindHTTP,
		Operation:  engine.Operation{Method: "get", Path: "/p"},
		Parameters: []engine.Parameter{{Name: "q", In: "query", Value: "visible"}},
		Security:   []engine.SecurityRequirement{{scheme}},
	}
	res, err := c.Do(context.Background(), call)
	if err != nil {
		t.Fatal(err)
	}
	if want := srv.URL + "/p?q=visible&key=REDACTED"; res.URL != want {
		t.Fatalf("URL = %q, want %q", res.URL, want)
	}
	if req, _ := rec.last(t); req.URL.RawQuery != "q=visible&key=s3cr3t" {
		t.Fatalf("server query = %q", req.URL.RawQuery)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = c.Do(ctx, call)
	if err == nil {
		t.Fatal("want error")
	}
	if strings.Contains(err.Error(), "s3cr3t") || !strings.Contains(err.Error(), "key=REDACTED") {
		t.Fatalf("err = %q", err)
	}
	var ue *url.Error
	if !errors.Is(err, context.Canceled) || !errors.As(err, &ue) {
		t.Fatalf("err %v lost its cause", err)
	}

	// A step-supplied parameter of the same name is not redacted.
	call.Parameters = append(call.Parameters, engine.Parameter{Name: "key", In: "query", Value: "mine"})
	res, err = c.Do(context.Background(), call)
	if err != nil {
		t.Fatal(err)
	}
	if want := srv.URL + "/p?q=visible&key=mine"; res.URL != want {
		t.Fatalf("URL = %q, want %q", res.URL, want)
	}
}

func TestRedirects(t *testing.T) {
	key := engine.SecurityScheme{Key: "k", Type: "apiKey", In: "header", Name: "X-Key"}
	query := engine.SecurityScheme{Key: "k", Type: "apiKey", In: "query", Name: "key"}
	cookie := engine.SecurityScheme{Key: "k", Type: "apiKey", In: "cookie", Name: "sid"}
	stop := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	tests := []struct {
		name      string
		security  []engine.SecurityRequirement
		to        string // "": same origin; host: another host and port; port: another port
		check     func(*http.Request, []*http.Request) error
		wantFinal bool // the redirect is followed
	}{
		{"secured cross-host", []engine.SecurityRequirement{{key}}, "host", nil, false},
		{"secured other port", []engine.SecurityRequirement{{key}}, "port", nil, false},
		{"apiKey query cross-host", []engine.SecurityRequirement{{query}}, "host", nil, false},
		{"apiKey cookie cross-host", []engine.SecurityRequirement{{cookie}}, "host", nil, false},
		{"secured same-origin", []engine.SecurityRequirement{{key}}, "", nil, true},
		{"secured same-origin, caller stops", []engine.SecurityRequirement{{key}}, "", stop, false},
		{"anonymous cross-host", nil, "host", nil, true},
		{"anonymous other port", nil, "port", nil, true},
		{"anonymous alternative cross-host", []engine.SecurityRequirement{{}}, "host", nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			other, otherRec := newServer(t)
			target := map[string]string{
				"":     "/final",
				"host": strings.Replace(other.URL, "127.0.0.1", "localhost", 1) + "/final",
				"port": other.URL + "/final",
			}[tt.to]
			var final *http.Request
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/final" {
					final = r
					w.WriteHeader(http.StatusNoContent)
					return
				}
				http.Redirect(w, r, target, http.StatusFound)
			}))
			t.Cleanup(srv.Close)
			c, err := New(
				parseDoc(t, emptyDoc),
				ClientOptions.BaseURL(srv.URL),
				ClientOptions.HTTPClient(&http.Client{CheckRedirect: tt.check}),
				ClientOptions.Secrets(secrets(map[string]string{"k": "s3cr3t"})),
			)
			if err != nil {
				t.Fatal(err)
			}
			res, err := c.Do(context.Background(), engine.Call{
				Kind:      engine.KindHTTP,
				Operation: engine.Operation{Method: "get", Path: "/start"},
				Security:  tt.security,
			})
			if err != nil {
				t.Fatal(err)
			}
			followed := final != nil || otherRec.count() > 0
			if followed != tt.wantFinal {
				t.Fatalf("followed = %v, want %v (result %d %s)", followed, tt.wantFinal, res.Status, res.URL)
			}
			if !tt.wantFinal && (res.Status != http.StatusFound || !strings.HasPrefix(res.URL, srv.URL+"/start")) {
				t.Fatalf("result = %d %s, want the redirect itself", res.Status, res.URL)
			}
			if tt.wantFinal && tt.to == "" && final.Header.Get("X-Key") != "s3cr3t" {
				t.Fatalf("same-origin redirect lost the secret: X-Key = %q", final.Header.Get("X-Key"))
			}
		})
	}
}
