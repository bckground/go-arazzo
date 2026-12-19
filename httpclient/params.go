package httpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/bckground/go-arazzo/engine"
	"github.com/speakeasy-api/openapi/openapi"
)

// request is an http.Request under construction.
type request struct {
	*http.Request
	querystring string
	redact      []string // names of query parameters added by security schemes
	query       []string // encoded fragments
	cookies     []string
	params      map[string]bool // paramKey of each step parameter
}

// commit writes the accumulated query and cookies to the request.
func (r *request) commit() {
	q := r.query
	if r.querystring != "" {
		q = append([]string{r.querystring}, q...)
	}
	r.URL.RawQuery = strings.Join(q, "&")
	if len(r.cookies) > 0 && !r.params[paramKey("header", "Cookie")] {
		r.Header.Set("Cookie", strings.Join(r.cookies, "; "))
	}
}

func (c *Client) buildRequest(ctx context.Context, call engine.Call) (*request, error) {
	defs := c.parameterDefs(call.Operation)
	path, err := expandPath(call.Operation.Path, call.Parameters, defs)
	if err != nil {
		return nil, err
	}
	body, err := encodeBody(call.Body)
	if err != nil {
		return nil, err
	}
	hr, err := http.NewRequestWithContext(ctx, strings.ToUpper(call.Operation.Method), c.baseURL+path, body.reader)
	if err != nil {
		return nil, fmt.Errorf("httpclient: request: %w", err)
	}
	if body.length != 0 {
		hr.ContentLength = body.length
	}
	r := &request{Request: hr, params: map[string]bool{}}
	for _, p := range call.Parameters {
		def := defs[defKey{p.Name, p.In}]
		switch p.In {
		case "path":
		case "querystring":
			qs, ok := p.Value.(string)
			if !ok {
				return nil, fmt.Errorf("httpclient: querystring parameter %q: want a string, got %T", p.Name, p.Value)
			}
			r.querystring = qs
		case "query":
			r.query = append(r.query, serializeForm(p.Name, p.Value, style(def, "form"), explode(def, "form"))...)
		case "cookie":
			r.cookies = append(r.cookies, serializeForm(p.Name, p.Value, "form", explode(def, "form"))...)
		case "header":
			r.Header.Set(p.Name, serializeSimple(p.Value, explode(def, "simple"), identity))
		default:
			return nil, fmt.Errorf("httpclient: parameter %q: unknown location %q", p.Name, p.In)
		}
		r.params[paramKey(p.In, p.Name)] = true
	}
	if body.contentType != "" && (body.multipart || !r.params[paramKey("header", "Content-Type")]) {
		r.Header.Set("Content-Type", body.contentType)
	}
	return r, nil
}

func paramKey(in, name string) string {
	if in == "header" {
		name = strings.ToLower(name)
	}
	return in + ":" + name
}

type defKey struct{ name, in string }

// parameterDefs returns the document's parameter definitions for op, a fixed
// or additional operation; operation level overrides path level.
func (c *Client) parameterDefs(op engine.Operation) map[defKey]*openapi.Parameter {
	defs := map[defKey]*openapi.Parameter{}
	paths := c.doc.GetPaths()
	if paths == nil || paths.Map == nil {
		return defs
	}
	ref, ok := paths.Get(op.Path)
	if !ok {
		return defs
	}
	item := ref.GetObject()
	if item == nil {
		return defs
	}
	add := func(refs []*openapi.ReferencedParameter) {
		for _, r := range refs {
			if p := r.GetObject(); p != nil {
				defs[defKey{p.GetName(), string(p.GetIn())}] = p
			}
		}
	}
	add(item.GetParameters())
	o := item.GetOperation(openapi.HTTPMethod(strings.ToLower(op.Method)))
	if o == nil {
		o, _ = item.GetAdditionalOperations().Get(op.Method)
	}
	if o != nil {
		add(o.GetParameters())
	}
	return defs
}

func style(def *openapi.Parameter, fallback string) string {
	if def == nil {
		return fallback
	}
	return string(def.GetStyle())
}

func explode(def *openapi.Parameter, st string) bool {
	if def == nil {
		return st == "form"
	}
	return def.GetExplode()
}

// expandPath substitutes {name} templates using path parameters.
func expandPath(tmpl string, params []engine.Parameter, defs map[defKey]*openapi.Parameter) (string, error) {
	vals := map[string]any{}
	for _, p := range params {
		if p.In == "path" {
			vals[p.Name] = p.Value
		}
	}
	var sb strings.Builder
	for {
		i := strings.IndexByte(tmpl, '{')
		j := strings.IndexByte(tmpl, '}')
		if i < 0 || j < i {
			sb.WriteString(tmpl)
			return sb.String(), nil
		}
		name := tmpl[i+1 : j]
		v, ok := vals[name]
		if !ok {
			return "", fmt.Errorf("httpclient: missing path parameter %q", name)
		}
		def := defs[defKey{name, "path"}]
		sb.WriteString(tmpl[:i])
		sb.WriteString(serializePath(name, v, style(def, "simple"), explode(def, style(def, "simple"))))
		tmpl = tmpl[j+1:]
	}
}

