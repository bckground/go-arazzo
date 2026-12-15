package engine_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/bckground/go-arazzo/engine"
)

func TestActions(t *testing.T) {
	t.Parallel()
	n := func(s string) json.Number { return json.Number(s) }
	tests := []struct {
		name    string
		results []engine.Result
		trace   []string
		outputs map[string]any
		failure *engine.Failure // Message is a substring
	}{
		{
			name:    "no action: next step",
			results: []engine.Result{jsonResult(200, `{"n": 1}`), jsonResult(200, `{}`), jsonResult(200, `{"n": 3}`)},
			trace:   []string{"flow/a#1", "flow/b#1", "flow/c#1"},
			outputs: map[string]any{"a": n("1"), "c": n("3"), "fallback": nil},
		},
		{
			name:    "success goto step",
			results: []engine.Result{jsonResult(200, `{"skip": true, "n": 1}`), jsonResult(200, `{"n": 3}`)},
			trace:   []string{"flow/a#1", "flow/c#1"},
			outputs: map[string]any{"a": n("1"), "c": n("3"), "fallback": nil},
		},
		{
			name:    "workflow-level success end",
			results: []engine.Result{jsonResult(204, `{"n": 1}`)},
			trace:   []string{"flow/a#1"},
			outputs: map[string]any{"a": n("1"), "c": nil, "fallback": nil},
		},
		{
			name:    "workflow-level failure goto step",
			results: []engine.Result{jsonResult(503, `{}`), jsonResult(200, `{"n": 9}`)},
			trace:   []string{"flow/a#1", "flow/fallback#1"},
			outputs: map[string]any{"a": nil, "c": nil, "fallback": n("9")},
		},
		{
			name:    "step action overrides workflow action by name",
			results: []engine.Result{jsonResult(200, `{}`), jsonResult(503, `{}`)},
			trace:   []string{"flow/a#1", "flow/b#1"},
			failure: &engine.Failure{
				Workflow: "flow",
				Step:     "b",
				Kind:     engine.FailureCriteria,
				Message:  "$statusCode == 200",
			},
		},
		{
			name:    "failure end",
			results: []engine.Result{jsonResult(400, `{}`)},
			trace:   []string{"flow/a#1"},
			failure: &engine.Failure{
				Workflow: "flow",
				Step:     "a",
				Kind:     engine.FailureCriteria,
				Message:  "$statusCode < 300",
			},
		},
		{
			name:    "no matching failure action",
			results: []engine.Result{{Err: "reset"}},
			trace:   []string{"flow/a#1"},
			failure: &engine.Failure{Workflow: "flow", Step: "a", Kind: engine.FailureCall, Message: "reset"},
		},
		{
			name:    "goto workflow is a tail call",
			results: []engine.Result{jsonResult(502, `{}`), jsonResult(200, `{"n": 7}`)},
			trace:   []string{"flow/a#1", "rescue/r#1"},
			outputs: map[string]any{"rescued": n("7")},
		},
	}
	w := compile(t, loadDoc(t, "actions.arazzo.yaml"), "flow")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			effects, out := driveEffects(t, start(t, w, nil), tt.results...)
			if got := trace(effects); !slices.Equal(got, tt.trace) {
				t.Errorf("effects = %v, want %v", got, tt.trace)
			}
			checkOutcome(t, out, tt.outputs, tt.failure)
		})
	}
}

func TestGotoWorkflowInvalidInputs(t *testing.T) {
	t.Parallel()
	doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        onSuccess:
          - {name: jump, type: goto, workflowId: strict}
  - workflowId: strict
    inputs:
      type: object
      minProperties: 1
    steps:
      - {stepId: b, operationId: loginUser}
`)
	effects, out := driveEffects(t, start(t, compile(t, doc, "w"), nil), jsonResult(200, `{}`))
	if len(effects) != 1 {
		t.Errorf("effects = %v, want one call", trace(effects))
	}
	checkOutcome(t, out, nil, &engine.Failure{Workflow: "w", Step: "a", Kind: engine.FailureInput, Message: "strict"})
}

func TestActionParameters(t *testing.T) {
	t.Parallel()
	w := compile(t, loadDoc(t, "action-parameters.arazzo.yaml"), "flow")
	effects, out := driveEffects(t, start(t, w, nil),
		jsonResult(500, `{"reason": "busy"}`),
		jsonResult(200, `{}`),
		jsonResult(200, `{"token": "t1"}`),
		jsonResult(200, `{}`),
	)
	if got, want := trace(
		effects,
	), []string{
		"flow/a#1",
		"sleep 1s",
		"recover/r#1",
		"flow/a#2",
		"next/n#1",
	}; !slices.Equal(
		got,
		want,
	) {
		t.Fatalf("effects = %v, want %v", got, want)
	}
	wantDetour := []engine.Parameter{
		{Name: "code", In: "query", Value: json.Number("500")},
		{Name: "reason", In: "query", Value: "busy"},
	}
	if got := effects[2].(engine.Call).Parameters; !reflect.DeepEqual(got, wantDetour) {
		t.Errorf("detour parameters = %+v, want %+v (evaluated when the action was taken)", got, wantDetour)
	}
	wantNext := []engine.Parameter{{Name: "Authorization", In: "header", Value: "Bearer t1"}}
	if got := effects[4].(engine.Call).Parameters; !reflect.DeepEqual(got, wantNext) {
		t.Errorf("tail call parameters = %+v, want %+v", got, wantNext)
	}
	checkOutcome(t, out, map[string]any{"token": "t1", "origin": "flow"}, nil)
}

// checkOutcome asserts outputs on success, or a failure whose Message contains want.Message.
func checkOutcome(t *testing.T, out engine.Outcome, outputs map[string]any, want *engine.Failure) {
	t.Helper()
	if want == nil {
		if out.Failure != nil {
			t.Fatalf("failure = %+v, want success", out.Failure)
		}
		if !reflect.DeepEqual(out.Outputs, outputs) {
			t.Errorf("outputs:\n got %#v\nwant %#v", out.Outputs, outputs)
		}
		return
	}
	f := out.Failure
	if f == nil || f.Workflow != want.Workflow || f.Step != want.Step || f.Kind != want.Kind ||
		!strings.Contains(f.Message, want.Message) {
		t.Fatalf("failure = %+v, want %+v", f, want)
	}
	if out.Outputs != nil {
		t.Errorf("outputs on failure = %v", out.Outputs)
	}
}
