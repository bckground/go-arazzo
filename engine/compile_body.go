package engine

import (
	"fmt"
	"mime"
	"strings"

	"github.com/bckground/go-arazzo/internal/expr"
	"github.com/speakeasy-api/openapi/arazzo"
	crit "github.com/speakeasy-api/openapi/arazzo/criterion"
	"go.yaml.in/yaml/v3"
)

func (c *compiler) body(l loc, rb *arazzo.RequestBody, declared []string) *body {
	b := &body{contentType: contentType(declared)}
	if rb.ContentType != nil {
		b.contentType = *rb.ContentType
	}
	v, err := c.value(rb.Payload)
	if err != nil {
		c.fail(l, "requestBody.payload", err)
	}
	b.payload = v
	for i, r := range rb.Replacements {
		if r == nil {
			continue
		}
		if rep, ok := c.replacement(l, fmt.Sprintf("requestBody.replacements[%d]", i), r, b.contentType); ok {
			b.replacements = append(b.replacements, rep)
		}
	}
	return b
}

// replacement compiles a payload replacement. XPath targets, XML payloads,
// non-RFC 9535 JSONPath and Selector Object values are unsupported.
func (c *compiler) replacement(l loc, field string, r *arazzo.PayloadReplacement, contentType string) (replacement, bool) {
	spec := expr.ReplacementSpec{Target: string(r.Target)}
	switch ts := r.TargetSelectorType; {
	case ts.IsTypeProvided():
		spec.TargetSelectorType = string(ts.GetType())
		if v := ts.GetVersion(); ts.GetType() == crit.CriterionTypeJsonPath && v != "" && v != crit.CriterionTypeVersionRFC9535 {
			c.fail(l, field, unsupported(fmt.Sprintf("jsonpath %s", v)))
			return replacement{}, false
		}
	case isXML(contentType):
		c.fail(l, field, unsupported("XML payload replacements"))
		return replacement{}, false
	}
	if c.ver == expr.V11 && isSelector(r.Value) {
		c.fail(l, field+".value", unsupported("Selector Object values"))
		return replacement{}, false
	}
	if r.Value != nil {
		v, err := nodeValue(r.Value)
		if err != nil {
			c.fail(l, field+".value", err)
			return replacement{}, false
		}
		spec.Value = v
	}
	parsed, err := expr.ParseReplacement(spec, c.ver)
	if err != nil {
		c.fail(l, field, err)
		return replacement{}, false
	}
	return replacement{target: spec.Target, Replacement: parsed}, true
}

func isXML(contentType string) bool {
	mt, _, err := mime.ParseMediaType(contentType)
	return err == nil && (mt == "application/xml" || mt == "text/xml" || strings.HasSuffix(mt, "+xml"))
}

// isSelector reports whether n is a Selector Object: a mapping with context and selector.
func isSelector(n *yaml.Node) bool {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if n == nil || n.Kind != yaml.MappingNode {
		return false
	}
	var ctx, sel bool
	for i := 0; i+1 < len(n.Content); i += 2 {
		ctx = ctx || n.Content[i].Value == "context"
		sel = sel || n.Content[i].Value == "selector"
	}
	return ctx && sel
}

// contentType picks the media type when the step omits it: the only declared
// one; among several, application/json, else the first; none, application/json.
func contentType(declared []string) string {
	const json = "application/json"
	switch {
	case len(declared) == 1:
		return declared[0]
	case len(declared) == 0:
		return json
	}
	for _, d := range declared {
		if d == json {
			return json
		}
	}
	return declared[0]
}
