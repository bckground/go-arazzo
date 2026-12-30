package engine

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/bckground/go-arazzo/internal/expr"
)

// Machine executes one workflow run as a deterministic state machine. Not safe for concurrent use.
type Machine struct {
	wf *Workflow
	st machineState
}

// machineState is all a machine knows: plain, JSON-serializable data.
type machineState struct {
	NextSeq       int            `json:"nextSeq"`
	Frames        []frame        `json:"frames"`
	Pending       []effect       `json:"pending"`
	Completed     map[string]run `json:"completed"` // most recent successful run per qualified workflow ID
	Outcome       *Outcome       `json:"outcome,omitempty"`
	Compensations []Compensation `json:"compensations,omitempty"` // noted compensations that failed or did not run, newest first
	Stopped       bool           `json:"stopped,omitempty"`       // no further compensation runs
}

// effect is one pending effect: exactly one field is set.
type effect struct {
	Call  *Call  `json:"call,omitempty"`
	Sleep *Sleep `json:"sleep,omitempty"`
}

// run is a completed workflow run, read by $workflows.
type run struct {
	Inputs  map[string]any `json:"inputs"`
	Outputs map[string]any `json:"outputs"`
	Steps   []string       `json:"steps,omitempty"` // IDs of the steps that succeeded, sorted
}

