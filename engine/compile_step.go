package engine

import (
	"fmt"
	"strings"
	"time"

	"github.com/bckground/go-arazzo/internal/expr"
	"github.com/speakeasy-api/openapi/arazzo"
	"go.yaml.in/yaml/v3"
)

func (c *compiler) workflow(w *arazzo.Workflow) *flow {
	l := loc{workflow: w.WorkflowID}
	if len(w.DependsOn) > 0 {
		c.fail(l, "dependsOn", unsupported("workflow dependsOn"))
	}
	if len(w.SuccessActions) > 0 {
		c.fail(l, "successActions", unsupported("success actions"))
	}
	if len(w.FailureActions) > 0 {
		c.fail(l, "failureActions", unsupported("failure actions"))
	}
	a := c.doc.Arazzo
	fl := &flow{id: w.WorkflowID, sources: map[string]map[string]any{}}
	for _, sd := range a.SourceDescriptions {
		if sd != nil {
			fl.sources[sd.Name] = map[string]any{"url": sd.URL}
		}
	}
	if a.Self != nil {
		fl.self = *a.Self
	}
	if node := w.GetCore().Inputs.ValueNode; node != nil {
		var comps *yaml.Node
		if a.Components != nil {
			comps = a.Components.GetCore().Inputs.ValueNode
		}
		sch, err := compileSchema(node, comps)
		if err != nil {
			c.fail(l, "inputs", err)
		}
		fl.inputs = sch
	}
	inherited := c.resolveParams(w.Parameters)
	for _, s := range w.Steps {
		if s != nil {
			fl.steps = append(fl.steps, c.step(l.workflow, s, inherited))
		}
	}
	fl.outputs = c.outputs(l, w.Outputs)
	return fl
}

func (c *compiler) step(workflowID string, s *arazzo.Step, inherited []rawParam) *step {
	l := loc{workflow: workflowID, step: s.StepID}
	st := &step{id: s.StepID}
	if len(s.DependsOn) > 0 {
		c.fail(l, "dependsOn", unsupported("step dependsOn"))
	}
	if len(s.OnSuccess) > 0 {
		c.fail(l, "onSuccess", unsupported("success actions"))
	}
	if len(s.OnFailure) > 0 {
		c.fail(l, "onFailure", unsupported("failure actions"))
	}
	t, ok := c.target(l, s)
	if ok {
		st.source, st.op, st.security = t.source, t.op, t.security
		c.use(t.source, t.security)
	}
	if s.Timeout != nil {
		st.timeout = time.Duration(*s.Timeout) * time.Millisecond
	}
	st.params = c.params(l, c.resolveParams(s.Parameters), inherited)
	if rb := s.RequestBody; rb != nil {
		st.body = c.body(l, rb, t.mediaType)
	}
	for i, cr := range s.SuccessCriteria {
		if cr == nil {
			continue
		}
		spec := expr.CriterionSpec{
			Condition:   cr.Condition,
			Type:        string(cr.Type.GetType()),
			TypeVersion: string(cr.Type.GetVersion()),
		}
		if cr.Context != nil {
			spec.Context = cr.Context.String()
		}
		parsed, err := expr.ParseCriterion(spec, c.ver)
		if err != nil {
			c.fail(l, fmt.Sprintf("successCriteria[%d]", i), err)
			continue
		}
		st.criteria = append(st.criteria, criterion{condition: cr.Condition, Criterion: parsed})
	}
	st.outputs = c.outputs(l, s.Outputs)
	return st
}

// rawParam is a parameter with its reusable reference resolved.
type rawParam struct {
	name, in string
	value    *yaml.Node
}

func (c *compiler) resolveParams(ps []*arazzo.ReusableParameter) []rawParam {
	var out []rawParam
	for _, rp := range ps {
		if rp == nil {
			continue
		}
		p := rp.Get(c.doc.Arazzo.Components)
		if p == nil {
			continue // validation reports unresolved references
		}
		r := rawParam{name: p.Name, value: p.Value}
		if p.In != nil {
			r.in = string(*p.In)
		}
		if rp.Value != nil {
			r.value = rp.Value
		}
		out = append(out, r)
	}
	return out
}

// params merges own and inherited parameters: own ones, then inherited ones
// they do not override (key: name and in; header names case-insensitive).
func (c *compiler) params(l loc, own, inherited []rawParam) []param {
	key := func(p rawParam) string {
		if p.in == "header" {
			return p.in + ":" + strings.ToLower(p.name)
		}
		return p.in + ":" + p.name
	}
	seen := map[string]bool{}
	merged := append([]rawParam(nil), own...)
	for _, p := range own {
		seen[key(p)] = true
	}
	for _, p := range inherited {
		if !seen[key(p)] {
			merged = append(merged, p)
		}
	}
	var out []param
	for _, p := range merged {
		field := "parameters." + p.name
		if p.in == "" {
			c.fail(l, "parameters", fmt.Errorf("parameter %q: operation steps require in", p.name))
			continue
		}
		v, err := c.value(p.value)
		if err != nil {
			c.fail(l, field, err)
			continue
		}
		out = append(out, param{name: p.name, in: p.in, value: v})
	}
	return out
}

func (c *compiler) body(l loc, rb *arazzo.RequestBody, declared []string) *body {
	if len(rb.Replacements) > 0 {
		c.fail(l, "requestBody.replacements", unsupported("payload replacements"))
	}
	b := &body{contentType: contentType(declared)}
	if rb.ContentType != nil {
		b.contentType = *rb.ContentType
	}
	v, err := c.value(rb.Payload)
	if err != nil {
		c.fail(l, "requestBody.payload", err)
	}
	b.payload = v
	return b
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

func (c *compiler) outputs(l loc, outs arazzo.Outputs) []output {
	var res []output
	for name, ov := range outs.All() {
		field := "outputs." + name
		var v expr.Value
		var err error
		switch {
		case ov.IsSelector():
			sel := ov.GetSelector()
			v, err = expr.ParseSelector(expr.SelectorSpec{
				Context:     sel.Context.String(),
				Selector:    sel.Selector,
				Type:        string(sel.Type.GetType()),
				TypeVersion: string(sel.Type.GetVersion()),
			}, c.ver)
		case ov.IsExpression():
			v, err = expr.ParseExpression(ov.GetExpression().String(), c.ver)
		default:
			err = fmt.Errorf("output %q has no value", name)
		}
		if err != nil {
			c.fail(l, field, err)
			continue
		}
		res = append(res, output{name: name, value: v})
	}
	return res
}

// value compiles a literal or templated YAML value.
func (c *compiler) value(n *yaml.Node) (expr.Value, error) {
	var v any
	if n != nil {
		var err error
		if v, err = nodeValue(n); err != nil {
			return nil, err
		}
	}
	return expr.ParseValue(v, c.ver)
}
