package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/bckground/go-arazzo/engine"
)

func TestDependsOn(t *testing.T) {
	t.Parallel()
	inputs := map[string]any{"user": "ada", "tenant": "acme"}
	tests := []struct {
		name     string
		workflow string
		inputs   map[string]any
		results  []engine.Result
		trace    []string
		outputs  map[string]any
		failure  *engine.Failure
	}{
		{
			name:     "in list order, once each",
			workflow: "main",
			inputs:   inputs,
			results:  []engine.Result{jsonResult(200, `"tok"`), jsonResult(200, `{}`), jsonResult(200, `{}`)},
			trace:    []string{"setup/s#1", "prepare/p#1", "main/m#1"},
			outputs:  map[string]any{"token": "tok"},
		},
		{
			name:     "failure fails the dependent",
			workflow: "main",
			inputs:   inputs,
			results:  []engine.Result{jsonResult(500, `{}`)},
			trace:    []string{"setup/s#1"},
			failure:  &engine.Failure{Workflow: "main", Kind: engine.FailureDependency, Message: "setup"},
		},
		{
			name:     "entered as a sub-workflow",
			workflow: "outer",
			inputs:   inputs,
			results:  []engine.Result{jsonResult(200, `"tok"`), jsonResult(200, `{}`), jsonResult(200, `{}`)},
			trace:    []string{"setup/s#1", "prepare/p#1", "main/m#1"},
			outputs:  map[string]any{"token": "tok"},
		},
		{
			name:     "failure under a sub-workflow fails the calling step",
			workflow: "outer",
			inputs:   inputs,
			results:  []engine.Result{jsonResult(500, `{}`)},
			trace:    []string{"setup/s#1"},
			failure: &engine.Failure{
				Workflow: "outer",
				Step:     "callMain",
				Kind:     engine.FailureSubworkflow,
				Message:  "setup",
			},
		},
		{
			name:     "sub-workflow inputs checked against dependencies",
			workflow: "outer",
			inputs:   map[string]any{"user": "ada"},
			failure: &engine.Failure{
				Workflow: "outer",
				Step:     "callMain",
				Kind:     engine.FailureInput,
				Message:  "tenant",
			},
		},
	}
	doc := loadDoc(t, "depends.arazzo.yaml")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			effects, out := driveEffects(t, start(t, compile(t, doc, tt.workflow), tt.inputs), tt.results...)
			if got := trace(effects); !slices.Equal(got, tt.trace) {
				t.Errorf("effects = %v, want %v", got, tt.trace)
			}
			checkOutcome(t, out, tt.outputs, tt.failure)
			if tt.failure == nil {
				last := effects[len(effects)-1].(engine.Call)
				want := []engine.Parameter{
					{Name: "username", In: "query", Value: "tok"},
					{Name: "password", In: "query", Value: "ada"},
				}
				if !reflect.DeepEqual(last.Parameters, want) {
					t.Errorf("main parameters = %+v, want %+v", last.Parameters, want)
				}
			}
		})
	}
}

func TestDependsOnStartInputs(t *testing.T) {
	t.Parallel()
	w := compile(t, loadDoc(t, "depends.arazzo.yaml"), "main")
	_, err := w.Start(map[string]any{"user": "ada"})
	var ie *engine.InputError
	if !errors.As(err, &ie) || ie.Workflow != "setup" || !strings.Contains(ie.Message, "tenant") {
		t.Errorf("Start = %v, want InputError from setup about tenant", err)
	}
}

func TestWorkflowsExpression(t *testing.T) {
	t.Parallel()
	w := compile(t, loadDoc(t, "workflows.arazzo.yaml"), "twice")
	effects, out := driveEffects(
		t,
		start(t, w, nil),
		jsonResult(200, `{}`),
		jsonResult(200, `{}`),
		jsonResult(200, `{}`),
	)
	check := effects[1].(engine.Call)
	if want := []engine.Parameter{
		{Name: "username", In: "query", Value: "one"},
	}; !reflect.DeepEqual(
		check.Parameters,
		want,
	) {
		t.Errorf("check parameters = %+v, want %+v", check.Parameters, want)
	}
	checkOutcome(t, out, map[string]any{"v": "two", "in": "two", "unknown": nil}, nil)
}

