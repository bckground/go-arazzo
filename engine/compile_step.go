package engine

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/bckground/go-arazzo/internal/expr"
	"github.com/speakeasy-api/openapi/arazzo"
	crit "github.com/speakeasy-api/openapi/arazzo/criterion"
	"go.yaml.in/yaml/v3"
)

func (c *compiler) workflow(w *arazzo.Workflow) *flow {
	l := loc{workflow: c.qualify(w.WorkflowID)}
	a := c.doc.d.arazzo
	fl := &flow{id: l.workflow, prefix: c.qualify(""), sources: map[string]map[string]any{}}
	for i, d := range w.DependsOn {
		if id, ok := c.workflowRef(l, fmt.Sprintf("dependsOn[%d]", i), d); ok {
			fl.deps = append(fl.deps, id)
		}
	}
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
		sch, err := compileSchema(node, comps, &c.converted)
		if err != nil {
			c.fail(l, "inputs", err)
		}
		fl.inputs = sch
	}
	index := map[string]int{}
	for _, s := range w.Steps {
		if s != nil {
			index[s.StepID] = len(index)
		}
	}
	shared := actions{
		success: c.successActions(l, "successActions", w.SuccessActions, index),
		failure: c.failureActions(l, "failureActions", w.FailureActions, index),
	}
	inherited := c.resolveParams(w.Parameters)
	for _, s := range w.Steps {
		if s != nil {
			fl.steps = append(fl.steps, c.step(l.workflow, s, inherited, index, shared))
		}
	}
	fl.outputs = c.outputs(l, w.Outputs)
	if own := c.forkFields(l, w.GetRootNode(), w.GetCore().GetUnknownProperties(), workflowForkFields); c.fork {
		c.workflowFork(l, own, fl)
	}
	c.order(l, fl, slices.ContainsFunc(w.Steps, func(s *arazzo.Step) bool { return s != nil && len(s.DependsOn) > 0 }))
	return fl
}

// actions are a workflow's own success and failure actions.
type actions struct{ success, failure []action }

func (c *compiler) step(
	workflowID string,
	s *arazzo.Step,
	inherited []rawParam,
	index map[string]int,
	shared actions,
) *step {
	l := loc{workflow: workflowID, step: s.StepID}
	st := &step{id: s.StepID, doc: index[s.StepID], deps: c.stepDeps(l, s, index)}
	own := c.resolveParams(s.Parameters)
	if s.WorkflowID != nil {
		st.workflow, _ = c.workflowRef(l, "workflowId", *s.WorkflowID)
		if s.Timeout != nil {
			c.fail(l, "timeout", errors.New("workflow steps cannot have a timeout"))
		}
		st.inputs = c.inputs(l, "parameters", own, inherited)
	} else {
		t, ok := c.target(l, s)
		if ok {
			st.source, st.kind, st.op, st.security = c.qualify(t.source), t.kind, t.op, t.security
			if prev, used := c.sources[st.source]; used && prev.u != c.unit {
				c.fail(l, "", fmt.Errorf("client key %q is used by two source descriptions", st.source))
			} else {
				c.sources[st.source] = named{c.unit, t.source}
				c.use(st.source, t.kind, t.security)
			}
		}
		if s.CorrelationID != nil {
			v, err := c.value(s.CorrelationID)
			if err != nil {
				c.fail(l, "correlationId", err)
			}
			st.correlation = v
		}
		if s.Timeout != nil {
			st.timeout = time.Duration(math.MaxInt64) // saturated
			if int64(*s.Timeout) <= int64(math.MaxInt64/time.Millisecond) {
				st.timeout = time.Duration(*s.Timeout) * time.Millisecond
			}
		}
		st.params = c.params(l, own, inherited)
		if rb := s.RequestBody; rb != nil {
			st.body = c.body(l, rb, t.mediaType)
		}
	}
	for i, cr := range s.SuccessCriteria {
		if cr == nil {
			continue
		}
		if parsed, ok := c.criterion(l, fmt.Sprintf("successCriteria[%d]", i), cr); ok {
			st.criteria = append(st.criteria, parsed)
		}
	}
	st.outputs = c.outputs(l, s.Outputs)
	if own := c.forkFields(l, s.GetRootNode(), s.GetCore().GetUnknownProperties(), stepForkFields); c.fork {
		if n := own["compensation"]; n != nil {
			st.compensation = c.compensation(l, n)
		}
	}
	success := c.successActions(l, "onSuccess", s.OnSuccess, index)
	failure := c.failureActions(l, "onFailure", s.OnFailure, index)
	st.refs = ownRefs(st, own, slices.Concat(success, failure), index)
	st.onSuccess = merge(success, shared.success)
	st.onFailure = merge(failure, shared.failure)
	st.joins = joinRefs(st, index)
	return st
}

func (c *compiler) criterion(l loc, field string, cr *crit.Criterion) (criterion, bool) {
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
		c.fail(l, field, err)
		return criterion{}, false
	}
	return criterion{condition: cr.Condition, Criterion: parsed}, true
}

// inputs maps parameters to workflow inputs by name, ignoring in: own ones,
// then inherited ones they do not override.
func (c *compiler) inputs(l loc, field string, own, inherited []rawParam) []param {
	seen := map[string]bool{}
	var out []param
	for _, p := range append(slices.Clone(own), inherited...) {
		if seen[p.name] {
			continue
		}
		seen[p.name] = true
		v, err := c.value(p.value)
		if err != nil {
			c.fail(l, field+"."+p.name, err)
			continue
		}
		out = append(out, param{name: p.name, value: v})
	}
	return out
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
		p := rp.Get(c.doc.d.arazzo.Components)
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
	key := func(p rawParam) string { return paramKey(p.name, p.in) }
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
			c.fail(l, field, fmt.Errorf("parameter %q: operation steps require in", p.name))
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

// paramKey identifies a parameter: name and in; header names case-insensitive.
func paramKey(name, in string) string {
	if in == "header" {
		return in + ":" + strings.ToLower(name)
	}
	return in + ":" + name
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
		if v, err = nodeValue(n, &c.converted); err != nil {
			return nil, err
		}
	}
	return expr.ParseValue(v, c.ver)
}
