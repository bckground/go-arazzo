package expr

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	lib "github.com/speakeasy-api/openapi/expression"
	"github.com/speakeasy-api/openapi/jsonpointer"
)

// Expression is one runtime expression, e.g. `$response.body#/id`.
type Expression interface {
	Eval(sc *Scope) any // nil when it does not resolve
	StepRefs() []string // step IDs read through $steps.<id>.outputs, sorted
}

// ParseExpression compiles a runtime expression under the grammar of v.
func ParseExpression(src string, v Version) (Expression, error) {
	return parseExpression(src, v, false)
}

type expression struct {
	root  string   // url method statusCode self request response message inputs outputs steps workflows sourceDescriptions
	ref   string   // header query path body
	id    string   // step ID, workflow ID or source name
	io    string   // workflows: inputs or outputs
	names []string // dotted name parts
	tail  []string // de-reference path after a fixed root (loose only)
	ptr   string
	loose bool // names resolve to the longest defined prefix, the rest de-references
}

// parseExpression parses src. loose enables the simple-condition rules: dotted
// de-reference after fixed roots and longest-defined-name resolution.
func parseExpression(src string, ver Version, loose bool) (*expression, error) {
	if !strings.HasPrefix(src, "$") {
		return nil, fmt.Errorf("expression %q must begin with $", src)
	}
	if strings.ContainsFunc(src, func(r rune) bool { return r <= ' ' || r == '{' || r == '}' || r == 0x7f }) {
		return nil, fmt.Errorf("expression %q contains invalid characters", src)
	}
	base, ptr, hasPtr := strings.Cut(src, "#")
	if hasPtr {
		if err := validPointer(ptr); err != nil {
			return nil, fmt.Errorf("expression %q: %w", src, err)
		}
	}
	parts := strings.Split(base, ".")
	e := &expression{root: parts[0][1:], ptr: ptr, loose: loose}
	need := func(n int) error {
		if len(parts) < n {
			return fmt.Errorf("expression %q is incomplete", src)
		}
		return nil
	}
	checked := base // the part handed to the library
	var allowPtr bool
	switch e.root {
	case "url", "method", "statusCode", "self":
		if loose {
			checked, e.tail = parts[0], parts[1:]
		}
	case "request", "response", "message":
		if err := need(2); err != nil {
			return nil, err
		}
		e.ref = parts[1]
		switch e.ref {
		case "body", "payload":
			e.ref, allowPtr = "body", true
			if loose {
				checked, e.tail = strings.Join(parts[:2], "."), parts[2:]
			}
		case "header", "query", "path":
			if err := need(3); err != nil {
				return nil, err
			}
			e.names = parts[2:]
		}
	case "inputs", "outputs":
		if err := need(2); err != nil {
			return nil, err
		}
		e.names, allowPtr = parts[1:], true
	case "steps":
		if err := need(4); err != nil {
			return nil, err
		}
		if parts[2] != "outputs" {
			return nil, fmt.Errorf("expression %q: expected $steps.<id>.outputs.<name>", src)
		}
		e.id, e.names, allowPtr = parts[1], parts[3:], true
	case "workflows":
		if err := need(4); err != nil {
			return nil, err
		}
		if parts[2] != "inputs" && parts[2] != "outputs" {
			return nil, fmt.Errorf("expression %q: expected inputs or outputs", src)
		}
		e.id, e.io, e.names, allowPtr = parts[1], parts[2], parts[3:], true
	case "sourceDescriptions":
		if err := need(3); err != nil {
			return nil, err
		}
		e.id, e.names = parts[1], parts[2:]
	default:
		return nil, fmt.Errorf("expression %q: unsupported root", src)
	}
	if hasPtr && (!allowPtr || len(e.tail) > 0) {
		return nil, fmt.Errorf("expression %q: JSON pointer not allowed here", src)
	}
	if slices.Contains(e.names, "") {
		return nil, fmt.Errorf("expression %q has an empty name", src)
	}
	var opts []lib.ValidateOption
	if ver == V11 {
		opts = append(opts, lib.WithArazzo11Grammar())
	}
	if err := lib.Expression(checked).Validate(opts...); err != nil {
		return nil, err
	}
	return e, nil
}

func (e *expression) StepRefs() []string {
	if e.root == "steps" {
		return []string{e.id}
	}
	return nil
}

func (e *expression) Eval(sc *Scope) any {
	if sc == nil {
		sc = &Scope{}
	}
	if e.loose && len(e.names) > 1 && e.ptr == "" {
		for k := len(e.names); k >= 1; k-- {
			if v, ok := e.lookup(sc, strings.Join(e.names[:k], ".")); ok {
				return deref(v, e.names[k:])
			}
		}
		return nil
	}
	v, _ := e.lookup(sc, strings.Join(e.names, "."))
	if e.ptr != "" {
		v = pointerTarget(v, e.ptr)
	}
	return deref(v, e.tail)
}

func (e *expression) lookup(sc *Scope, name string) (any, bool) {
	switch e.root {
	case "url":
		return nonEmpty(sc.URL)
	case "method":
		return nonEmpty(sc.Method)
	case "self":
		return nonEmpty(sc.Self)
	case "statusCode":
		if sc.StatusCode == nil {
			return nil, false
		}
		return json.Number(strconv.Itoa(*sc.StatusCode)), true
	case "request":
		return e.message(sc.Request, name)
	case "response":
		return e.message(sc.Response, name)
	case "message":
		return e.message(sc.Message, name)
	case "inputs":
		v, ok := sc.Inputs[name]
		return v, ok
	case "outputs":
		v, ok := sc.Outputs[name]
		return v, ok
	case "steps":
		v, ok := sc.Steps[e.id][name]
		return v, ok
	case "workflows":
		w := sc.Workflows[e.id]
		m := w.Inputs
		if e.io == "outputs" {
			m = w.Outputs
		}
		v, ok := m[name]
		return v, ok
	case "sourceDescriptions":
		v, ok := sc.Sources[e.id][name]
		return v, ok
	}
	return nil, false
}

func nonEmpty(s string) (any, bool) {
	if s == "" {
		return nil, false
	}
	return s, true
}

func (e *expression) message(m *Message, name string) (any, bool) {
	if m == nil {
		return nil, false
	}
	switch e.ref {
	case "body":
		return m.Body, m.Body != nil
	case "header":
		keys := make([]string, 0, len(m.Header))
		for k := range m.Header {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if strings.EqualFold(k, name) && len(m.Header[k]) > 0 {
				return m.Header[k][0], true
			}
		}
	case "query":
		v, ok := m.Query[name]
		return v, ok
	case "path":
		v, ok := m.Path[name]
		return v, ok
	}
	return nil, false
}

func pointerTarget(v any, ptr string) any {
	if ptr == "" {
		return v
	}
	t, err := jsonpointer.GetTarget(v, jsonpointer.JSONPointer(ptr))
	if err != nil {
		return nil
	}
	return t
}

func deref(v any, path []string) any {
	for _, k := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}