func TestTailCallRecordsReplacedWorkflows(t *testing.T) {
	t.Parallel()
	w := compile(t, loadDoc(t, "workflows.arazzo.yaml"), "tail")
	effects, out := driveEffects(
		t,
		start(t, w, nil),
		jsonResult(200, `"c"`),
		jsonResult(200, `"e"`),
		jsonResult(200, `{}`),
	)
	if got, want := trace(effects), []string{"chain/c#1", "echo/e#1", "needsChain/n#1"}; !slices.Equal(got, want) {
		t.Errorf("effects = %v, want %v", got, want)
	}
	checkOutcome(t, out, map[string]any{"body": "e", "chainBody": "e", "chainIn": json.Number("1"), "echoIn": nil}, nil)
}

// TestTailCallLoopKeepsLatestReplaced: a goto loop keeps one replaced entry
// per workflow, the latest, so state stays bounded.
func TestTailCallLoopKeepsLatestReplaced(t *testing.T) {
	t.Parallel()
	doc := inlineDoc(t, head11+`workflows:
  - workflowId: w
    inputs: {type: object, properties: {n: {type: string}}}
    steps:
      - stepId: a
        operationId: loginUser
        onSuccess:
          - name: poll
            type: goto
            workflowId: v
            parameters: [{name: n, value: $response.body#/n}]
            criteria: [{condition: $statusCode == 202}]
  - workflowId: v
    inputs: {type: object, properties: {n: {type: string}}}
    steps:
      - stepId: b
        operationId: loginUser
        onSuccess:
          - {name: back, type: goto, workflowId: w, parameters: [{name: n, value: $response.body#/n}]}
`)
	m := start(t, compile(t, doc, "w"), nil)
	for i, status := range []int{202, 200, 202, 200} {
		if err := m.Deliver(i+1, jsonResult(status, fmt.Sprintf(`{"n": "%d"}`, i+1))); err != nil {
			t.Fatal(err)
		}
	}
	var s struct {
		Frames []struct {
			Workflow string `json:"workflow"`
			Replaced []struct {
				Workflow string         `json:"workflow"`
				Inputs   map[string]any `json:"inputs"`
			} `json:"replaced"`
		} `json:"frames"`
	}
	if err := json.Unmarshal(snapshot(t, m), &s); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range s.Frames[0].Replaced {
		got = append(got, fmt.Sprintf("%s(%v)", r.Workflow, r.Inputs["n"]))
	}
	if want := []string{"w(2)", "v(3)"}; s.Frames[0].Workflow != "w" || !slices.Equal(got, want) {
		t.Errorf("frame %s replaced %v, want w replaced %v", s.Frames[0].Workflow, got, want)
	}
}

