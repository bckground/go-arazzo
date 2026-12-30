package engine

import (
	"fmt"
	"slices"

	"github.com/bckground/go-arazzo/internal/expr"
)

// inflight is a receive step started without blocking: pending until its
// result is delivered, then settled until joined.
type inflight struct {
	Step    int      `json:"step"`
	Seq     int      `json:"seq"`
	Attempt int      `json:"attempt"`
	Settled *settled `json:"settled,omitempty"`
}

// settled is a delivered receive's result, kept for its join.
type settled struct {
	Failure *stepFailure   `json:"failure,omitempty"`
	Outputs map[string]any `json:"outputs"`           // on success
	Message *delivered     `json:"message,omitempty"` // nil without a message
}

// delivered is a delivered AsyncAPI message: $message.
type delivered struct {
	Header  map[string][]string `json:"header"`
	Payload any                 `json:"payload"`
}

func (msg *delivered) scope() *expr.Message {
	if msg == nil {
		return nil
	}
	return &expr.Message{Header: msg.Header, Body: msg.Payload}
}

// inFlight finds the unsettled in-flight step awaiting seq: its frame and index.
func (m *Machine) inFlight(seq int) (*frame, int) {
	for i := range m.st.Frames {
		f := &m.st.Frames[i]
		for k, inf := range f.InFlight {
			if inf.Settled == nil && inf.Seq == seq {
				return f, k
			}
		}
	}
	return nil, -1
}

// settleInFlight records the result of in-flight step k of f: its criteria and
// outputs, evaluated against f as it is now. Its actions wait for the join.
func (m *Machine) settleInFlight(f *frame, k int, r Result) {
	fl := m.wf.flows[f.Workflow]
	s := fl.steps[f.InFlight[k].Step]
	st := &settled{}
	if r.Err != "" {
		st.Failure = &stepFailure{FailureCall, r.Err}
	} else {
		st.Message = &delivered{Header: r.Headers, Payload: expr.DecodeBody(r.ContentType, r.Body)}
		sc := m.scope(f, fl)
		sc.Message = st.Message.scope()
		if st.Failure = failedCriterion(s, sc); st.Failure == nil {
			st.Outputs = evalOutputs(s.outputs, sc)
		}
	}
	f.InFlight[k].Settled = st
}

// blocked reports whether the top frame awaits a pending effect: one that is
// not an in-flight step's.
func (m *Machine) blocked() bool {
	for _, e := range m.st.Pending {
		if e.Sleep != nil {
			return true
		}
		if f, _ := m.inFlight(e.Call.Seq); f == nil {
			return true
		}
	}
	return false
}

// inFlightStep is the index in f.InFlight of step i, or -1.
func (f *frame) inFlightStep(i int) int {
	return slices.IndexFunc(f.InFlight, func(inf inflight) bool { return inf.Step == i })
}

// firstInFlight is the index in f.InFlight of the in-flight step first in document order, or -1.
func (f *frame) firstInFlight(fl *flow) int {
	k := -1
	for j, inf := range f.InFlight {
		if k < 0 || fl.steps[inf.Step].doc < fl.steps[f.InFlight[k].Step].doc {
			k = j
		}
	}
	return k
}

// prepare readies step i to start: it checks its dependsOn prerequisites in
// list order, then joins the in-flight steps it waits for: dependencies, steps
// whose outputs it reads, itself. One join per call. ready: i may start. wait:
// the next join awaits a delivery. fail: a dependency neither completed nor in
// flight fails the step (dependency).
func (m *Machine) prepare(f *frame, fl *flow, i int) (ready, wait bool, fail *stepFailure) {
	s := fl.steps[i]
	for _, d := range s.deps {
		if d.workflow == "" {
			if k := f.inFlightStep(d.step); k >= 0 {
				return false, m.joinOrWait(f, fl, k), nil
			}
			if _, ok := f.Outputs[d.id]; ok {
				continue
			}
		} else if r, ok := m.st.Completed[d.workflow]; ok && slices.Contains(r.Steps, d.id) {
			continue
		}
		return false, false, &stepFailure{FailureDependency, fmt.Sprintf("dependency %s has not completed", d.name)}
	}
	for _, j := range append(slices.Clone(s.joins), i) {
		if k := f.inFlightStep(j); k >= 0 {
			return false, m.joinOrWait(f, fl, k), nil
		}
	}
	return true, false, nil
}

// adopt ends a detour whose target was already in flight with that run's
// settled result. Its actions are not applied.
func (m *Machine) adopt(f *frame, fl *flow, k int) {
	inf := f.InFlight[k]
	f.InFlight = slices.Delete(f.InFlight, k, k+1)
	s := fl.steps[inf.Step]
	if inf.Settled.Failure == nil {
		f.Outputs[s.id] = inf.Settled.Outputs
		sc := m.scope(f, fl)
		sc.Message, sc.Outputs = inf.Settled.Message.scope(), inf.Settled.Outputs
		m.note(f, s, sc, nil)
	}
	m.endDetour(f, fl, s, inf.Settled.Failure)
}

// joinOrWait joins in-flight step k of f if it has settled; else it reports
// that the machine must wait.
func (m *Machine) joinOrWait(f *frame, fl *flow, k int) bool {
	if f.InFlight[k].Settled == nil {
		return true
	}
	m.join(f, fl, k)
	return false
}

// join applies the settled result of in-flight step k at the current point, as
// if the step had just completed here. Taking no action continues with the
// joining step; a failure retry re-runs the step blocking, then resumes the
// suspended activation.
func (m *Machine) join(f *frame, fl *flow, k int) {
	inf := f.InFlight[k]
	f.InFlight = slices.Delete(f.InFlight, k, k+1)
	s, st := fl.steps[inf.Step], inf.Settled
	sc := m.scope(f, fl)
	sc.Message = st.Message.scope()
	if st.Failure == nil {
		f.Outputs[s.id] = st.Outputs
		sc.Outputs = st.Outputs
		m.note(f, s, sc, nil)
		switch taken := successAction(s, sc); {
		case taken == nil:
		case taken.kind == actionEnd:
			f.moveTo(len(fl.steps))
		default:
			m.transfer(f, s, taken, sc)
		}
		return
	}
	switch taken := failureAction(s, nil, sc); {
	case taken == nil || taken.kind == actionEnd:
		m.fail(Failure{Workflow: f.Workflow, Step: s.id, Kind: st.Failure.Kind, Message: st.Failure.Message})
	case taken.kind == actionGoto:
		m.transfer(f, s, taken, sc)
	default:
		suspended := &activation{Step: f.Step, Attempt: f.Attempt, Retries: f.Retries, Detour: f.Detour, Join: f.Join}
		f.moveTo(inf.Step)
		f.Attempt, f.Join = inf.Attempt, suspended
		m.retry(f, taken, nil, sc)
	}
}

// cancel drops the pending effects of f's in-flight steps.
func (m *Machine) cancel(f *frame) {
	for _, inf := range f.InFlight {
		if inf.Settled == nil {
			m.st.Pending = slices.DeleteFunc(
				m.st.Pending,
				func(e effect) bool { return e.Call != nil && e.Call.Seq == inf.Seq },
			)
		}
	}
	f.InFlight = nil
}