func identity(s string) string { return s }

// escape percent-encodes everything but RFC 3986 unreserved characters.
func escape(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

func scalar(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return v
	case bool:
		if v {
			return "true"
		}
		return "false"
	case json.Number:
		return v.String()
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

type pair struct{ k, v string }

func items(a []any, esc func(string) string) []string {
	out := make([]string, len(a))
	for i, v := range a {
		out[i] = esc(scalar(v))
	}
	return out
}

func pairs(m map[string]any, esc func(string) string) []pair {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]pair, len(keys))
	for i, k := range keys {
		out[i] = pair{esc(k), esc(scalar(m[k]))}
	}
	return out
}

func flat(ps []pair) []string {
	out := make([]string, 0, 2*len(ps))
	for _, p := range ps {
		out = append(out, p.k, p.v)
	}
	return out
}

// serializeForm returns encoded name=value fragments for query and cookie parameters.
func serializeForm(name string, v any, st string, explode bool) []string {
	n := escape(name)
	sep := map[string]string{"spaceDelimited": "%20", "pipeDelimited": "%7C"}[st]
	if sep == "" {
		sep = ","
	}
	switch v := v.(type) {
	case []any:
		if explode {
			out := make([]string, len(v))
			for i, s := range items(v, escape) {
				out[i] = n + "=" + s
			}
			return out
		}
		return []string{n + "=" + strings.Join(items(v, escape), sep)}
	case map[string]any:
		ps := pairs(v, escape)
		switch {
		case st == "deepObject":
			out := make([]string, len(ps))
			for i, p := range ps {
				out[i] = n + "[" + p.k + "]=" + p.v
			}
			return out
		case explode:
			return kvs(ps)
		default:
			return []string{n + "=" + strings.Join(flat(ps), sep)}
		}
	default:
		return []string{n + "=" + escape(scalar(v))}
	}
}

// serializeSimple serializes with the simple style.
func serializeSimple(v any, explode bool, esc func(string) string) string {
	switch v := v.(type) {
	case []any:
		return strings.Join(items(v, esc), ",")
	case map[string]any:
		ps := pairs(v, esc)
		if explode {
			return strings.Join(kvs(ps), ",")
		}
		return strings.Join(flat(ps), ",")
	default:
		return esc(scalar(v))
	}
}

// serializePath serializes a path parameter with the simple, label or matrix style.
func serializePath(name string, v any, st string, explode bool) string {
	switch st {
	case "label":
		switch v := v.(type) {
		case []any:
			if explode {
				return "." + strings.Join(items(v, escape), ".")
			}
		case map[string]any:
			if explode {
				return "." + strings.Join(kvs(pairs(v, escape)), ".")
			}
		}
		return "." + serializeSimple(v, false, escape)
	case "matrix":
		n := escape(name)
		switch v := v.(type) {
		case []any:
			if explode {
				out := items(v, escape)
				for i := range out {
					out[i] = ";" + n + "=" + out[i]
				}
				return strings.Join(out, "")
			}
		case map[string]any:
			if explode {
				return ";" + strings.Join(kvs(pairs(v, escape)), ";")
			}
		default:
			if s := escape(scalar(v)); s != "" {
				return ";" + n + "=" + s
			}
			return ";" + n
		}
		return ";" + n + "=" + serializeSimple(v, false, escape)
	default:
		return serializeSimple(v, explode, escape)
	}
}

func kvs(ps []pair) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.k + "=" + p.v
	}
	return out
}

// queryHas reports whether the raw query has a parameter called name.
func queryHas(raw, name string) bool {
	for _, frag := range strings.Split(raw, "&") {
		k, _, _ := strings.Cut(frag, "=")
		if k, err := url.QueryUnescape(k); err == nil && k == name {
			return true
		}
	}
	return false
}

// redactedURL drops the userinfo and replaces the values of the named query parameters with REDACTED.
func redactedURL(raw string, names []string) string {
	u, err := url.Parse(raw)
	if err != nil {
		raw, _, _ = strings.Cut(raw, "?")
		return raw
	}
	u.User = nil
	frags := strings.Split(u.RawQuery, "&")
	for i, frag := range frags {
		k, _, _ := strings.Cut(frag, "=")
		uk, err := url.QueryUnescape(k)
		if err != nil {
			continue
		}
		for _, n := range names {
			if uk == n {
				frags[i] = k + "=REDACTED"
			}
		}
	}
	u.RawQuery = strings.Join(frags, "&")
	return u.String()
}
