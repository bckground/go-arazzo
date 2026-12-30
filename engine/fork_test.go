package engine_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/bckground/go-arazzo/engine"
	"github.com/speakeasy-api/openapi/arazzo"
)

const headFork = `arazzo: 1.1.0-bckground.1
info: {title: t, version: "1"}
sourceDescriptions:
  - {name: petstore, url: ./petstore.openapi.yaml, type: openapi}
`

// forkWorkflows uses every fork field.
const forkWorkflows = `workflows:
  - workflowId: w
    x-note: ignored
    onCompensationFailure: continue
    inputs:
      type: object
      properties: {who: {type: string}}
    compensation: {workflowId: undo}
    steps:
      - stepId: a
        x-note: ignored
        operationId: loginUser
        compensation:
          workflowId: undo
          x-note: ignored
          parameters:
            - {name: who, value: $inputs.who}
  - workflowId: undo
    steps:
      - {stepId: u, operationId: loginUser}
`

// TestLibraryKeepsForkFields pins what the engine relies on: the library
// accepts the marker, lists fork fields as unknown without a finding, keeps
// them when serialising, and checks the references their expressions make.
func TestLibraryKeepsForkFields(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, errs, err := arazzo.Unmarshal(ctx, strings.NewReader(headFork+forkWorkflows))
	if err != nil || len(errs) > 0 {
		t.Fatalf("Unmarshal = %v, %v; want no error and no finding", errs, err)
	}
	w := a.Workflows.Find("w")
	got := slices.Sorted(slices.Values(w.GetCore().GetUnknownProperties()))
	if want := []string{"compensation", "onCompensationFailure"}; !slices.Equal(got, want) {
		t.Errorf("workflow unknown fields = %v, want %v", got, want)
	}
	if got := w.Steps[0].GetCore().GetUnknownProperties(); !slices.Equal(got, []string{"compensation"}) {
		t.Errorf("step unknown fields = %v, want [compensation]", got)
	}
	_, errs, _ = arazzo.Unmarshal(ctx, strings.NewReader(headFork+`workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        compensation:
          workflowId: w
          parameters: [{name: x, value: $inputs.nope}]
`))
	if len(errs) == 0 || !strings.Contains(errors.Join(errs...).Error(), "nope") {
		t.Errorf("undeclared input in compensation parameters: validation errors = %v, want one naming nope", errs)
	}
	var buf bytes.Buffer
	if err := arazzo.Marshal(ctx, a, &buf); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"arazzo: 1.1.0-bckground.1", "onCompensationFailure: continue", "x-note: ignored"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("serialised document lacks %q:\n%s", want, buf.String())
		}
	}
}

func TestForkDocumentsCompile(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"1.1.0-bckground.1", "1.0.1-bckground.1"} {
		src := strings.Replace(headFork, "1.1.0-bckground.1", version, 1) + forkWorkflows
		if _, err := engine.Compile(context.Background(), inlineDoc(t, src), "w", testConfig); err != nil {
			t.Errorf("arazzo %s: %v", version, err)
		}
	}
}

// TestPlainDocumentsIgnoreUnknownFields: only fork documents reject fields
// Arazzo does not define.
func TestPlainDocumentsIgnoreUnknownFields(t *testing.T) {
	t.Parallel()
	compile(t, inlineDoc(t, head11+`workflows:
  - workflowId: w
    nonsense: 1
    steps:
      - {stepId: a, operationId: loginUser, nonsense: 1}
`), "w")
}

func TestCompensationWorkflowIsReachable(t *testing.T) {
	t.Parallel()
	w := compile(t, inlineDoc(t, `arazzo: 1.1.0-bckground.1
info: {title: t, version: "1"}
sourceDescriptions:
  - {name: petstore, url: ./petstore.openapi.yaml, type: openapi}
  - {name: store, url: ./store.openapi.yaml, type: openapi}
workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: $sourceDescriptions.petstore.loginUser
        compensation: {workflowId: undo}
  - workflowId: undo
    steps:
      - stepId: u
        operationId: $sourceDescriptions.store.getOrder
        parameters:
          - {name: id, in: path, value: "1"}
`), "w")
	var got []string
	for _, r := range w.Requirements() {
		got = append(got, r.Source)
	}
	if want := []string{"petstore", "store"}; !slices.Equal(got, want) {
		t.Errorf("requirements = %v, want %v", got, want)
	}
}

