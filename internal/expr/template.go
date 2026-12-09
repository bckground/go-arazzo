package expr

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// Value compiles an arbitrary value: strings are templates. A bare
// expression string (`$inputs.n`) yields the typed value; `{$expr}`
// occurrences, including a whole string "{$x}", are embedded (scalars
// stringified, structures as JSON, strings as-is). Non-strings are literals;
// maps and slices recurse. A map shaped like a 1.1 Selector Object (context,
// selector, type) is evaluated as a selector.
type Value interface {
	Eval(sc *Scope) any
	StepRefs() []string
}

// ParseValue compiles v as a Value.
func ParseValue(v any, ver Version) (Value, error) {
	n, err := Normalize(v)
	if err != nil {
		return nil, err
	}
	return parseValue(n, ver)
}

type literal struct{ v any }

func (l literal) Eval(*Scope) any    { return clone(l.v) }
func (l literal) StepRefs() []string { return nil }

type embedded struct{ t *template }

func (e embedded) Eval(sc *Scope) any { return e.t.eval(sc) }
func (e embedded) StepRefs() []string { return e.t.stepRefs() }

type list []Value

func (l list) Eval(sc *Scope) any {
	out := make([]any, len(l))
	for i, v := range l {
		out[i] = v.Eval(sc)
	}
	return out
}

func (l list) StepRefs() []string {
	var refs [][]string
	for _, v := range l {
		refs = append(refs, v.StepRefs())
	}
	return mergeRefs(refs...)
}

type object struct {
	keys []string // sorted
	vals []Value
}

func (o object) Eval(sc *Scope) any {
	out := make(map[string]any, len(o.keys))
	for i, k := range o.keys {
		out[k] = o.vals[i].Eval(sc)
	}
	return out
}

func (o object) StepRefs() []string {
	var refs [][]string
	for _, v := range o.vals {
		refs = append(refs, v.StepRefs())
	}
	return mergeRefs(refs...)
}

func parseValue(v any, ver Version) (Value, error) {
	switch x := v.(type) {
	case string:
		return parseString(x, ver)
	case []any:
		l := make(list, len(x))
		for i, e := range x {
			c, err := parseValue(e, ver)
			if err != nil {
				return nil, err
			}
			l[i] = c
		}
		return l, nil
	case map[string]any:
		if ver == V11 {
			if spec, ok := selectorShape(x); ok {
				return ParseSelector(spec, ver)
			}
		}
		o := object{keys: make([]string, 0, len(x))}
		for k := range x {
			o.keys = append(o.keys, k)
		}
		sort.Strings(o.keys)
		for _, k := range o.keys {
			c, err := parseValue(x[k], ver)
			if err != nil {
				return nil, err
			}
			o.vals = append(o.vals, c)
		}
		return o, nil
	}
	return literal{v}, nil
}

// selectorShape reports whether m has exactly the fields of a Selector Object:
// strings, except type, which may be an Expression Type Object.
func selectorShape(m map[string]any) (SelectorSpec, bool) {
	var spec SelectorSpec
	for k, v := range m {
		if t, ok := v.(map[string]any); ok && k == "type" {
			if spec.Type, spec.TypeVersion, ok = expressionType(t); !ok {
				return spec, false
			}
			continue
		}
		s, ok := v.(string)
		if !ok {
			return spec, false
		}
		switch k {
		case "context":
			spec.Context = s
		case "selector":
			spec.Selector = s
		case "type":
			spec.Type = s
		case "typeVersion":
			spec.TypeVersion = s
		default:
			return spec, false
		}
	}
	_, hasCtx := m["context"]
	_, hasSel := m["selector"]
	_, hasType := m["type"]
	return spec, hasCtx && hasSel && hasType
}

// expressionType reads an Expression Type Object: string type and version, nothing else.
func expressionType(m map[string]any) (typ, version string, ok bool) {
	typ, okType := m["type"].(string)
	version, okVersion := m["version"].(string)
	return typ, version, okType && okVersion && len(m) == 2
}

func parseString(s string, ver Version) (Value, error) {
	if strings.HasPrefix(s, "$") {
		e, err := parseExpression(s, ver, false)
		if err == nil {
			return e, nil
		}
		if knownRoots[leadingWord(s[1:])] {
			return nil, err
		}
	}
	t, err := parseTemplate(s, ver)
	if err != nil {
		return nil, err
	}
	if !t.hasExpr() {
		return literal{s}, nil
	}
	return embedded{t}, nil
}

var knownRoots = map[string]bool{
	"url": true, "method": true, "statusCode": true, "request": true, "response": true, "message": true,
	"inputs": true, "outputs": true, "steps": true, "workflows": true, "sourceDescriptions": true,
	"components": true, "self": true,
}

func leadingWord(s string) string {
	end := strings.IndexFunc(s, func(r rune) bool { return !unicode.IsLetter(r) })
	if end < 0 {
		return s
	}
	return s[:end]
}

type tpart struct {
	lit string
	ex  *expression // nil for literal text
}

// template is text with `{$expr}` occurrences.
type template struct{ parts []tpart }

func parseTemplate(s string, ver Version) (*template, error) {
	t := &template{}
	for len(s) > 0 {
		start := strings.Index(s, "{$")
		end := -1
		if start >= 0 {
			end = strings.IndexByte(s[start:], '}')
		}
		if end < 0 { // no more complete occurrences
			t.parts = append(t.parts, tpart{lit: s})
			break
		}
		if start > 0 {
			t.parts = append(t.parts, tpart{lit: s[:start]})
		}
		e, err := parseExpression(s[start+1:start+end], ver, false)
		if err != nil {
			return nil, fmt.Errorf("embedded expression: %w", err)
		}
		t.parts = append(t.parts, tpart{ex: e})
		s = s[start+end+1:]
	}
	return t, nil
}

func (t *template) hasExpr() bool {
	for _, p := range t.parts {
		if p.ex != nil {
			return true
		}
	}
	return false
}

func (t *template) eval(sc *Scope) string {
	var b strings.Builder
	for _, p := range t.parts {
		if p.ex != nil {
			b.WriteString(stringify(p.ex.Eval(sc)))
		} else {
			b.WriteString(p.lit)
		}
	}
	return b.String()
}

func (t *template) stepRefs() []string {
	var refs [][]string
	for _, p := range t.parts {
		if p.ex != nil {
			refs = append(refs, p.ex.StepRefs())
		}
	}
	return mergeRefs(refs...)
}
