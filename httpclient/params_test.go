package httpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/bckground/go-arazzo/engine"
)

func paramDoc(params, pathParams string) string {
	return fmt.Sprintf(`
openapi: 3.1.0
info: {title: t, version: "1"}
paths:
  /p/{id}:
    parameters: [%s]
    get:
      parameters: [%s]
`, pathParams, params)
}

var (
	arr = []any{"a", "b c", json.Number("3")}
	obj = map[string]any{"y": "2", "x": "1"}
)

func TestParameters(t *testing.T) {
	// where: path, query, header, cookie
	tests := []struct {
		name  string
		decl  string
		in    string
		value any
		where string
		want  string
	}{
		{"path undeclared scalar", ``, "path", "a/b", "path", "/p/a%2Fb"},
		{"path simple array", `{name: id, in: path, required: true}`, "path", arr, "path", "/p/a,b%20c,3"},
		{"path simple object", `{name: id, in: path, required: true}`, "path", obj, "path", "/p/x,1,y,2"},
		{
			"path simple object explode",
			`{name: id, in: path, required: true, explode: true}`,
			"path",
			obj,
			"path",
			"/p/x=1,y=2",
		},
		{"path label scalar", `{name: id, in: path, required: true, style: label}`, "path", "a", "path", "/p/.a"},
		{
			"path label array explode",
			`{name: id, in: path, required: true, style: label, explode: true}`,
			"path",
			arr,
			"path",
			"/p/.a.b%20c.3",
		},
		{
			"path label array",
			`{name: id, in: path, required: true, style: label}`,
			"path",
			arr,
			"path",
			"/p/.a,b%20c,3",
		},
		{
			"path label object explode",
			`{name: id, in: path, required: true, style: label, explode: true}`,
			"path",
			obj,
			"path",
			"/p/.x=1.y=2",
		},
		{
			"path matrix scalar",
			`{name: id, in: path, required: true, style: matrix}`,
			"path",
			json.Number("5"),
			"path",
			"/p/;id=5",
		},
		{
			"path matrix array",
			`{name: id, in: path, required: true, style: matrix}`,
			"path",
			arr,
			"path",
			"/p/;id=a,b%20c,3",
		},
		{
			"path matrix array explode",
			`{name: id, in: path, required: true, style: matrix, explode: true}`,
			"path",
			arr,
			"path",
			"/p/;id=a;id=b%20c;id=3",
		},
		{
			"path matrix object",
			`{name: id, in: path, required: true, style: matrix}`,
			"path",
			obj,
			"path",
			"/p/;id=x,1,y,2",
		},
		{
			"path matrix object explode",
			`{name: id, in: path, required: true, style: matrix, explode: true}`,
			"path",
			obj,
			"path",
			"/p/;x=1;y=2",
		},

		{"query undeclared scalar", ``, "query", "a b&c", "query", "q=a%20b%26c"},
		{"query number bool nil", `{name: q, in: query}`, "query", true, "query", "q=true"},
		{"query nil", `{name: q, in: query}`, "query", nil, "query", "q="},
		{"query form array explode default", `{name: q, in: query}`, "query", arr, "query", "q=a&q=b%20c&q=3"},
		{"query form array", `{name: q, in: query, explode: false}`, "query", arr, "query", "q=a,b%20c,3"},
		{"query form object explode default", `{name: q, in: query}`, "query", obj, "query", "x=1&y=2"},
		{"query form object", `{name: q, in: query, explode: false}`, "query", obj, "query", "q=x,1,y,2"},
		{
			"query spaceDelimited",
			`{name: q, in: query, style: spaceDelimited, explode: false}`,
			"query",
			arr,
			"query",
			"q=a%20b%20c%203",
		},
		{
			"query pipeDelimited",
			`{name: q, in: query, style: pipeDelimited, explode: false}`,
			"query",
			arr,
			"query",
			"q=a%7Cb%20c%7C3",
		},
		{
			"query deepObject",
			`{name: q, in: query, style: deepObject, explode: true}`,
			"query",
			obj,
			"query",
			"q[x]=1&q[y]=2",
		},
		{"path-level declaration", ``, "query", arr, "query", "q=a&q=b%20c&q=3"},

		{"header undeclared scalar", ``, "header", "v", "header", "v"},
		{"header array", `{name: X-P, in: header}`, "header", arr, "header", "a,b c,3"},
		{"header object", `{name: X-P, in: header}`, "header", obj, "header", "x,1,y,2"},
		{"header object explode", `{name: X-P, in: header, explode: true}`, "header", obj, "header", "x=1,y=2"},

		{"cookie scalar", ``, "cookie", "v w", "cookie", "c=v%20w"},
		{"cookie array explode default", `{name: c, in: cookie}`, "cookie", arr, "cookie", "c=a; c=b%20c; c=3"},
		{"cookie array", `{name: c, in: cookie, explode: false}`, "cookie", arr, "cookie", "c=a,b%20c,3"},
		{"cookie object", `{name: c, in: cookie, explode: false}`, "cookie", obj, "cookie", "c=x,1,y,2"},
	}
	names := map[string]string{"path": "id", "query": "q", "header": "X-P", "cookie": "c"}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, rec := newServer(t)
			pathLevel, opLevel := "", tt.decl
			if tt.name == "path-level declaration" {
				pathLevel, opLevel = `{name: q, in: query, style: form, explode: true}`, ``
			}
			c, err := New(parseDoc(t, paramDoc(opLevel, pathLevel)), ClientOptions.BaseURL(srv.URL))
			if err != nil {
				t.Fatal(err)
			}
			call := engine.Call{
				Kind:       engine.KindHTTP,
				Operation:  engine.Operation{Method: "GET", Path: "/p/{id}"},
				Parameters: []engine.Parameter{{Name: names[tt.in], In: tt.in, Value: tt.value}},
			}
			if tt.in != "path" {
				call.Parameters = append(call.Parameters, engine.Parameter{Name: "id", In: "path", Value: "1"})
			}
			if _, err := c.Do(context.Background(), call); err != nil {
				t.Fatal(err)
			}
			req, _ := rec.last(t)
			var got string
			switch tt.where {
			case "path":
				got = req.URL.EscapedPath()
			case "query":
				got = req.URL.RawQuery
			case "header":
				got = req.Header.Get("X-P")
			case "cookie":
				got = req.Header.Get("Cookie")
			}
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestOperationParameterOverridesPathLevel(t *testing.T) {
	srv, rec := newServer(t)
	doc := paramDoc(`{name: q, in: query, explode: false}`, `{name: q, in: query, explode: true}`)
	c, err := New(parseDoc(t, doc), ClientOptions.BaseURL(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Do(context.Background(), engine.Call{
		Kind:       engine.KindHTTP,
		Operation:  engine.Operation{Method: "get", Path: "/p/{id}"},
		Parameters: []engine.Parameter{{Name: "id", In: "path", Value: "1"}, {Name: "q", In: "query", Value: arr}},
	})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := rec.last(t)
	if req.URL.RawQuery != "q=a,b%20c,3" {
		t.Fatalf("query = %q", req.URL.RawQuery)
	}
}

func TestQuerystringAndMissingPathParameter(t *testing.T) {
	srv, rec := newServer(t)
	c, err := New(parseDoc(t, emptyDoc), ClientOptions.BaseURL(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Do(context.Background(), engine.Call{
		Kind:       engine.KindHTTP,
		Operation:  engine.Operation{Method: "get", Path: "/s"},
		Parameters: []engine.Parameter{{Name: "qs", In: "querystring", Value: "a=1&b=%2F"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if req, _ := rec.last(t); req.URL.RawQuery != "a=1&b=%2F" {
		t.Fatalf("query = %q", req.URL.RawQuery)
	}
	_, err = c.Do(
		context.Background(),
		engine.Call{Kind: engine.KindHTTP, Operation: engine.Operation{Method: "get", Path: "/s/{id}"}},
	)
	if err == nil {
		t.Fatal("want error for missing path parameter")
	}
}

func TestAdditionalOperationParameters(t *testing.T) {
	srv, rec := newServer(t)
	doc := `
openapi: 3.2.0
info: {title: t, version: "1"}
paths:
  /p:
    additionalOperations:
      QUERY:
        parameters: [{name: q, in: query, explode: false}]
`
	c, err := New(parseDoc(t, doc), ClientOptions.BaseURL(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Do(context.Background(), engine.Call{
		Kind:       engine.KindHTTP,
		Operation:  engine.Operation{Method: "QUERY", Path: "/p"},
		Parameters: []engine.Parameter{{Name: "q", In: "query", Value: arr}},
	})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := rec.last(t)
	if req.Method != "QUERY" || req.URL.RawQuery != "q=a,b%20c,3" {
		t.Fatalf("request = %s ?%s", req.Method, req.URL.RawQuery)
	}
}

func TestQuerystringMustBeAString(t *testing.T) {
	for _, v := range []any{json.Number("1"), map[string]any{"a": "1"}, []any{"a=1"}, true, nil} {
		t.Run(fmt.Sprintf("%T", v), func(t *testing.T) {
			srv, rec := newServer(t)
			c, err := New(parseDoc(t, emptyDoc), ClientOptions.BaseURL(srv.URL))
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.Do(context.Background(), engine.Call{
				Kind:       engine.KindHTTP,
				Operation:  engine.Operation{Method: "get", Path: "/s"},
				Parameters: []engine.Parameter{{Name: "qs", In: "querystring", Value: v}},
			})
			if err == nil || !strings.Contains(err.Error(), "querystring") {
				t.Fatalf("err = %v, want a querystring error", err)
			}
			if rec.count() != 0 {
				t.Fatal("request was sent")
			}
		})
	}
}
