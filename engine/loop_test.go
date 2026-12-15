package engine_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/bckground/go-arazzo/engine"
)

func TestEffectFreeLoopFails(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		root string
		src  string
		want engine.Failure // Message unchecked
	}{
		{
			name: "failure goto to itself",
			root: "w",
			src: head10 + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: addPet
        requestBody:
          payload: {name: x}
          replacements:
            - {target: /missing/deep, value: y}
        onFailure:
          - {name: again, type: goto, stepId: a}
`,
			want: engine.Failure{Workflow: "w", Step: "a", Kind: engine.FailureLoop},
		},
		{
			name: "invalid sub-workflow inputs, goto to itself",
			root: "w",
			src: head10 + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        workflowId: v
        onFailure:
          - {name: again, type: goto, stepId: a}
  - workflowId: v
    inputs: {type: object, minProperties: 1}
    steps:
      - {stepId: b, operationId: loginUser}
`,
			want: engine.Failure{Workflow: "w", Step: "a", Kind: engine.FailureLoop},
		},
		{
			name: "loop in a sub-workflow skips the caller's actions",
			root: "w",
			src: head10 + `workflows:
  - workflowId: w
    steps:
      - stepId: call
        workflowId: v
        onFailure:
          - {name: retry, type: retry, retryLimit: 5}
          - {name: away, type: goto, stepId: other}
      - {stepId: other, operationId: loginUser}
  - workflowId: v
    steps:
      - stepId: a
        operationId: addPet
        requestBody:
          payload: {name: x}
          replacements:
            - {target: /missing/deep, value: y}
        onFailure:
          - {name: again, type: goto, stepId: a}
`,
			want: engine.Failure{Workflow: "v", Step: "a", Kind: engine.FailureLoop},
		},
		{
			name: "dependsOn and sub-workflow recursion",
			root: "x",
			src: head10 + `workflows:
  - workflowId: x
    dependsOn: [y]
    steps:
      - {stepId: a, operationId: loginUser}
  - workflowId: y
    steps:
      - {stepId: b, workflowId: x}
`,
			want: engine.Failure{Workflow: "x", Step: "", Kind: engine.FailureLoop}, // x is still resolving y
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := compile(t, inlineDoc(t, tt.src), tt.root)
			type started struct {
				m   *engine.Machine
				err error
			}
			done := make(chan started, 1)
			go func() {
				m, err := w.Start(nil)
				done <- started{m, err}
			}()
			var m *engine.Machine
			select {
			case s := <-done:
				if s.err != nil {
					t.Fatalf("start: %v", s.err)
				}
				m = s.m
			case <-time.After(10 * time.Second):
				t.Fatal("Start did not return")
			}
			out, ok := m.Outcome()
			if !ok || out.Failure == nil {
				t.Fatalf("outcome = %+v, %v; want a loop failure", out, ok)
			}
			f := *out.Failure
			if f.Kind != engine.FailureLoop || f.Message == "" || f.Workflow != tt.want.Workflow ||
				f.Step != tt.want.Step {
				t.Errorf("failure = %+v, want %+v", f, tt.want)
			}
			if p := m.Pending(); len(p) != 0 {
				t.Errorf("pending = %v", p)
			}
		})
	}
}

func TestLongEffectLoopIsNotCut(t *testing.T) {
	t.Parallel()
	const n = 20000
	doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        onSuccess:
          - {name: again, type: goto, stepId: a, criteria: [{condition: $response.body#/again == true}]}
`)
	replies := make([]reply, n)
	for i := range replies {
		replies[i] = reply{res: jsonResult(200, fmt.Sprintf(`{"again": %t}`, i < n-1))}
	}
	client := newScriptClient(replies...)
	e, err := compile(t, doc, "w").Bind(engine.Clients{"petstore": client})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if got := len(client.recorded()); got != n {
		t.Errorf("calls = %d, want %d", got, n)
	}
}
