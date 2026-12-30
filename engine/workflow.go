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
	flows map[string]*flow // by qualified workflow ID, see unit.qualify
	reqs  []Requirement
	fp    string // fingerprint, see fingerprint
}

// flow is one compiled Arazzo workflow.
type flow struct {
	id      string             // qualified
	prefix  string             // qualifies the workflow IDs of its document: empty, or its import path and "/"
	inputs  *jsonschema.Schema // nil: any inputs
	deps    []string           // dependsOn, in order
	steps   []*step
	outputs []output
	sources map[string]map[string]any // $sourceDescriptions.<name>.<field>
	self    string

	compensation     *compensation // of the workflow once completed; nil: none
	keepCompensating bool          // onCompensationFailure: continue
}

// step is one compiled step: an operation step, or a workflow step when workflow is set.
type step struct {
	id           string
	doc          int       // position in the document
	deps         []stepDep // dependsOn, in list order
	refs         []int     // steps whose outputs its own definition reads, in document order
	joins        []int     // steps whose outputs it reads, inherited parameters and actions included, in document order
	workflow     string    // workflow steps: the target workflow, qualified
	inputs       []param   // workflow steps: input name and value
	onSuccess    []action
	onFailure    []action
	source       string   // qualified
	kind         CallKind // operation steps
	op           Operation
	params       []param
	body         *body
	timeout      time.Duration
	correlation  expr.Value // receive steps; nil: none
	security     []SecurityRequirement
	compensation *compensation // of the step once succeeded; nil: none
	criteria     []criterion
	outputs      []output
}

// stepDep is a dependsOn entry: a step of this workflow, or of workflow when set.
type stepDep struct {
	name     string // as written
	step     int    // index of a step of this workflow; -1 for another workflow's
	workflow string // qualified
	id       string // step ID
}

type param struct {
	name, in string
	value    expr.Value
}

// compensation is a compiled Compensation Object.
type compensation struct {
	workflow string  // the workflow to run, qualified
	inputs   []param // its inputs
}

type body struct {
	contentType  string
	payload      expr.Value
	replacements []replacement
}

type replacement struct {
	target string // for failure messages
	expr.Replacement
}

// actionKind is end, goto or retry.
type actionKind string

const (
	actionEnd   actionKind = "end"
	actionGoto  actionKind = "goto"
	actionRetry actionKind = "retry"
)

// action is a success or failure action. step is the target step index, or -1.
type action struct {
	name       string
	kind       actionKind
	step       int
	workflow   string  // qualified
	inputs     []param // workflow target inputs
	retryAfter time.Duration
	retryLimit int
	criteria   []criterion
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
	in, err := w.checkInputs(w.root, inputs)
	if err != nil {
		return nil, err
	}
	m := &Machine{wf: w, st: machineState{NextSeq: 1, Completed: map[string]run{}}}
	m.push(w.root, in, returnNone)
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