func TestCompileFork(t *testing.T) {
	t.Parallel()
	const target = `  - workflowId: undo
    steps:
      - {stepId: u, operationId: loginUser}
`
	version := func(v string) string { return strings.Replace(headFork, "1.1.0-bckground.1", v, 1) }
	step := func(compensation string) string {
		return headFork + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        compensation: ` + compensation + "\n" + target
	}
	tests := []struct {
		name, src, want string
		unsupported     bool
		finding         engine.Finding // Workflow, Step and Field must match
	}{
		{
			name: "newer fork", src: version("1.1.0-bckground.2") + forkWorkflows,
			want: "bckground.2", unsupported: true, finding: engine.Finding{Field: "arazzo"},
		},
		{
			name: "fork without a number", src: version("1.1.0-bckground") + forkWorkflows,
			want: "bckground", unsupported: true, finding: engine.Finding{Field: "arazzo"},
		},
		{
			name: "imported newer fork",
			src: `arazzo: 1.1.0
info: {title: t, version: "1"}
sourceDescriptions:
  - {name: petstore, url: ./petstore.openapi.yaml, type: openapi}
  - {name: newer, url: ./fork-2.arazzo.yaml, type: arazzo}
workflows:
  - workflowId: w
    steps:
      - {stepId: a, workflowId: $sourceDescriptions.newer.w}
`,
			want:        "bckground.2",
			unsupported: true,
			finding:     engine.Finding{Workflow: "w", Step: "a", Field: "workflowId"},
		},
		{
			name: "step fork field in a plain document",
			src:  strings.Replace(step("{workflowId: undo}"), "1.1.0-bckground.1", "1.1.0", 1),
			want: "bckground.1", finding: engine.Finding{Workflow: "w", Step: "a", Field: "compensation"},
		},
		{
			name: "workflow fork field in a document with another suffix",
			src: version("1.1.0-rc1") + `workflows:
  - workflowId: w
    onCompensationFailure: stop
    steps:
      - {stepId: a, operationId: loginUser}
`,
			want: "bckground.1", finding: engine.Finding{Workflow: "w", Field: "onCompensationFailure"},
		},
		{
			name: "unknown step field in a fork document",
			src: headFork + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        compensations: {workflowId: undo}
` + target,
			want: "unknown field", finding: engine.Finding{Workflow: "w", Step: "a", Field: "compensations"},
		},
		{
			name: "unknown workflow field in a fork document",
			src: headFork + `workflows:
  - workflowId: w
    onCompensationFail: stop
    steps:
      - {stepId: a, operationId: loginUser}
`,
			want: "unknown field", finding: engine.Finding{Workflow: "w", Field: "onCompensationFail"},
		},
		{
			name: "compensation is not an object", src: step("undo"),
			want: "object", finding: engine.Finding{Workflow: "w", Step: "a", Field: "compensation"},
		},
		{
			name: "unknown compensation field", src: step("{workflowId: undo, inputs: {}}"),
			want: "unknown field", finding: engine.Finding{Workflow: "w", Step: "a", Field: "compensation.inputs"},
		},
		{
			name: "compensation without workflowId", src: step("{parameters: []}"),
			want: "workflow ID", finding: engine.Finding{Workflow: "w", Step: "a", Field: "compensation.workflowId"},
		},
		{
			name: "compensation workflow not found", src: step("{workflowId: nope}"),
			want: "not found", finding: engine.Finding{Workflow: "w", Step: "a", Field: "compensation.workflowId"},
		},
		{
			name: "parameters is not a list", src: step("{workflowId: undo, parameters: {}}"),
			want: "list", finding: engine.Finding{Workflow: "w", Step: "a", Field: "compensation.parameters"},
		},
		{
			name:    "parameter with in",
			src:     step("{workflowId: undo, parameters: [{name: x, in: query, value: 1}]}"),
			want:    "unknown field",
			finding: engine.Finding{Workflow: "w", Step: "a", Field: "compensation.parameters[0].in"},
		},
		{
			name: "parameter without name", src: step("{workflowId: undo, parameters: [{value: 1}]}"),
			want:    "required",
			finding: engine.Finding{Workflow: "w", Step: "a", Field: "compensation.parameters[0].name"},
		},
		{
			name: "parameter without value", src: step("{workflowId: undo, parameters: [{name: x}]}"),
			want:    "required",
			finding: engine.Finding{Workflow: "w", Step: "a", Field: "compensation.parameters[0].value"},
		},
		{
			name:    "repeated parameter",
			src:     step("{workflowId: undo, parameters: [{name: x, value: 1}, {name: x, value: 2}]}"),
			want:    "repeated",
			finding: engine.Finding{Workflow: "w", Step: "a", Field: "compensation.parameters[1].name"},
		},
		{
			name: "bad parameter expression",
			src:  step("{workflowId: undo, parameters: [{name: x, value: '{$bogus}'}]}"),
			want: "bogus", finding: engine.Finding{Workflow: "w", Step: "a", Field: "compensation.parameters.x"},
		},
		{
			name: "workflow compensation is checked too",
			src: headFork + `workflows:
  - workflowId: w
    compensation: {workflowId: nope}
    steps:
      - {stepId: a, operationId: loginUser}
`,
			want: "not found", finding: engine.Finding{Workflow: "w", Field: "compensation.workflowId"},
		},
		{
			name: "onCompensationFailure value",
			src: headFork + `workflows:
  - workflowId: w
    onCompensationFailure: maybe
    steps:
      - {stepId: a, operationId: loginUser}
`,
			want: "stop or continue", finding: engine.Finding{Workflow: "w", Field: "onCompensationFailure"},
		},
		{
			name: "step compensation merged in",
			src: headFork + `x-defaults: &d
  compensation: {workflowId: undo}
workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        <<: *d
` + target,
			want: "merged in", finding: engine.Finding{Workflow: "w", Step: "a", Field: "compensation"},
		},
		{
			name: "workflow onCompensationFailure merged in",
			src: headFork + `x-defaults: &d
  onCompensationFailure: continue
workflows:
  - workflowId: w
    <<: *d
    steps:
      - {stepId: a, operationId: loginUser}
`,
			want: "merged in", finding: engine.Finding{Workflow: "w", Field: "onCompensationFailure"},
		},
		{
			name: "step compensation written twice",
			src: headFork + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        compensation: {workflowId: undo}
        compensation: {workflowId: undo}
` + target,
			want: "repeated", finding: engine.Finding{Workflow: "w", Step: "a", Field: "compensation"},
		},
		{
			name: "workflow onCompensationFailure written twice",
			src: headFork + `workflows:
  - workflowId: w
    onCompensationFailure: continue
    onCompensationFailure: stop
    steps:
      - {stepId: a, operationId: loginUser}
`,
			want: "repeated", finding: engine.Finding{Workflow: "w", Field: "onCompensationFailure"},
		},
		{
			name: "compensation workflowId written twice",
			src:  step("{workflowId: undo, workflowId: undo}"),
			want: "repeated", finding: engine.Finding{Workflow: "w", Step: "a", Field: "compensation.workflowId"},
		},
		{
			name:    "parameter name written twice",
			src:     step("{workflowId: undo, parameters: [{name: x, name: y, value: 1}]}"),
			want:    "repeated",
			finding: engine.Finding{Workflow: "w", Step: "a", Field: "compensation.parameters[0].name"},
		},
		{
			name: "compensation parameter reads a later step",
			src: headFork + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        compensation:
          workflowId: undo
          parameters:
            - {name: x, value: $steps.b.outputs.x}
      - stepId: b
        operationId: loginUser
        outputs: {x: $statusCode}
` + target,
			want: "later step", finding: engine.Finding{Workflow: "w", Step: "a"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := engine.Compile(context.Background(), inlineDoc(t, tt.src), "w", testConfig)
			var ce *engine.CompileError
			if !errors.As(err, &ce) {
				t.Fatalf("err = %v, want *CompileError", err)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %q, want it to contain %q", err, tt.want)
			}
			if got := errors.Is(err, engine.ErrUnsupported); got != tt.unsupported {
				t.Errorf("errors.Is(ErrUnsupported) = %v, want %v", got, tt.unsupported)
			}
			if !hasFinding(ce, tt.finding) {
				t.Errorf("no finding at %+v in %+v", tt.finding, ce.Findings)
			}
		})
	}
}
