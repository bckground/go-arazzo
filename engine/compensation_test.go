package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/bckground/go-arazzo/engine"
)

// petID is the petId path parameter of a call.
func petID(t *testing.T, c engine.Call) any {
	t.Helper()
	for _, p := range c.Parameters {
		if p.Name == "petId" {
			return p.Value
		}
	}
	t.Fatalf("call %s/%s has no petId", c.Workflow, c.Step)
	return nil
}

// TestCompensationInputs: a step's compensation parameters are read when the
// step succeeds, once per success, in the scope of its outputs; a null value
// is omitted.
func TestCompensationInputs(t *testing.T) {
	t.Parallel()
	w := compile(t, inlineDoc(t, headFork+`workflows:
  - workflowId: w
    inputs: {type: object, properties: {tag: {type: string}, missing: {type: string}}}
    steps:
      - stepId: a
        operationId: addPet
        outputs: {id: $response.body#/id}
        compensation:
          workflowId: remove
          parameters:
            - {name: id, value: $steps.a.outputs.id}
            - {name: raw, value: $response.body#/id}
            - {name: tag, value: $inputs.tag}
            - {name: none, value: $inputs.missing}
        onSuccess:
          - name: again
            type: goto
            stepId: a
            criteria:
              - condition: $response.body#/more == true
      - {stepId: z, operationId: placeOrder}
  - workflowId: remove
    inputs:
      type: object
      additionalProperties: false
      required: [id, raw, tag]
      properties: {id: {}, raw: {}, tag: {}}
    steps:
      - stepId: u
        operationId: getPetById
        parameters:
          - {name: petId, in: path, value: $inputs.id}
`), "w")
	calls, out := drive(t, start(t, w, map[string]any{"tag": "t"}),
		jsonResult(200, `{"id": 7, "more": true}`), jsonResult(200, `{"id": 9}`), engine.Result{Err: "down"},
		jsonResult(200, `{}`), jsonResult(200, `{}`))
	if out.Failure == nil || out.Failure.Step != "z" || len(out.Compensations) != 0 {
		t.Fatalf("outcome = %+v, want a failure at z and every compensation completed", out)
	}
	if len(calls) != 5 {
		t.Fatalf("%d calls, want 5", len(calls))
	}
	for i, want := range []json.Number{"9", "7"} {
		c := calls[3+i]
		if c.Workflow != "remove" || !reflect.DeepEqual(petID(t, c), want) {
			t.Errorf("compensation %d: %s petId %v, want remove petId %v", i, c.Workflow, petID(t, c), want)
		}
	}
}

// TestWorkflowCompensationInputs: a workflow's own compensation parameters are
// read when it completes, and may read its outputs.
func TestWorkflowCompensationInputs(t *testing.T) {
	t.Parallel()
	w := compile(t, inlineDoc(t, headFork+`workflows:
  - workflowId: caller
    steps:
      - {stepId: call, workflowId: whole}
      - {stepId: z, operationId: placeOrder}
  - workflowId: whole
    steps:
      - stepId: a
        operationId: addPet
        outputs: {id: $response.body#/id}
    outputs: {made: $steps.a.outputs.id}
    compensation:
      workflowId: remove
      parameters:
        - {name: id, value: $outputs.made}
  - workflowId: remove
    inputs: {type: object, properties: {id: {}}}
    steps:
      - stepId: u
        operationId: getPetById
        parameters:
          - {name: petId, in: path, value: $inputs.id}
`), "caller")
	calls, out := drive(t, start(t, w, nil),
		jsonResult(200, `{"id": 5}`), engine.Result{Err: "down"}, jsonResult(200, `{}`))
	if out.Failure == nil || len(out.Compensations) != 0 {
		t.Fatalf("outcome = %+v, want a failure and every compensation completed", out)
	}
	if c := calls[2]; c.Workflow != "remove" || !reflect.DeepEqual(petID(t, c), json.Number("5")) {
		t.Errorf("compensation: %s petId %v, want remove petId 5", c.Workflow, petID(t, c))
	}
}

// TestOutcomeReportsCompensations: what failed carries its failure, what did
// not run carries none, and the caller owns the copy.
func TestOutcomeReportsCompensations(t *testing.T) {
	t.Parallel()
	w := compile(t, loadDoc(t, "compensation.arazzo.yaml"), "linear")
	m := start(t, w, nil)
	_, out := drive(t, m, jsonResult(200, `{}`), jsonResult(200, `{}`), engine.Result{Err: "down"},
		engine.Result{Err: "refused"})
	want := []engine.Compensation{
		{
			Workflow: "linear", Step: "b", Target: "undoB", Inputs: map[string]any{},
			Failure: &engine.Failure{Workflow: "undoB", Step: "u", Kind: engine.FailureCall, Message: "refused"},
		},
		{Workflow: "linear", Step: "a", Target: "undoA", Inputs: map[string]any{}},
	}
	if !reflect.DeepEqual(out.Compensations, want) {
		t.Fatalf("compensations = %+v, want %+v", out.Compensations, want)
	}
	out.Compensations[0].Failure.Message = "edited"
	out.Compensations[1].Inputs["x"] = "edited"
	if again, _ := m.Outcome(); !reflect.DeepEqual(again.Compensations, want) {
		t.Errorf("outcome shares state with its caller: %+v", again.Compensations)
	}
}

func TestRunReportsCompensations(t *testing.T) {
	t.Parallel()
	w := compile(t, loadDoc(t, "compensation.arazzo.yaml"), "linear")
	yes, no := reply{res: jsonResult(200, `{}`)}, reply{res: engine.Result{Err: "down"}}
	e, err := w.Bind(engine.Clients{"petstore": newScriptClient(yes, yes, no, no)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.Run(context.Background(), nil)
	var we *engine.WorkflowError
	if !errors.As(err, &we) {
		t.Fatalf("err = %v, want *WorkflowError", err)
	}
	if we.Failure.Step != "c" || len(we.Compensations) != 2 ||
		we.Compensations[0].Failure == nil || we.Compensations[1].Failure != nil {
		t.Errorf("error = %+v, want the failure at c, one failed compensation and one not run", we)
	}
	if !strings.Contains(err.Error(), "2 compensation(s) not completed") {
		t.Errorf("message = %q, want it to count the compensations", err)
	}
}
