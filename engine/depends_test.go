package engine_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/bckground/go-arazzo/engine"
)

func TestDependsOn(t *testing.T) {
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
			failure:  &engine.Failure{Workflow: "outer", Step: "callMain", Kind: engine.FailureSubworkflow, Message: "setup"},
		},
		{
			name:     "sub-workflow inputs checked against dependencies",
			workflow: "outer",
			inputs:   map[string]any{"user": "ada"},
			failure:  &engine.Failure{Workflow: "outer", Step: "callMain", Kind: engine.FailureInput, Message: "tenant"},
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
				want := []engine.Parameter{{Name: "username", In: "query", Value: "tok"}, {Name: "password", In: "query", Value: "ada"}}
				if !reflect.DeepEqual(last.Parameters, want) {
					t.Errorf("main parameters = %+v, want %+v", last.Parameters, want)
				}
			}
		})
	}
}

func TestDependsOnStartInputs(t *testing.T) {
	w := compile(t, loadDoc(t, "depends.arazzo.yaml"), "main")
	_, err := w.Start(map[string]any{"user": "ada"})
	var ie *engine.InputError
	if !errors.As(err, &ie) || ie.Workflow != "setup" || !strings.Contains(ie.Message, "tenant") {
		t.Errorf("Start = %v, want InputError from setup about tenant", err)
	}
}

func TestWorkflowsExpression(t *testing.T) {
	w := compile(t, loadDoc(t, "workflows.arazzo.yaml"), "twice")
	effects, out := driveEffects(t, start(t, w, nil), jsonResult(200, `{}`), jsonResult(200, `{}`), jsonResult(200, `{}`))
	check := effects[1].(engine.Call)
	if want := []engine.Parameter{{Name: "username", In: "query", Value: "one"}}; !reflect.DeepEqual(check.Parameters, want) {
		t.Errorf("check parameters = %+v, want %+v", check.Parameters, want)
	}
	checkOutcome(t, out, map[string]any{"v": "two", "in": "two", "unknown": nil}, nil)
}

func TestTailCallRecordsReplacedWorkflows(t *testing.T) {
	w := compile(t, loadDoc(t, "workflows.arazzo.yaml"), "tail")
	effects, out := driveEffects(t, start(t, w, nil), jsonResult(200, `"c"`), jsonResult(200, `"e"`), jsonResult(200, `{}`))
	if got, want := trace(effects), []string{"chain/c#1", "echo/e#1", "needsChain/n#1"}; !slices.Equal(got, want) {
		t.Errorf("effects = %v, want %v", got, want)
	}
	checkOutcome(t, out, map[string]any{"body": "e", "chainBody": "e", "chainIn": json.Number("1"), "echoIn": nil}, nil)
}