func TestDependenciesOfEnteredTargets(t *testing.T) {
	t.Parallel()
	doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        successCriteria:
          - condition: $statusCode == 200
        onSuccess:
          - {name: jump, type: goto, workflowId: t, criteria: [{condition: $response.body#/jump == true}]}
        onFailure:
          - {name: again, type: retry, workflowId: t}
  - workflowId: t
    dependsOn: [d]
    steps:
      - {stepId: y, operationId: loginUser}
  - workflowId: d
    steps:
      - {stepId: x, operationId: loginUser}
`)
	w := compile(t, doc, "w")
	tests := []struct {
		name    string
		results []engine.Result
		trace   []string
	}{
		{
			"goto target",
			[]engine.Result{jsonResult(200, `{"jump": true}`), jsonResult(200, `{}`), jsonResult(200, `{}`)},
			[]string{"w/a#1", "d/x#1", "t/y#1"},
		},
		{
			"detour target",
			[]engine.Result{jsonResult(500, `{}`), jsonResult(200, `{}`), jsonResult(200, `{}`), jsonResult(200, `{}`)},
			[]string{"w/a#1", "d/x#1", "t/y#1", "w/a#2"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			effects, out := driveEffects(t, start(t, w, nil), tt.results...)
			if got := trace(effects); !slices.Equal(got, tt.trace) {
				t.Errorf("effects = %v, want %v", got, tt.trace)
			}
			if out.Failure != nil {
				t.Errorf("failure = %+v", out.Failure)
			}
		})
	}
}

func TestTailCallChainRecordsEveryHop(t *testing.T) {
	t.Parallel()
	doc := inlineDoc(t, head10+`workflows:
  - workflowId: parent
    steps:
      - stepId: run
        workflowId: a
        parameters: [{name: n, value: 1}]
    outputs:
      a: $workflows.a.outputs.v
      aIn: $workflows.a.inputs.n
      b: $workflows.b.outputs.v
      c: $workflows.c.outputs.v
  - workflowId: a
    inputs: {type: object, properties: {n: {type: integer}}}
    steps:
      - stepId: s
        operationId: loginUser
        onSuccess: [{name: hop, type: goto, workflowId: b}]
    outputs:
      v: $inputs.n
  - workflowId: b
    steps:
      - stepId: s
        operationId: loginUser
        outputs: {body: $response.body}
        onSuccess: [{name: hop, type: goto, workflowId: c}]
    outputs:
      v: $steps.s.outputs.body
  - workflowId: c
    steps:
      - {stepId: s, operationId: loginUser, outputs: {body: $response.body}}
    outputs:
      v: $steps.s.outputs.body
`)
	effects, out := driveEffects(t, start(t, compile(t, doc, "parent"), nil),
		jsonResult(200, `{}`), jsonResult(200, `{}`), jsonResult(200, `"done"`))
	if got, want := trace(effects), []string{"a/s#1", "b/s#1", "c/s#1"}; !slices.Equal(got, want) {
		t.Errorf("effects = %v, want %v", got, want)
	}
	checkOutcome(t, out, map[string]any{"a": "done", "aIn": json.Number("1"), "b": "done", "c": "done"}, nil)
}

func TestStepDependsOn(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		workflow string
		results  []engine.Result
		trace    []string
		outputs  map[string]any
		failure  *engine.Failure
	}{
		{
			name:     "dependencies and output references order steps",
			workflow: "ordered",
			results: []engine.Result{
				jsonResult(200, `"tok"`),
				jsonResult(200, `[{"name": "rex"}]`),
				jsonResult(200, `{}`),
			},
			trace:   []string{"ordered/login#1", "ordered/fetch#1", "ordered/report#1"},
			outputs: map[string]any{"name": "rex"},
		},
		{
			name:     "goto targets follow the order",
			workflow: "ordered",
			results: []engine.Result{
				jsonResult(200, `"tok"`), jsonResult(200, `[{"name": "rex"}]`), jsonResult(202, `{}`),
				jsonResult(200, `[{"name": "max"}]`), jsonResult(200, `{}`),
			},
			trace: []string{
				"ordered/login#1",
				"ordered/fetch#1",
				"ordered/report#1",
				"ordered/fetch#1",
				"ordered/report#1",
			},
			outputs: map[string]any{"name": "max"},
		},
		{
			name:     "completed dependency",
			workflow: "skipped",
			results:  []engine.Result{jsonResult(200, `{}`), jsonResult(200, `{}`), jsonResult(200, `{}`)},
			trace:    []string{"skipped/a#1", "skipped/b#1", "skipped/c#1"},
			outputs:  map[string]any{},
		},
		{
			name:     "missing dependency fails the step, its failure actions apply",
			workflow: "skipped",
			results:  []engine.Result{jsonResult(204, `{}`), jsonResult(200, `{}`), jsonResult(200, `{}`)},
			trace:    []string{"skipped/a#1", "skipped/b#1", "skipped/c#1"},
			outputs:  map[string]any{},
		},
		{
			name:     "step of a completed workflow",
			workflow: "main",
			results:  []engine.Result{jsonResult(200, `{}`), jsonResult(200, `{}`)},
			trace:    []string{"setup/s#1", "main/m#1"},
			outputs:  map[string]any{},
		},
		{
			name:     "step of a workflow that has not run",
			workflow: "orphan",
			failure: &engine.Failure{
				Workflow: "orphan",
				Step:     "o",
				Kind:     engine.FailureDependency,
				Message:  "$workflows.setup.steps.s",
			},
		},
	}
	doc := loadDoc(t, "step-depends.arazzo.yaml")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			effects, out := driveEffects(t, start(t, compile(t, doc, tt.workflow), nil), tt.results...)
			if got := trace(effects); !slices.Equal(got, tt.trace) {
				t.Errorf("effects = %v, want %v", got, tt.trace)
			}
			checkOutcome(t, out, tt.outputs, tt.failure)
		})
	}
}

func TestStepDependsOnParameters(t *testing.T) {
	t.Parallel()
	w := compile(t, loadDoc(t, "step-depends.arazzo.yaml"), "ordered")
	effects, _ := driveEffects(t, start(t, w, nil),
		jsonResult(200, `"tok"`), jsonResult(200, `[{"name": "rex"}]`), jsonResult(200, `{}`))
	if got, want := effects[1].(engine.Call).Parameters, []engine.Parameter{
		{Name: "status", In: "query", Value: "tok"},
	}; !reflect.DeepEqual(
		got,
		want,
	) {
		t.Errorf("fetch parameters = %+v, want %+v", got, want)
	}
	if got, want := effects[2].(engine.Call).Parameters, []engine.Parameter{
		{Name: "username", In: "query", Value: "rex"},
	}; !reflect.DeepEqual(
		got,
		want,
	) {
		t.Errorf("report parameters = %+v, want %+v", got, want)
	}
}

func TestForwardStepReferences(t *testing.T) {
	t.Parallel()
	const steps = `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        parameters: [{name: username, in: query, value: $steps.b.outputs.name}]
      - {stepId: b, operationId: loginUser, outputs: {name: $response.body}}
`
	if _, err := engine.Compile(context.Background(), inlineDoc(t, head10+steps), "w", testConfig); err != nil {
		t.Errorf("1.0: %v, want forward references allowed", err)
	}
	_, err := engine.Compile(context.Background(), inlineDoc(t, head11+steps), "w", testConfig)
	var ce *engine.CompileError
	if !errors.As(err, &ce) || !hasFinding(ce, engine.Finding{Workflow: "w", Step: "a"}) ||
		!strings.Contains(err.Error(), `"b"`) {
		t.Errorf("1.1 without dependsOn: %v, want a finding at w/a naming b", err)
	}
}

func TestStepDependsOnTailCalledWorkflow(t *testing.T) {
	t.Parallel()
	doc := inlineDoc(t, head11+`workflows:
  - workflowId: r
    dependsOn: [w]
    steps:
      - {stepId: c, operationId: loginUser, dependsOn: [$workflows.w.steps.a]}
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        onSuccess:
          - {name: away, type: goto, workflowId: v}
  - workflowId: v
    steps:
      - {stepId: b, operationId: loginUser}
`)
	effects, out := driveEffects(
		t,
		start(t, compile(t, doc, "r"), nil),
		jsonResult(200, `{}`),
		jsonResult(200, `{}`),
		jsonResult(200, `{}`),
	)
	if got, want := trace(effects), []string{"w/a#1", "v/b#1", "r/c#1"}; !slices.Equal(got, want) {
		t.Errorf("effects = %v, want %v", got, want)
	}
	checkOutcome(t, out, map[string]any{}, nil)
}
