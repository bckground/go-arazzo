package engine

import (
	"slices"

	"github.com/bckground/go-arazzo/internal/expr"
)

// compensating reports whether a compensation run is under way. Nothing is
// noted in one.
func (m *Machine) compensating() bool {
	return slices.ContainsFunc(m.st.Frames, func(f frame) bool { return f.Return == returnCompensation })
}

// doomed reports whether a compensation has failed and the top frame is
// outside a compensation run: the run cannot succeed, so failure actions no
// longer apply. Compensations are reported only once one has failed, so a
// non-empty report means one has.
func (m *Machine) doomed() bool {
	return len(m.st.Compensations) > 0 && !m.compensating()
}

// offer is the compensation the completing workflow fl declares for itself,
// its parameters evaluated in sc; nil if none, or in a compensation run.
func (m *Machine) offer(fl *flow, sc *expr.Scope) *Compensation {
	if fl.compensation == nil || m.compensating() {
		return nil
	}
	return &Compensation{Target: fl.compensation.workflow, Inputs: evalInputs(fl.compensation.inputs, sc)}
}

// note appends to f's list the compensation of its step s, whose success was
// just recorded: the step's own, its parameters evaluated in sc; else offer,
// that of the workflow it ran.
func (m *Machine) note(f *frame, s *step, sc *expr.Scope, offer *Compensation) {
	if m.compensating() {
		return
	}
	c := offer
	if s.compensation != nil {
		c = &Compensation{Target: s.compensation.workflow, Inputs: evalInputs(s.compensation.inputs, sc)}
	}
	if c != nil {
		f.addCompensation(s, *c)
	}
}

// addCompensation appends c to f's list as the compensation of its step s.
func (f *frame) addCompensation(s *step, c Compensation) {
	c.Workflow, c.Step = f.Workflow, s.id
	f.Compensations = append(f.Compensations, c)
}

// compensate moves the failing top frame f on: it starts its newest
// compensation, which stays listed while it runs; with none left, f's failure
// proceeds.
func (m *Machine) compensate(f *frame) {
	if m.st.Stopped {
		m.skip(f)
	}
	if len(f.Compensations) == 0 {
		failure := *f.Failing
		m.propagate(m.pop(), failure)
		return
	}
	c := f.Compensations[len(f.Compensations)-1]
	in, err := m.wf.checkInputs(c.Target, c.Inputs)
	if err != nil {
		m.compensationFailed(f, Failure{Workflow: c.Target, Kind: FailureInput, Message: err.Error()})
		return
	}
	m.push(c.Target, in, returnCompensation)
}

// compensationFailed reports the newest compensation of the failing frame f as
// failed. Unless f's workflow continues on a compensation failure, no further
// compensation runs.
func (m *Machine) compensationFailed(f *frame, failure Failure) {
	c := f.Compensations[len(f.Compensations)-1]
	f.Compensations = f.Compensations[:len(f.Compensations)-1]
	c.Failure = &failure
	m.st.Compensations = append(m.st.Compensations, c)
	if !m.wf.flows[f.Workflow].keepCompensating {
		m.st.Stopped = true
	}
}

// skip reports f's compensations as not run, newest first.
func (m *Machine) skip(f *frame) {
	for _, c := range slices.Backward(f.Compensations) {
		m.st.Compensations = append(m.st.Compensations, c)
	}
	f.Compensations = nil
}

// cloneCompensations deep-copies cs; nil stays nil.
func cloneCompensations(cs []Compensation) []Compensation {
	if cs == nil {
		return nil
	}
	out := make([]Compensation, len(cs))
	for i, c := range cs {
		if c.Inputs != nil {
			c.Inputs = cloneValue(c.Inputs).(map[string]any)
		}
		if c.Failure != nil {
			f := *c.Failure
			c.Failure = &f
		}
		out[i] = c
	}
	return out
}
