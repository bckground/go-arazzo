package engine

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/bckground/go-arazzo/internal/expr"
)

// call builds the Call for an attempt of step s. Parameters that evaluate to
// null are omitted. A failing payload replacement fails the step instead. A
// Receive sends nothing: it has a correlation ID, no parameters or body.
func (m *Machine) call(sc *expr.Scope, fl *flow, s *step, attempt int) (Call, *stepFailure) {
	c := Call{
		Workflow:  fl.id,
		Step:      s.id,
		Attempt:   attempt,
		Source:    s.source,
		Kind:      s.kind,
		Operation: s.op,
		Timeout:   s.timeout,
		Security:  cloneSecurity(s.security),
	}
	if s.kind == KindReceive {
		if s.correlation != nil {
			c.CorrelationID = s.correlation.Eval(sc)
		}
		c.Seq = m.seq()
		return c, nil
	}
	for _, p := range s.params {
		if v := p.value.Eval(sc); v != nil {
			c.Parameters = append(c.Parameters, Parameter{Name: p.name, In: p.in, Value: v})
		}
	}
	if s.body != nil {
		payload := s.body.payload.Eval(sc)
		for _, r := range s.body.replacements {
			var err error
			if payload, err = r.Apply(payload, sc); err != nil {
				return Call{}, &stepFailure{FailureCall, fmt.Sprintf("payload replacement %q: %v", r.target, err)}
			}
		}
		c.Body = &Body{ContentType: s.body.contentType, Payload: payload}
	}
	c.Seq = m.seq()
	return c, nil
}

// request exposes a built Call as $request.
func request(c Call) *expr.Message {
	msg := &expr.Message{Header: map[string][]string{}, Query: map[string]any{}, Path: map[string]any{}}
	for _, p := range c.Parameters {
		switch p.In {
		case "header":
			msg.Header[p.Name] = append(msg.Header[p.Name], text(p.Value))
		case "query":
			msg.Query[p.Name] = p.Value
		case "path":
			msg.Path[p.Name] = p.Value
		}
	}
	if c.Body != nil {
		msg.Body = c.Body.Payload
	}
	return msg
}

// text renders a value as header text: strings as-is, other values as JSON.
func text(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func cloneCall(c Call) Call {
	c.Parameters = slices.Clone(c.Parameters)
	for i := range c.Parameters {
		c.Parameters[i].Value = cloneValue(c.Parameters[i].Value)
	}
	if c.Body != nil {
		b := *c.Body
		b.Payload = cloneValue(b.Payload)
		c.Body = &b
	}
	c.CorrelationID = cloneValue(c.CorrelationID)
	c.Security = cloneSecurity(c.Security)
	return c
}

func cloneSecurity(reqs []SecurityRequirement) []SecurityRequirement {
	if reqs == nil {
		return nil
	}
	out := make([]SecurityRequirement, len(reqs))
	for i, r := range reqs {
		out[i] = cloneSchemes(r)
	}
	return out
}

func cloneSchemes(schemes []SecurityScheme) []SecurityScheme {
	if schemes == nil {
		return nil
	}
	out := make([]SecurityScheme, len(schemes))
	for i, s := range schemes {
		s.Scopes = slices.Clone(s.Scopes)
		out[i] = s
	}
	return out
}

func cloneValue(v any) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = cloneValue(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = cloneValue(e)
		}
		return out
	}
	return v
}