// Pending returns the unanswered effects, by Seq. The caller owns the result.
func (m *Machine) Pending() []Effect {
	out := make([]Effect, len(m.st.Pending))
	for i, e := range m.st.Pending {
		if e.Call != nil {
			out[i] = cloneCall(*e.Call)
		} else {
			out[i] = *e.Sleep
		}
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
	o.Compensations = cloneCompensations(o.Compensations)
	return o, true
}

// Deliver answers the pending Call seq and advances as far as possible.
func (m *Machine) Deliver(seq int, r Result) error {
	i := slices.IndexFunc(m.st.Pending, func(e effect) bool { return e.Call != nil && e.Call.Seq == seq })
	if i < 0 {
		return fmt.Errorf("%w: %d", ErrStaleEffect, seq)
	}
	call := *m.st.Pending[i].Call
	m.st.Pending = slices.Delete(m.st.Pending, i, i+1)
	if f, k := m.inFlight(seq); f != nil {
		m.settleInFlight(f, k, validResult(r))
	} else {
		m.complete(call, validResult(r))
	}
	m.advance()
	return nil
}

// Wake answers the pending Sleep seq and advances as far as possible.
func (m *Machine) Wake(seq int) error {
	i := slices.IndexFunc(m.st.Pending, func(e effect) bool { return e.Sleep != nil && e.Sleep.Seq == seq })
	if i < 0 {
		return fmt.Errorf("%w: %d", ErrStaleEffect, seq)
	}
	m.st.Pending = slices.Delete(m.st.Pending, i, i+1)
	m.advance()
	return nil
}

func (m *Machine) top() (*frame, *flow) {
	f := &m.st.Frames[len(m.st.Frames)-1]
	return f, m.wf.flows[f.Workflow]
}

func (m *Machine) seq() int {
	s := m.st.NextSeq
	m.st.NextSeq++
	return s
}

// maxTransitions bounds the transitions between two effects. Beyond it the
// workflow loops without effects, so the run fails.
const maxTransitions = 10000

// advance runs the top frame until it awaits an effect or the machine
// finishes: dependencies first, then a due detour, then the current step, or
// at the workflow's end its in-flight steps, in document order. Every step
// start is prepared first. A detour to an in-flight step adopts that run. A
// failing frame runs its noted compensations first. It counts the transitions
// since the last effect emitted.
func (m *Machine) advance() {
	for n := 0; m.st.Outcome == nil && !m.blocked(); n++ {
		f, fl := m.top()
		if n == maxTransitions {
			if !m.abort(f, fl) {
				return
			}
			n = 0
			continue
		}
		seq := m.st.NextSeq
		switch {
		case f.Failing != nil:
			m.compensate(f)
		case f.Deps < len(fl.deps):
			dep := fl.deps[f.Deps]
			f.Deps++
			if _, done := m.st.Completed[dep]; !done {
				m.push(dep, f.Inputs, returnDependency)
			}
		case f.Detour != nil && !f.Detour.Running && f.Detour.Workflow != "":
			f.Detour.Running = true
			m.enter(f, fl.steps[f.Step], f.Detour.Workflow, f.Detour.Inputs, returnDetour)
		case f.Detour != nil && !f.Detour.Running:
			i := f.Detour.Step
			if k := f.inFlightStep(i); k >= 0 {
				if f.InFlight[k].Settled == nil {
					return
				}
				m.adopt(f, fl, k)
				break
			}
			ready, wait, fail := m.prepare(f, fl, i)
			switch {
			case wait:
				return
			case fail != nil:
				f.Detour.Running = true
				m.settle(stepResult{fail: fail, sc: m.scope(f, fl)})
			case ready:
				f.Detour.Running = true
				m.begin(f, fl, fl.steps[i], 1, true)
			}
		case f.Step >= len(fl.steps):
			k := f.firstInFlight(fl)
			if k < 0 {
				m.succeed()
			} else if m.joinOrWait(f, fl, k) {
				return
			}
		default:
			ready, wait, fail := m.prepare(f, fl, f.Step)
			switch {
			case wait:
				return
			case fail != nil:
				m.settle(stepResult{fail: fail, sc: m.scope(f, fl)})
			case ready:
				m.begin(f, fl, fl.steps[f.Step], f.Attempt, f.Join != nil)
			}
		}
		if m.st.NextSeq != seq {
			n = 0
		}
	}
}

// abort ends a loop that emits no effect, consulting no failure actions.
// Outside a compensation run the whole run fails, and every noted compensation
// is reported as not run. In one, that compensation fails and no further
// compensation runs; abort then reports true: the run goes on failing.
func (m *Machine) abort(f *frame, fl *flow) bool {
	failure := Failure{
		Workflow: f.Workflow, Kind: FailureLoop,
		Message: fmt.Sprintf("%d transitions without an effect", maxTransitions),
	}
	if i := f.active(); f.Deps == len(fl.deps) && i < len(fl.steps) {
		failure.Step = fl.steps[i].id
	}
	k := slices.IndexFunc(m.st.Frames, func(fr frame) bool { return fr.Return == returnCompensation })
	if k < 0 {
		for i := len(m.st.Frames) - 1; i >= 0; i-- {
			m.skip(&m.st.Frames[i])
		}
		m.st.Outcome = &Outcome{Failure: &failure, Compensations: m.st.Compensations}
		m.st.Frames, m.st.Pending, m.st.Compensations, m.st.Stopped = nil, nil, nil, false
		return false
	}
	for i := len(m.st.Frames) - 1; i >= k; i-- {
		m.cancel(&m.st.Frames[i])
	}
	m.st.Frames = m.st.Frames[:k]
	p, _ := m.top()
	m.compensationFailed(p, failure)
	m.st.Stopped = true
	return true
}

// begin starts an attempt of step s: emits its call, or enters its workflow.
// Unless blocking (a detour, or a re-run for a join), a receive step is left
// in flight and the next step follows.
func (m *Machine) begin(f *frame, fl *flow, s *step, attempt int, blocking bool) {
	sc := m.scope(f, fl)
	if s.workflow == "" {
		call, err := m.call(sc, fl, s, attempt)
		if err != nil {
			m.settle(stepResult{fail: err, sc: sc})
			return
		}
		m.st.Pending = append(m.st.Pending, effect{Call: &call})
		if s.kind == KindReceive && !blocking {
			f.InFlight = append(f.InFlight, inflight{Step: f.Step, Seq: call.Seq, Attempt: attempt})
			f.next()
		}
		return
	}
	in, err := m.wf.checkInputs(s.workflow, evalInputs(s.inputs, sc))
	if err != nil {
		m.settle(stepResult{fail: &stepFailure{FailureInput, err.Error()}, sc: sc})
		return
	}
	m.push(s.workflow, in, returnStep)
}

// complete settles the active step with the result of its call.
func (m *Machine) complete(call Call, r Result) {
	f, fl := m.top()
	sc := m.scope(f, fl)
	if r.Err != "" {
		m.settle(stepResult{fail: &stepFailure{FailureCall, r.Err}, sc: sc})
		return
	}
	sc.Request = request(call)
	switch call.Kind {
	case KindHTTP:
		status := r.Status
		sc.StatusCode = &status
		sc.URL = r.URL
		sc.Method = call.Operation.Method
		sc.Response = &expr.Message{Header: r.Headers, Body: expr.DecodeBody(r.ContentType, r.Body)}
		m.settle(stepResult{sc: sc, headers: r.Headers})
	case KindReceive:
		sc.Message = &expr.Message{Header: r.Headers, Body: expr.DecodeBody(r.ContentType, r.Body)}
		m.settle(stepResult{sc: sc})
	default:
		m.settle(stepResult{sc: sc})
	}
}

// validResult replaces invalid UTF-8 in the strings of r that can reach
// machine state, as encoding/json would, so snapshots preserve state.
func validResult(r Result) Result {
	if r.Headers != nil {
		h := make(map[string][]string, len(r.Headers))
		for _, name := range slices.Sorted(maps.Keys(r.Headers)) {
			k := strings.ToValidUTF8(name, "\uFFFD")
			for _, v := range r.Headers[name] {
				h[k] = append(h[k], strings.ToValidUTF8(v, "\uFFFD"))
			}
		}
		r.Headers = h
	}
	r.URL = strings.ToValidUTF8(r.URL, "\uFFFD")
	r.Err = strings.ToValidUTF8(r.Err, "\uFFFD")
	return r
}

// scope is the expression scope of frame f. $workflows reads the workflows
// of fl's document, by unqualified ID.
func (m *Machine) scope(f *frame, fl *flow) *expr.Scope {
	wfs := map[string]expr.WorkflowIO{}
	for id, r := range m.st.Completed {
		if m.wf.flows[id].prefix == fl.prefix {
			wfs[strings.TrimPrefix(id, fl.prefix)] = expr.WorkflowIO{Inputs: r.Inputs, Outputs: r.Outputs}
		}
	}
	return &expr.Scope{Inputs: f.Inputs, Steps: f.Outputs, Workflows: wfs, Sources: fl.sources, Self: fl.self}
}

// evalInputs evaluates workflow inputs, omitting null values.
func evalInputs(ps []param, sc *expr.Scope) map[string]any {
	inputs := map[string]any{}
	for _, p := range ps {
		if v := p.value.Eval(sc); v != nil {
			inputs[p.name] = v
		}
	}
	return inputs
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
