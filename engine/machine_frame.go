package engine

import (
	"fmt"
	"maps"
	"slices"
)

// returnKind says how a frame's outcome reaches the frame below it.
type returnKind string

const (
	returnNone         returnKind = ""             // root frame
	returnStep         returnKind = "step"         // settles the caller's active step
	returnDetour       returnKind = "detour"       // resumes the caller's retry
	returnDependency   returnKind = "dependency"   // lets the dependent proceed
	returnCompensation returnKind = "compensation" // a compensation run of the frame below
)

// frame is one running workflow.
type frame struct {
	Workflow      string                    `json:"workflow"`
	Inputs        map[string]any            `json:"inputs"`
	Return        returnKind                `json:"return,omitempty"`
	Replaced      []replaced                `json:"replaced,omitempty"`      // workflows this frame replaced by tail call: the latest run of each, in order
	Deps          int                       `json:"deps"`                    // dependencies handled so far
	Step          int                       `json:"step"`                    // index of the current step
	Attempt       int                       `json:"attempt"`                 // attempt of the current step activation
	Retries       map[string]int            `json:"retries,omitempty"`       // retries taken in this activation, by action name
	Detour        *detour                   `json:"detour,omitempty"`        // retry detour due or running
	Join          *activation               `json:"join,omitempty"`          // set while the current step re-runs blocking for a join: the activation to resume
	InFlight      []inflight                `json:"inFlight,omitempty"`      // receive steps started without blocking, in start order
	Outputs       map[string]map[string]any `json:"outputs"`                 // step outputs by step ID
	Compensations []Compensation            `json:"compensations,omitempty"` // noted, oldest first
	Failing       *Failure                  `json:"failing,omitempty"`       // set while compensating: the failure held
}

// replaced is a workflow that ended by tail call, recorded as completed when the chain succeeds.
type replaced struct {
	Workflow string         `json:"workflow"`
	Inputs   map[string]any `json:"inputs"`
	Steps    []string       `json:"steps,omitempty"` // IDs of the steps that succeeded, sorted
}

// detour is a retry's target: a step index, or a workflow when Workflow is set.
type detour struct {
	Step     int            `json:"step"`
	Workflow string         `json:"workflow,omitempty"`
	Inputs   map[string]any `json:"inputs,omitempty"` // workflow inputs, evaluated when the retry was taken
	Running  bool           `json:"running"`
}

// stepDetour reports whether a step detour is running.
func (f *frame) stepDetour() bool {
	return f.Detour != nil && f.Detour.Running && f.Detour.Workflow == ""
}

// active is the index of the step whose result is awaited.
func (f *frame) active() int {
	if f.stepDetour() {
		return f.Detour.Step
	}
	return f.Step
}

// moveTo starts a new activation of step i.
func (f *frame) moveTo(i int) {
	f.Step, f.Attempt, f.Retries, f.Detour, f.Join = i, 1, nil, nil, nil
}

// activation is a step activation, suspended while a step it joins re-runs.
type activation struct {
	Step    int            `json:"step"`
	Attempt int            `json:"attempt"`
	Retries map[string]int `json:"retries,omitempty"`
	Detour  *detour        `json:"detour,omitempty"`
	Join    *activation    `json:"join,omitempty"`
}

// next moves on from the current step: back to the activation suspended for
// its join, else to the following step.
func (f *frame) next() {
	if a := f.Join; a != nil {
		f.Step, f.Attempt, f.Retries, f.Detour, f.Join = a.Step, a.Attempt, a.Retries, a.Detour, a.Join
		return
	}
	f.moveTo(f.Step + 1)
}

func (m *Machine) push(id string, in map[string]any, ret returnKind) {
	m.st.Frames = append(m.st.Frames, frame{
		Workflow: id, Inputs: in, Return: ret, Attempt: 1, Outputs: map[string]map[string]any{},
	})
}

func (m *Machine) pop() frame {
	f := m.st.Frames[len(m.st.Frames)-1]
	m.st.Frames = m.st.Frames[:len(m.st.Frames)-1]
	return f
}

// enter pushes workflow id; invalid inputs fail the current workflow.
func (m *Machine) enter(f *frame, s *step, id string, inputs map[string]any, ret returnKind) {
	if in, ok := m.targetInputs(f, s, id, inputs); ok {
		m.push(id, in, ret)
	}
}

