package engine

import (
	"fmt"

	"github.com/bckground/go-arazzo/internal/expr"
)

type stepFailure struct {
	kind    FailureKind
	message string
}

// stepResult is the result of one step attempt.
type stepResult struct {
	fail    *stepFailure
	sc      *expr.Scope
	headers map[string][]string // response headers; nil without a response
}

// settle applies a result to the top frame's active step: criteria, outputs, then actions.
// A step detour applies no actions; its failure fails the workflow.
func (m *Machine) settle(r stepResult) {
	f, fl := m.top()
	s := fl.steps[f.active()]
	if r.fail == nil {
		r.fail = failedCriterion(s, r.sc)
	}
	if r.fail == nil {
		f.Outputs[s.id] = stepOutputs(s, r.sc)
	}
	switch {
	case f.stepDetour():
		f.Detour = nil
		if r.fail != nil {
			m.fail(Failure{Workflow: f.Workflow, Step: fl.steps[f.Step].id, Kind: FailureDetour,
				Message: fmt.Sprintf("detour step %q failed (%s): %s", s.id, r.fail.kind, r.fail.message)})
		}
	case r.fail == nil:
		m.onSuccess(f, s, r.sc)
	default:
		m.onFailure(f, s, r)
	}
}

func failedCriterion(s *step, sc *expr.Scope) *stepFailure {
	for _, c := range s.criteria {
		if !c.Eval(sc) {
			return &stepFailure{FailureCriteria, fmt.Sprintf("success criterion %q failed", c.condition)}
		}
	}
	return nil
}

// stepOutputs evaluates a step's outputs. For workflow steps $outputs stays the sub-workflow's outputs.
func stepOutputs(s *step, sc *expr.Scope) map[string]any {
	if s.workflow == "" {
		return evalOutputs(s.outputs, sc)
	}
	res := make(map[string]any, len(s.outputs))
	for _, o := range s.outputs {
		res[o.name] = o.value.Eval(sc)
	}
	return res
}

func (m *Machine) onSuccess(f *frame, s *step, sc *expr.Scope) {
	var taken *action
	for i := range s.onSuccess {
		if matches(&s.onSuccess[i], sc) {
			taken = &s.onSuccess[i]
			break
		}
	}
	switch {
	case taken == nil:
		f.moveTo(f.Step + 1)
	case taken.kind == actionEnd:
		m.succeed()
	default:
		m.transfer(f, s, taken, sc)
	}
}

// onFailure takes the first matching failure action, skipping exhausted retries.
func (m *Machine) onFailure(f *frame, s *step, r stepResult) {
	var taken *action
	for i := range s.onFailure {
		a := &s.onFailure[i]
		if a.kind == actionRetry && f.Retries[a.name] >= a.retryLimit {
			continue
		}
		if matches(a, r.sc) {
			taken = a
			break
		}
	}
	switch {
	case taken == nil || taken.kind == actionEnd:
		m.fail(Failure{Workflow: f.Workflow, Step: s.id, Kind: r.fail.kind, Message: r.fail.message})
	case taken.kind == actionGoto:
		m.transfer(f, s, taken, r.sc)
	default:
		m.retry(f, taken, r.headers, r.sc)
	}
}

// retry schedules the next attempt: an optional Sleep, then an optional detour, then the step.
func (m *Machine) retry(f *frame, a *action, headers map[string][]string, sc *expr.Scope) {
	if f.Retries == nil {
		f.Retries = map[string]int{}
	}
	f.Retries[a.name]++
	f.Attempt++
	if a.step >= 0 || a.workflow != "" {
		f.Detour = &detour{Step: a.step, Workflow: a.workflow}
		if a.workflow != "" {
			f.Detour.Inputs = evalInputs(a.inputs, sc)
		}
	}
	if d := retryDelay(headers, a.retryAfter, m.wf.cfg.MaxRetryDelay); d > 0 {
		m.st.Pending = append(m.st.Pending, effect{Sleep: &Sleep{Seq: m.seq(), Duration: d}})
	}
}

// transfer performs a goto.
func (m *Machine) transfer(f *frame, s *step, a *action, sc *expr.Scope) {
	if a.workflow != "" {
		m.tailCall(f, s, a.workflow, evalInputs(a.inputs, sc))
		return
	}
	f.moveTo(a.step)
}

func matches(a *action, sc *expr.Scope) bool {
	for _, c := range a.criteria {
		if !c.Eval(sc) {
			return false
		}
	}
	return true
}
