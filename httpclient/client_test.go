package httpclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bckground/go-arazzo/engine"
)

func TestBaseURL(t *testing.T) {
	const withServers = `
openapi: 3.1.0
info: {title: t, version: "1"}
servers:
  - url: "{scheme}://{host}:{port}/base"
    variables:
      scheme: {default: http}
      host: {default: example.test}
      port: {default: "8080", enum: ["8080", "9"]}
  - url: https://other.test
paths: {}
`
	tests := []struct {
		name    string
		doc     string
		opts    []ClientOption
		want    string
		wantErr bool
	}{
		{
			"option wins",
			withServers,
			[]ClientOption{ClientOptions.BaseURL("http://opt.test/x/")},
			"http://opt.test/x",
			false,
		},
		{"first server with defaults", withServers, nil, "http://example.test:8080/base", false},
		{"neither", emptyDoc, nil, "", true},
		{"relative server", strings.Replace(withServers, "{scheme}://{host}:{port}/base", "/v1", 1), nil, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := New(parseDoc(t, tt.doc), tt.opts...)
			if tt.wantErr {
				if err == nil {
					t.Fatal("want error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := c.baseURL; got != tt.want {
				t.Fatalf("base = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDoResult(t *testing.T) {
	srv, rec := newServer(t)
	c, err := New(parseDoc(t, emptyDoc), ClientOptions.BaseURL(srv.URL+"/api"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Do(
		context.Background(),
		engine.Call{Kind: engine.KindHTTP, Operation: engine.Operation{Method: "get", Path: "/things"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	req, body := rec.last(t)
	if req.Method != "GET" || req.URL.Path != "/api/things" || len(body) != 0 {
		t.Fatalf("request = %s %s body %q", req.Method, req.URL.Path, body)
	}
	if res.Status != 418 || string(res.Body) != "hello" || res.ContentType != "text/plain" ||
		res.Headers["X-Reply"][0] != "yes" || res.URL != srv.URL+"/api/things" {
		t.Fatalf("result = %+v", res)
	}
}

func TestResultURLDropsUserinfo(t *testing.T) {
	srv, _ := newServer(t)
	c, err := New(parseDoc(t, emptyDoc), ClientOptions.BaseURL(strings.Replace(srv.URL, "://", "://ada:hunter2@", 1)))
	if err != nil {
		t.Fatal(err)
	}
	call := engine.Call{Kind: engine.KindHTTP, Operation: engine.Operation{Method: "get", Path: "/p"}}
	res, err := c.Do(context.Background(), call)
	if err != nil {
		t.Fatal(err)
	}
	if want := srv.URL + "/p"; res.URL != want {
		t.Errorf("URL = %q, want %q", res.URL, want)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Do(ctx, call); err == nil || strings.Contains(err.Error(), "ada") {
		t.Errorf("err = %v, want an error without userinfo", err)
	}
}

func TestDoRejectsNonHTTPKinds(t *testing.T) {
	for _, kind := range []engine.CallKind{engine.KindSend, engine.KindReceive, ""} {
		t.Run(string(kind), func(t *testing.T) {
			srv, rec := newServer(t)
			c, err := New(parseDoc(t, emptyDoc), ClientOptions.BaseURL(srv.URL))
			if err != nil {
				t.Fatal(err)
			}
			call := engine.Call{Kind: kind, Operation: engine.Operation{Channel: "orders"}}
			if _, err := c.Do(context.Background(), call); err == nil || !strings.Contains(err.Error(), "kind") {
				t.Fatalf("err = %v, want a kind error", err)
			}
			if rec.count() != 0 {
				t.Fatal("request was sent")
			}
		})
	}
}

func TestDoTransportError(t *testing.T) {
	srv, _ := newServer(t)
	c, err := New(parseDoc(t, emptyDoc), ClientOptions.BaseURL(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Do(
		ctx,
		engine.Call{Kind: engine.KindHTTP, Operation: engine.Operation{Method: "get", Path: "/"}},
	); err == nil {
		t.Fatal("want error")
	}
}

func TestBody(t *testing.T) {
	tests := []struct {
		name        string
		body        *engine.Body
		wantType    string
		wantBody    string
		wantErr     bool
		headerParam string
	}{
		{
			"json",
			&engine.Body{
				ContentType: "application/json",
				Payload:     map[string]any{"b": json.Number("1.50"), "a": []any{"x", nil, true}},
			},
			"application/json",
			`{"a":["x",null,true],"b":1.50}`,
			false,
			"",
		},
		{
			"json suffix", &engine.Body{ContentType: "application/vnd.api+json", Payload: "s"},
			"application/vnd.api+json", `"s"`, false, "",
		},
		{
			"json with charset", &engine.Body{ContentType: "application/json; charset=utf-8", Payload: []any{}},
			"application/json; charset=utf-8", `[]`, false, "",
		},
		{
			"form",
			&engine.Body{
				ContentType: "application/x-www-form-urlencoded",
				Payload:     map[string]any{"b": "x y", "a": []any{"1", json.Number("2")}},
			},
			"application/x-www-form-urlencoded",
			"a=1&a=2&b=x+y",
			false,
			"",
		},
		{
			"form non-map",
			&engine.Body{ContentType: "application/x-www-form-urlencoded", Payload: "x"},
			"",
			"",
			true,
			"",
		},
		{"text string", &engine.Body{ContentType: "text/plain", Payload: "hi"}, "text/plain", "hi", false, ""},
		{
			"other bytes",
			&engine.Body{ContentType: "application/octet-stream", Payload: []byte{1, 2}},
			"application/octet-stream",
			"\x01\x02",
			false,
			"",
		},
		{"text map", &engine.Body{ContentType: "text/plain", Payload: map[string]any{}}, "", "", true, ""},
		{
			"header param sets content type",
			&engine.Body{ContentType: "application/json", Payload: "s"},
			"application/x-custom",
			`"s"`,
			false,
			"application/x-custom",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, rec := newServer(t)
			c, err := New(parseDoc(t, emptyDoc), ClientOptions.BaseURL(srv.URL))
			if err != nil {
				t.Fatal(err)
			}
			call := engine.Call{
				Kind:      engine.KindHTTP,
				Operation: engine.Operation{Method: "post", Path: "/"},
				Body:      tt.body,
			}
			if tt.headerParam != "" {
				call.Parameters = []engine.Parameter{{Name: "Content-Type", In: "header", Value: tt.headerParam}}
			}
			_, err = c.Do(context.Background(), call)
			if tt.wantErr {
				if err == nil {
					t.Fatal("want error")
				}
				if rec.count() != 0 {
					t.Fatal("request was sent")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			req, body := rec.last(t)
			if got := req.Header.Get("Content-Type"); got != tt.wantType {
				t.Fatalf("content type = %q, want %q", got, tt.wantType)
			}
			if string(body) != tt.wantBody {
				t.Fatalf("body = %q, want %q", body, tt.wantBody)
			}
		})
	}
}

func TestResponseBody(t *testing.T) {
	srv, _ := newServer(t)
	call := engine.Call{Kind: engine.KindHTTP, Operation: engine.Operation{Method: "get", Path: "/"}}
	var seen string
	c, err := New(parseDoc(t, emptyDoc), ClientOptions.BaseURL(srv.URL),
		ClientOptions.ResponseBody(func(_ context.Context, resp *http.Response) ([]byte, string, error) {
			b, err := io.ReadAll(resp.Body)
			seen = string(b)
			return []byte(`{"ref":"r-1"}`), "application/json", err
		}))
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Do(context.Background(), call)
	if err != nil {
		t.Fatal(err)
	}
	if seen != "hello" || string(res.Body) != `{"ref":"r-1"}` || res.ContentType != "application/json" ||
		res.Status != 418 || res.Headers["Content-Type"][0] != "text/plain" {
		t.Fatalf("seen %q, result = %+v", seen, res)
	}

	boom := errors.New("boom")
	c, err = New(parseDoc(t, emptyDoc), ClientOptions.BaseURL(srv.URL),
		ClientOptions.ResponseBody(func(context.Context, *http.Response) ([]byte, string, error) {
			return nil, "", boom
		}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(context.Background(), call); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
}
