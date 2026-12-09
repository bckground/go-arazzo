package engine

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/speakeasy-api/openapi/arazzo"
	"github.com/speakeasy-api/openapi/expression"
	"github.com/speakeasy-api/openapi/jsonpointer"
	"github.com/speakeasy-api/openapi/openapi"
)

var operationPathRe = regexp.MustCompile(`^\{?\$sourceDescriptions\.([^.{}]+)\.url\}?#(.*)$`)

// target is a resolved OpenAPI operation.
type target struct {
	source    string
	op        Operation
	security  []SecurityRequirement
	mediaType []string // declared request media types, in document order
}

// target resolves the step's operationId or operationPath. ok is false after a finding.
func (c *compiler) target(l loc, s *arazzo.Step) (target, bool) {
	switch {
	case s.WorkflowID != nil:
		c.fail(l, "workflowId", unsupported("workflow steps"))
	case s.ChannelPath != nil:
		c.fail(l, "channelPath", unsupported("AsyncAPI steps"))
	case s.Action != nil:
		c.fail(l, "action", unsupported("AsyncAPI steps"))
	case s.OperationPath != nil:
		return c.byPath(l, s.OperationPath.String())
	case s.OperationID != nil:
		return c.byID(l, *s.OperationID)
	}
	return target{}, false
}

func (c *compiler) byID(l loc, ref expression.Expression) (target, bool) {
	const field = "operationId"
	var source, id string
	if ref.IsExpression(expression.WithArazzo11Grammar()) {
		_, name, parts, _ := ref.GetParts()
		source, id = name, strings.Join(parts, ".")
	} else {
		// Bare: validation guarantees a single API source description.
		for _, sd := range c.doc.Arazzo.SourceDescriptions {
			if sd != nil && sd.Type != arazzo.SourceDescriptionTypeArazzo {
				source = sd.Name
				break
			}
		}
		id = ref.String()
	}
	doc, ok := c.openapi(l, field, source)
	if !ok {
		return target{}, false
	}
	for path, item := range doc.GetPaths().All() {
		pi := item.GetObject()
		if pi == nil {
			continue
		}
		for method, op := range pi.All() {
			if op.GetOperationID() == id {
				return c.resolved(l, field, source, doc, path, strings.ToUpper(string(method)), op)
			}
		}
		for method, op := range pi.GetAdditionalOperations().All() {
			if op.GetOperationID() == id {
				return c.resolved(l, field, source, doc, path, method, op)
			}
		}
	}
	c.fail(l, field, fmt.Errorf("operation %q not found under paths of source description %q", id, source))
	return target{}, false
}

func (c *compiler) byPath(l loc, ref string) (target, bool) {
	const field = "operationPath"
	m := operationPathRe.FindStringSubmatch(ref)
	if m == nil {
		c.fail(l, field, fmt.Errorf("malformed operationPath %q", ref))
		return target{}, false
	}
	source := m[1]
	doc, ok := c.openapi(l, field, source)
	if !ok {
		return target{}, false
	}
	var tokens []string
	if strings.HasPrefix(m[2], "/") {
		for _, t := range strings.Split(m[2][1:], "/") {
			tokens = append(tokens, jsonpointer.UnescapeString(t))
		}
	}
	if len(tokens) >= 3 && tokens[0] == "paths" {
		item, _ := doc.GetPaths().Get(tokens[1])
		pi := item.GetObject()
		switch {
		case len(tokens) == 3:
			if op := pi.GetOperation(openapi.HTTPMethod(strings.ToLower(tokens[2]))); op != nil {
				return c.resolved(l, field, source, doc, tokens[1], strings.ToUpper(tokens[2]), op)
			}
		case len(tokens) == 4 && tokens[2] == "additionalOperations":
			if op, ok := pi.GetAdditionalOperations().Get(tokens[3]); ok && op != nil {
				return c.resolved(l, field, source, doc, tokens[1], tokens[3], op)
			}
		}
	}
	c.fail(l, field, fmt.Errorf("%q does not reference an operation under paths", ref))
	return target{}, false
}

// openapi returns the loaded OpenAPI document of a source description.
func (c *compiler) openapi(l loc, field, source string) (*openapi.OpenAPI, bool) {
	sd := c.doc.Sources.Get(source)
	switch {
	case sd == nil:
		c.fail(l, field, fmt.Errorf("source description %q is not loaded", source))
	case sd.AsyncAPI != nil:
		c.fail(l, field, unsupported("AsyncAPI steps"))
	case sd.OpenAPI == nil:
		c.fail(l, field, unsupported(fmt.Sprintf("references to %s source description %q", sd.Type, source)))
	default:
		return sd.OpenAPI, true
	}
	return nil, false
}

func (c *compiler) resolved(l loc, field, source string, doc *openapi.OpenAPI, path, method string, op *openapi.Operation) (target, bool) {
	t := target{source: source, op: Operation{ID: op.GetOperationID(), Method: method, Path: path}}
	for mt := range op.GetRequestBody().GetObject().GetContent().Keys() {
		t.mediaType = append(t.mediaType, mt)
	}
	reqs := doc.GetSecurity()
	if op.GetCore().Security.Present {
		reqs = op.GetSecurity()
	}
	ok := true
	for _, req := range reqs {
		if req == nil {
			continue
		}
		alt := SecurityRequirement{}
		for key, scopes := range req.All() {
			ref, _ := doc.GetComponents().GetSecuritySchemes().Get(key)
			def := ref.GetObject()
			if def == nil {
				c.fail(l, field, fmt.Errorf("security scheme %q is not defined in source description %q", key, source))
				ok = false
				continue
			}
			s := SecurityScheme{
				Key:          key,
				Type:         string(def.GetType()),
				In:           string(def.GetIn()),
				Name:         def.GetName(),
				Scheme:       def.GetScheme(),
				BearerFormat: def.GetBearerFormat(),
			}
			if len(scopes) > 0 {
				s.Scopes = slices.Clone(scopes)
			}
			alt = append(alt, s)
		}
		t.security = append(t.security, alt)
	}
	return t, ok
}
