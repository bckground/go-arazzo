package engine

import (
	"fmt"
	"slices"

	"github.com/bckground/go-arazzo/internal/expr"
)

// Machine executes one workflow run as a deterministic state machine. Not safe for concurrent use.
type Machine struct {
	wf *Workflow
	st machineState
}

// machineState is all a machine knows: plain, JSON-serializable data.
type machineState struct {
	NextSeq int      `json:"nextSeq"`
	Frames  []frame  `json:"frames"`
	Pending []Call   `json:"pending"`
	Outcome *Outcome `json:"outcome,omitempty"`
}

// frame is one running workflow.
type frame struct {
	Workflow string                    `json:"workflow"`
	Inputs   map[string]any            `json:"inputs"`
	Step     int                       `json:"step"`    // index of the current step
	Outputs  map[string]map[string]any `json:"outputs"` // step outputs by step ID
}

// Pending returns the unanswered effects, by Seq. The caller owns the result.
func (m *Machine) Pending() []Effect {
	out := make([]Effect, len(m.st.Pending))
	for i, c := range m.st.Pending {
		out[i] = cloneCall(c)
	}
	return out
}

// Outcome reports the result once the workflow has finished.
func (m *Machine) Outcome() (Outcome, bool) {
	if m.st.Outcome == nil {
		return Outcome{}, false
	}
	o := *m.st.Outcome
	if o.Outputs != nil {
		o.Outputs = cloneValue(o.Outputs).(map[string]any)
	}
	if o.Failure != nil {
		f := *o.Failure
		o.Failure = &f
	}
	return o, true
}

// Deliver answers the pending Call seq and advances as far as possible.
func (m *Machine) Deliver(seq int, r Result) error {
	i := slices.IndexFunc(m.st.Pending, func(c Call) bool { return c.Seq == seq })
	if i < 0 {
		return fmt.Errorf("%w: %d", ErrStaleEffect, seq)
	}
	call := m.st.Pending[i]
	m.st.Pending = slices.Delete(m.st.Pending, i, i+1)
	m.complete(call, r)
	m.advance()
	return nil
}

// Wake answers a pending Sleep. No step emits one, so every seq is stale.
func (m *Machine) Wake(seq int) error {
	return fmt.Errorf("%w: %d", ErrStaleEffect, seq)
}

func (m *Machine) top() (*frame, *flow) {
	f := &m.st.Frames[len(m.st.Frames)-1]
	return f, m.wf.flows[f.Workflow]
}

// advance emits the current step's call, or finishes after the last step.
func (m *Machine) advance() {
	if m.st.Outcome != nil || len(m.st.Pending) > 0 {
		return
	}
	f, fl := m.top()
	if f.Step < len(fl.steps) {
		m.st.Pending = append(m.st.Pending, m.call(f, fl, fl.steps[f.Step]))
		return
	}
	m.st.Outcome = &Outcome{Outputs: evalOutputs(fl.outputs, scope(f, fl))}
}

// complete applies the result of the current step's call.
func (m *Machine) complete(call Call, r Result) {
	f, fl := m.top()
	s := fl.steps[f.Step]
	if r.Err != "" {
		m.fail(f, s, FailureCall, r.Err)
		return
	}
	sc := scope(f, fl)
	status := r.Status
	sc.StatusCode = &status
	sc.URL = r.URL
	sc.Method = call.Operation.Method
	sc.Request = request(call)
	sc.Response = &expr.Message{Header: r.Headers, Body: expr.DecodeBody(r.ContentType, r.Body)}
	for _, c := range s.criteria {
		if !c.Eval(sc) {
			m.fail(f, s, FailureCriteria, fmt.Sprintf("success criterion %q failed", c.condition))
			return
		}
	}
	f.Outputs[s.id] = evalOutputs(s.outputs, sc)
	f.Step++
}

func (m *Machine) fail(f *frame, s *step, kind FailureKind, msg string) {
	m.st.Outcome = &Outcome{Failure: &Failure{Workflow: f.Workflow, Step: s.id, Kind: kind, Message: msg}}
}

func scope(f *frame, fl *flow) *expr.Scope {
	return &expr.Scope{Inputs: f.Inputs, Steps: f.Outputs, Sources: fl.sources, Self: fl.self}
}

// evalOutputs evaluates outputs in order; each sees the earlier ones as $outputs.
func evalOutputs(outs []output, sc *expr.Scope) map[string]any {
	res := make(map[string]any, len(outs))
	sc.Outputs = res
	for _, o := range outs {
		res[o.name] = o.value.Eval(sc)
	}
	return res
}
