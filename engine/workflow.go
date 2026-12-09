package engine

import (
	"maps"
	"time"

	"github.com/bckground/go-arazzo/internal/expr"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Workflow is a compiled workflow. Immutable and safe for concurrent use.
type Workflow struct {
	cfg   Config
	root  string
	flows map[string]*flow // by workflow ID
	reqs  []Requirement
}

// flow is one compiled Arazzo workflow.
type flow struct {
	id      string
	inputs  *jsonschema.Schema // nil: any inputs
	steps   []*step
	outputs []output
	sources map[string]map[string]any // $sourceDescriptions.<name>.<field>
	self    string
}

// step is one compiled operation step.
type step struct {
	id       string
	source   string
	op       Operation
	params   []param
	body     *body
	timeout  time.Duration
	security []SecurityRequirement
	criteria []criterion
	outputs  []output
}

type param struct {
	name, in string
	value    expr.Value
}

type body struct {
	contentType string
	payload     expr.Value
}

type criterion struct {
	condition string // for failure messages
	expr.Criterion
}

type output struct {
	name  string
	value expr.Value
}

// Requirements lists the source descriptions the workflow may call, sorted by Source.
func (w *Workflow) Requirements() []Requirement {
	out := make([]Requirement, len(w.reqs))
	for i, r := range w.reqs {
		r.Security = cloneSchemes(r.Security)
		out[i] = r
	}
	return out
}

// Start validates inputs and returns a machine positioned at its first effect.
func (w *Workflow) Start(inputs map[string]any) (*Machine, error) {
	fl := w.flows[w.root]
	in, err := fl.checkInputs(inputs)
	if err != nil {
		return nil, err
	}
	m := &Machine{wf: w, st: machineState{
		NextSeq: 1,
		Frames:  []frame{{Workflow: fl.id, Inputs: in, Outputs: map[string]map[string]any{}}},
	}}
	m.advance()
	return m, nil
}

// Bind pairs the workflow with clients. Every requirement needs a client.
func (w *Workflow) Bind(clients Clients) (*Executable, error) {
	var missing []Requirement
	for _, r := range w.Requirements() {
		if clients[r.Source] == nil {
			missing = append(missing, r)
		}
	}
	if len(missing) > 0 {
		return nil, &MissingClientsError{Missing: missing}
	}
	return &Executable{wf: w, clients: maps.Clone(clients)}, nil
}
