package engine

import (
	"bytes"
	"encoding/json"
	"time"
)

// Effect is an action the machine asks its driver to perform. Sealed: Call and Sleep.
type Effect interface {
	Sequence() int
	effect()
}

// CallKind is the transport of a Call.
type CallKind string

// Call kinds.
const (
	KindHTTP    CallKind = "http"
	KindSend    CallKind = "send"
	KindReceive CallKind = "receive"
)

// Call asks the driver to perform one operation.
type Call struct {
	Seq int `json:"seq"`
	// Workflow is the workflow ID, prefixed in an imported document by its
	// import path: billing/tax/compute is workflow compute of the document
	// imported as tax by the document imported as billing.
	Workflow string `json:"workflow"`
	Step     string `json:"step"`
	Attempt  int    `json:"attempt"`
	// Source is the client key: the source description name, prefixed like
	// Workflow in an imported document (billing/ledger).
	Source        string                `json:"source"`
	Kind          CallKind              `json:"kind"`
	Operation     Operation             `json:"operation"`
	Parameters    []Parameter           `json:"parameters"`
	Body          *Body                 `json:"body"`
	CorrelationID any                   `json:"correlationId"`
	Timeout       time.Duration         `json:"timeout"`
	Security      []SecurityRequirement `json:"security"`
}

// Operation identifies what a Call invokes.
type Operation struct {
	ID      string `json:"id"`
	Method  string `json:"method"`
	Path    string `json:"path"`
	Channel string `json:"channel"`
}

// Parameter is one resolved operation parameter.
type Parameter struct {
	Name  string `json:"name"`
	In    string `json:"in"`
	Value any    `json:"value"`
}

// Body is a resolved request payload.
type Body struct {
	ContentType string `json:"contentType"`
	Payload     any    `json:"payload"`
}

// SecurityRequirement is a set of schemes that must all be satisfied.
type SecurityRequirement []SecurityScheme

// SecurityScheme describes one security scheme.
type SecurityScheme struct {
	Key          string   `json:"key"`
	Type         string   `json:"type"`
	In           string   `json:"in"`
	Name         string   `json:"name"`
	Scheme       string   `json:"scheme"`
	BearerFormat string   `json:"bearerFormat"`
	Scopes       []string `json:"scopes"`
}

// Sleep asks the driver to wait.
type Sleep struct {
	Seq      int           `json:"seq"`
	Duration time.Duration `json:"duration"`
}

// Sequence returns the effect's sequence number.
func (c Call) Sequence() int { return c.Seq }

// Sequence returns the effect's sequence number.
func (s Sleep) Sequence() int { return s.Seq }

func (Call) effect()  {}
func (Sleep) effect() {}

// Outcome is the final result of a workflow run.
type Outcome struct {
	Outputs map[string]any `json:"outputs"`
	Failure *Failure       `json:"failure"`
	// Compensations lists, newest first, the noted compensations that failed
	// or did not run. Empty unless Failure is set.
	Compensations []Compensation `json:"compensations,omitempty"`
}

// Compensation is a noted compensation: the workflow Target, run with Inputs,
// compensates Step of Workflow.
type Compensation struct {
	Workflow string         `json:"workflow"` // the workflow whose step it compensates, as in Call.Workflow
	Step     string         `json:"step"`
	Target   string         `json:"target"` // the compensation workflow, as in Call.Workflow
	Inputs   map[string]any `json:"inputs"`
	Failure  *Failure       `json:"failure"` // why it failed; nil: it did not run
}

// FailureKind classifies a Failure: criteria, call, dependency, input, subworkflow, detour or loop.
type FailureKind string

// Failure kinds.
const (
	FailureCriteria    FailureKind = "criteria"
	FailureCall        FailureKind = "call"
	FailureDependency  FailureKind = "dependency"
	FailureInput       FailureKind = "input"
	FailureSubworkflow FailureKind = "subworkflow"
	FailureDetour      FailureKind = "detour"
	FailureLoop        FailureKind = "loop" // too many transitions without an effect
)

// Failure describes why a workflow failed.
type Failure struct {
	Workflow string      `json:"workflow"` // as in Call.Workflow
	Step     string      `json:"step"`
	Kind     FailureKind `json:"kind"`
	Message  string      `json:"message"`
}

// Result is the driver's answer to a Call.
type Result struct {
	Status      int                 `json:"status"`
	Headers     map[string][]string `json:"headers"`
	Body        []byte              `json:"body"`
	ContentType string              `json:"contentType"`
	URL         string              `json:"url"`
	Err         string              `json:"err"`
}

// UnmarshalJSON decodes numbers as json.Number.
func (c *Call) UnmarshalJSON(data []byte) error {
	type plain Call
	return decodeNumbers(data, (*plain)(c))
}

// UnmarshalJSON decodes numbers as json.Number.
func (o *Outcome) UnmarshalJSON(data []byte) error {
	type plain Outcome
	return decodeNumbers(data, (*plain)(o))
}

func decodeNumbers(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return dec.Decode(v)
}
