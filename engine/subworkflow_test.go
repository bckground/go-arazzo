package engine_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/bckground/go-arazzo/engine"
)

func TestSubworkflow(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		inputs  map[string]any
		results []engine.Result
		trace   []string
		outputs map[string]any
		failure *engine.Failure
	}{
		{
			name:    "three deep",
			inputs:  map[string]any{"name": "ada"},
			results: []engine.Result{jsonResult(200, `"hello ada"`)},
			trace:   []string{"bottom/greet#1"},
			outputs: map[string]any{"greeting": "hello ada", "depth": json.Number("1")},
		},
		{
			name:    "failure retried by the calling step",
			inputs:  map[string]any{"name": "ada"},
			results: []engine.Result{jsonResult(500, `{}`), jsonResult(200, `"hi"`)},
			trace:   []string{"bottom/greet#1", "bottom/greet#1"},
			outputs: map[string]any{"greeting": "hi", "depth": json.Number("1")},
		},
		{
			name:    "failure fails the calling step",
			inputs:  map[string]any{"name": "ada"},
			results: []engine.Result{jsonResult(500, `{}`), jsonResult(500, `{}`)},
			trace:   []string{"bottom/greet#1", "bottom/greet#1"},
			failure: &engine.Failure{
				Workflow: "top",
				Step:     "callMiddle",
				Kind:     engine.FailureSubworkflow,
				Message:  "bottom",
			},
		},
		{
			name:    "criteria read the sub-workflow outputs",
			inputs:  map[string]any{"name": "ada"},
			results: []engine.Result{jsonResult(200, `"bye"`)},
			trace:   []string{"bottom/greet#1"},
			failure: &engine.Failure{Workflow: "top", Step: "callMiddle", Kind: engine.FailureCriteria, Message: "bye"},
		},
		{
			name:    "invalid inputs fail the step",
			inputs:  map[string]any{"name": 5},
			failure: &engine.Failure{Workflow: "top", Step: "callMiddle", Kind: engine.FailureInput, Message: "/name"},
		},
		{
			name:    "missing input fails the step",
			inputs:  map[string]any{},
			failure: &engine.Failure{Workflow: "top", Step: "callMiddle", Kind: engine.FailureInput, Message: "name"},
		},
	}
	w := compile(t, loadDoc(t, "subworkflow.arazzo.yaml"), "top")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			effects, out := driveEffects(t, start(t, w, tt.inputs), tt.results...)
			if got := trace(effects); !slices.Equal(got, tt.trace) {
				t.Errorf("effects = %v, want %v", got, tt.trace)
			}
			checkOutcome(t, out, tt.outputs, tt.failure)
		})
	}
}

func TestSubworkflowCall(t *testing.T) {
	t.Parallel()
	w := compile(t, loadDoc(t, "subworkflow.arazzo.yaml"), "top")
	want := engine.Call{
		Seq: 1, Workflow: "bottom", Step: "greet", Attempt: 1, Source: "petstore", Kind: engine.KindHTTP,
		Operation:  engine.Operation{ID: "loginUser", Method: "GET", Path: "/user/login"},
		Parameters: []engine.Parameter{{Name: "username", In: "query", Value: "ada"}},
	}
	if got := firstCall(t, w, map[string]any{"name": "ada"}); !reflect.DeepEqual(got, want) {
		t.Errorf("call:\n got %+v\nwant %+v", got, want)
	}
}

func TestRecursiveSubworkflow(t *testing.T) {
	t.Parallel()
	doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        successCriteria:
          - condition: $statusCode == 200
        onSuccess:
          - {name: done, type: end, criteria: [{condition: $response.body#/done == true}]}
      - {stepId: again, workflowId: w}
`)
	effects, out := driveEffects(t, start(t, compile(t, doc, "w"), nil),
		jsonResult(200, `{}`), jsonResult(200, `{}`), jsonResult(200, `{"done": true}`))
	if len(effects) != 3 || out.Failure != nil {
		t.Errorf("effects = %v, outcome = %+v", trace(effects), out)
	}
}
