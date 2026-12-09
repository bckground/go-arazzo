package expr

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/speakeasy-api/jsonpath/pkg/jsonpath"
	"go.yaml.in/yaml/v3"
)

// jsonPath is a compiled RFC 9535 query, optionally containing `{$expr}`
// occurrences that are substituted before compilation.
type jsonPath struct {
	t     *template
	fixed *jsonpath.JSONPath // set when t has no expressions
}

func parseJSONPath(s string, ver Version) (jsonPath, error) {
	t, err := parseTemplate(s, ver)
	if err != nil {
		return jsonPath{}, err
	}
	if t.hasExpr() {
		if blank, ok := t.blankedIfQuoted(); ok {
			if _, err := compileJSONPath(blank); err != nil {
				return jsonPath{}, err
			}
		}
		return jsonPath{t: t}, nil
	}
	p, err := compileJSONPath(s)
	return jsonPath{fixed: p}, err
}

func compileJSONPath(s string) (p *jsonpath.JSONPath, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("jsonpath %q: %v", s, r)
		}
	}()
	return jsonpath.NewPath(s)
}

// scanQuote advances the string-literal state over text.
func scanQuote(text string, quote byte, escaped bool) (byte, bool) {
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case escaped:
			escaped = false
		case quote != 0 && c == '\\':
			escaped = true
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '\'' || c == '"'):
			quote = c
		}
	}
	return quote, escaped
}

// blankedIfQuoted returns the text with placeholders removed, when every
// placeholder sits inside a quoted string literal.
func (t *template) blankedIfQuoted() (string, bool) {
	var b strings.Builder
	var quote byte
	escaped := false
	for _, p := range t.parts {
		if p.ex != nil {
			if quote == 0 {
				return "", false
			}
			continue
		}
		quote, escaped = scanQuote(p.lit, quote, escaped)
		b.WriteString(p.lit)
	}
	return b.String(), true
}

// evalJSONPath substitutes expressions; inside a quoted string literal the
// substituted text has backslashes and the quote character escaped.
func (t *template) evalJSONPath(sc *Scope) string {
	var b strings.Builder
	var quote byte
	escaped := false
	for _, p := range t.parts {
		if p.ex == nil {
			quote, escaped = scanQuote(p.lit, quote, escaped)
			b.WriteString(p.lit)
			continue
		}
		s := stringify(p.ex.Eval(sc))
		if quote != 0 {
			s = strings.ReplaceAll(s, `\`, `\\`)
			s = strings.ReplaceAll(s, string(quote), `\`+string(quote))
		}
		b.WriteString(s)
		escaped = false
	}
	return b.String()
}

func (j jsonPath) stepRefs() []string {
	if j.t == nil {
		return nil
	}
	return j.t.stepRefs()
}

func (j jsonPath) compile(sc *Scope) (*jsonpath.JSONPath, error) {
	if j.fixed != nil {
		return j.fixed, nil
	}
	return compileJSONPath(j.t.evalJSONPath(sc))
}

// query returns the live nodes matched in root.
func query(p *jsonpath.JSONPath, root *yaml.Node) (nodes []*yaml.Node, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("jsonpath: %v", r)
		}
	}()
	return p.Query(root), nil
}

// queryValues evaluates the path against v and returns matched values.
func (j jsonPath) queryValues(sc *Scope, v any) ([]any, error) {
	p, err := j.compile(sc)
	if err != nil {
		return nil, err
	}
	nodes, err := query(p, toNode(v))
	if err != nil {
		return nil, err
	}
	out := make([]any, len(nodes))
	for i, n := range nodes {
		out[i] = fromNode(n)
	}
	return out, nil
}

func toNode(v any) *yaml.Node {
	switch x := v.(type) {
	case nil:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}
	case bool:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: fmt.Sprint(x)}
	case json.Number:
		tag := "!!int"
		if strings.ContainsAny(string(x), ".eE") {
			tag = "!!float"
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: string(x)}
	case string:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: x}
	case []any:
		n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, e := range x {
			n.Content = append(n.Content, toNode(e))
		}
		return n
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, k := range keys {
			n.Content = append(n.Content, toNode(k), toNode(x[k]))
		}
		return n
	}
	return toNode(nil)
}

func fromNode(n *yaml.Node) any {
	switch n.Kind {
	case yaml.AliasNode:
		if n.Alias != nil {
			return fromNode(n.Alias)
		}
	case yaml.SequenceNode:
		out := make([]any, len(n.Content))
		for i, c := range n.Content {
			out[i] = fromNode(c)
		}
		return out
	case yaml.MappingNode:
		out := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			out[n.Content[i].Value] = fromNode(n.Content[i+1])
		}
		return out
	case yaml.ScalarNode:
		switch n.Tag {
		case "!!null":
			return nil
		case "!!bool":
			return n.Value == "true"
		case "!!int", "!!float":
			return json.Number(n.Value)
		}
		return n.Value
	}
	return nil
}