// tailCall replaces the top frame with workflow id.
func (m *Machine) tailCall(f *frame, s *step, id string, inputs map[string]any) {
	in, ok := m.targetInputs(f, s, id, inputs)
	if !ok {
		return
	}
	m.cancel(f)
	rep := slices.DeleteFunc(slices.Clone(f.Replaced), func(r replaced) bool { return r.Workflow == f.Workflow })
	rep = append(rep, replaced{Workflow: f.Workflow, Inputs: f.Inputs, Steps: succeeded(f)})
	*f = frame{
		Workflow:      id,
		Inputs:        in,
		Return:        f.Return,
		Replaced:      rep,
		Attempt:       1,
		Outputs:       map[string]map[string]any{},
		Compensations: f.Compensations,
	}
}

// targetInputs checks the inputs of an action's target workflow id. If they
// are invalid, the current workflow fails (input) and ok is false.
func (m *Machine) targetInputs(f *frame, s *step, id string, inputs map[string]any) (map[string]any, bool) {
	in, err := m.wf.checkInputs(id, inputs)
	if err != nil {
		m.fail(Failure{Workflow: f.Workflow, Step: s.id, Kind: FailureInput, Message: err.Error()})
		return nil, false
	}
	return in, true
}

// succeed ends the top frame's workflow successfully. Its in-flight steps are
// joined. Its noted compensations are dropped with it; what awaits it may note
// the workflow's own.
func (m *Machine) succeed() {
	f, fl := m.top()
	sc := m.scope(f, fl)
	outs := evalOutputs(fl.outputs, sc)
	offer := m.offer(fl, sc)
	for _, r := range f.Replaced {
		m.st.Completed[r.Workflow] = run{Inputs: r.Inputs, Outputs: outs, Steps: r.Steps}
	}
	m.st.Completed[f.Workflow] = run{Inputs: f.Inputs, Outputs: outs, Steps: succeeded(f)}
	done := m.pop()
	if len(m.st.Frames) == 0 {
		m.st.Outcome = &Outcome{Outputs: outs}
		return
	}
	p, pfl := m.top()
	switch done.Return {
	case returnStep:
		psc := m.scope(p, pfl)
		psc.Outputs = outs
		m.settle(stepResult{sc: psc, offer: offer})
	case returnDetour:
		p.Detour = nil
		if offer != nil {
			p.addCompensation(pfl.steps[p.Step], *offer)
		}
	case returnCompensation:
		p.Compensations = p.Compensations[:len(p.Compensations)-1]
	}
}

// fail ends the top frame's workflow with failure, cancelling its in-flight
// steps. Its noted compensations run first: the frame stays, failing, until
// compensate has gone through them.
func (m *Machine) fail(failure Failure) {
	f, _ := m.top()
	m.cancel(f)
	if len(f.Compensations) > 0 {
		f.Failing = &failure
		return
	}
	m.propagate(m.pop(), failure)
}

// propagate hands the failure of the popped frame done to what awaits it.
func (m *Machine) propagate(done frame, failure Failure) {
	if len(m.st.Frames) == 0 {
		m.st.Outcome = &Outcome{Failure: &failure, Compensations: m.st.Compensations}
		m.st.Compensations, m.st.Stopped = nil, false
		return
	}
	p, pfl := m.top()
	switch done.Return {
	case returnStep:
		m.settle(stepResult{fail: &stepFailure{FailureSubworkflow, failureText(failure)}, sc: m.scope(p, pfl)})
	case returnDetour:
		m.fail(
			Failure{
				Workflow: p.Workflow,
				Step:     pfl.steps[p.Step].id,
				Kind:     FailureDetour,
				Message:  "detour " + failureText(failure),
			},
		)
	case returnDependency:
		m.fail(Failure{Workflow: p.Workflow, Kind: FailureDependency, Message: "dependency " + failureText(failure)})
	case returnCompensation:
		m.compensationFailed(p, failure)
	}
}

// succeeded lists the IDs of the frame's steps that succeeded, sorted.
func succeeded(f *frame) []string {
	return slices.Sorted(maps.Keys(f.Outputs))
}

func failureText(f Failure) string {
	if f.Step == "" {
		return fmt.Sprintf("workflow %q failed (%s): %s", f.Workflow, f.Kind, f.Message)
	}
	return fmt.Sprintf("workflow %q step %q failed (%s): %s", f.Workflow, f.Step, f.Kind, f.Message)
}
