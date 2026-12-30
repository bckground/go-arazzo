package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/bckground/go-arazzo/engine"
)

const head10 = `arazzo: 1.0.1
info: {title: t, version: "1"}
sourceDescriptions:
  - {name: petstore, url: ./petstore.openapi.yaml, type: openapi}
`

const head11 = `arazzo: 1.1.0
info: {title: t, version: "1"}
sourceDescriptions:
  - {name: petstore, url: ./petstore.openapi.yaml, type: openapi}
`

func TestCompileConfig(t *testing.T) {
	t.Parallel()
	doc := loadDoc(t, "pet-1.0.arazzo.yaml")
	for _, cfg := range []engine.Config{{}, {MaxRetryDelay: -1}} {
		_, err := engine.Compile(context.Background(), doc, "loginUserAndRetrievePet", cfg)
		var ce *engine.ConfigError
		if !errors.As(err, &ce) || ce.Field != "MaxRetryDelay" {
			t.Errorf("Compile(%v) = %v, want ConfigError on MaxRetryDelay", cfg, err)
		}
	}
}

func TestCompileErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		src         string
		workflow    string
		want        string // substring of the error
		unsupported bool
		finding     engine.Finding // Workflow, Step and Field must match when set
	}{
		{
			name: "library validation",
			src: head10 + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        operationPath: '{$sourceDescriptions.petstore.url}#/paths/~1user~1login/get'
`,
			want:    "only one of",
			finding: engine.Finding{Field: "validation-mutually-exclusive-fields"},
		},
		{
			name: "source validation",
			src: head10 + `workflows:
  - workflowId: w
    steps:
      - {stepId: a, operationId: nope}
`,
			want: "nope",
		},
		{
			name: "unknown workflow",
			src: head10 + `workflows:
  - workflowId: w
    steps:
      - {stepId: a, operationId: loginUser}
`,
			workflow: "other",
			want:     "other",
			finding:  engine.Finding{Workflow: "other"},
		},
		{
			name: "step order cycle",
			src: head11 + `workflows:
  - workflowId: w
    steps:
      - {stepId: x, operationId: loginUser}
      - {stepId: a, operationId: loginUser, dependsOn: [b], outputs: {name: $response.body}}
      - stepId: b
        operationId: loginUser
        parameters: [{name: username, in: query, value: $steps.a.outputs.name}]
`,
			want:    "cycle",
			finding: engine.Finding{Workflow: "w", Field: "steps"},
		},
		{
			name: "dependsOn cycle",
			src: head10 + `workflows:
  - workflowId: w
    dependsOn: [v]
    steps:
      - {stepId: a, operationId: loginUser}
  - workflowId: v
    dependsOn: [u]
    steps:
      - {stepId: b, operationId: loginUser}
  - workflowId: u
    dependsOn: [v]
    steps:
      - {stepId: c, operationId: loginUser}
`,
			want:    "cycle",
			finding: engine.Finding{Workflow: "v", Field: "dependsOn"},
		},
		{
			name: "workflow step timeout",
			src: head11 + `workflows:
  - workflowId: w
    steps:
      - {stepId: a, workflowId: v, timeout: 100}
  - workflowId: v
    steps:
      - {stepId: b, operationId: loginUser}
`,
			want:    "timeout",
			finding: engine.Finding{Workflow: "w", Step: "a", Field: "timeout"},
		},
		{
			name: "bad action parameter",
			src: head11 + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        onSuccess:
          - name: jump
            type: goto
            workflowId: v
            parameters:
              - {name: x, value: '{$bogus}'}
  - workflowId: v
    inputs: {type: object, properties: {x: {type: string}}}
    steps:
      - {stepId: b, operationId: loginUser}
`,
			want:    "bogus",
			finding: engine.Finding{Workflow: "w", Step: "a", Field: "onSuccess[0].parameters.x"},
		},
		{
			name: "bad workflow action parameter",
			src: head11 + `workflows:
  - workflowId: w
    failureActions:
      - name: jump
        type: retry
        workflowId: v
        parameters:
          - {name: x, value: '{$bogus}'}
    steps:
      - {stepId: a, operationId: loginUser}
  - workflowId: v
    inputs: {type: object, properties: {x: {type: string}}}
    steps:
      - {stepId: b, operationId: loginUser}
`,
			want:    "bogus",
			finding: engine.Finding{Workflow: "w", Field: "failureActions[0].parameters.x"},
		},
		{
			name: "action criterion",
			src: head10 + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        onFailure:
          - name: stop
            type: end
            criteria:
              - {context: $response.body, condition: /a, type: xpath}
`,
			want: "xpath", unsupported: true,
			finding: engine.Finding{Workflow: "w", Step: "a", Field: "onFailure[0].criteria[0]"},
		},
		{
			name: "xpath replacement target",
			src: head11 + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: addPet
        requestBody:
          payload: {name: x}
          replacements:
            - {target: /name, targetSelectorType: xpath, value: y}
`,
			want: "xpath", unsupported: true,
			finding: engine.Finding{Workflow: "w", Step: "a", Field: "requestBody.replacements[0]"},
		},
		{
			name: "XML replacement",
			src: head10 + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: addPet
        requestBody:
          contentType: application/xml
          payload: <pet/>
          replacements:
            - {target: /pet, value: y}
`,
			want: "XML", unsupported: true,
			finding: engine.Finding{Workflow: "w", Step: "a", Field: "requestBody.replacements[0]"},
		},
		{
			name: "XML replacement with selector type",
			src: head11 + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: addPet
        requestBody:
          contentType: application/xml
          payload: <pet/>
          replacements:
            - {target: /pet, targetSelectorType: jsonpointer, value: y}
`,
			want: "XML", unsupported: true,
			finding: engine.Finding{Workflow: "w", Step: "a", Field: "requestBody.replacements[0]"},
		},
		{
			name: "xpath criterion",
			src: head10 + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        successCriteria:
          - {context: $response.body, condition: /a, type: xpath}
`,
			want: "xpath", unsupported: true,
			finding: engine.Finding{Workflow: "w", Step: "a", Field: "successCriteria[0]"},
		},
		{
			name: "bad embedded expression",
			src: head10 + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: addPet
        requestBody:
          payload: {name: 'x {$steps.a}'}
`,
			want:    "payload",
			finding: engine.Finding{Workflow: "w", Step: "a", Field: "requestBody.payload"},
		},
		{
			name: "bad output expression",
			src: head10 + `workflows:
  - workflowId: w
    steps:
      - {stepId: a, operationId: loginUser}
    outputs:
      x: $steps.a.nope.x
`,
			want:    "outputs",
			finding: engine.Finding{Workflow: "w", Field: "outputs.x"},
		},
		{
			name: "undefined security scheme",
			src: `arazzo: 1.0.1
info: {title: t, version: "1"}
sourceDescriptions:
  - {name: store, url: ./store.openapi.yaml, type: openapi}
workflows:
  - workflowId: w
    steps:
      - {stepId: a, operationId: undefinedScheme}
`,
			want:    "missing",
			finding: engine.Finding{Workflow: "w", Step: "a", Field: "operationId"},
		},
		{
			name: "source not loaded",
			src: `arazzo: 1.0.1
info: {title: t, version: "1"}
sourceDescriptions:
  - {name: gone, url: ./gone.openapi.yaml, type: openapi}
workflows:
  - workflowId: w
    steps:
      - {stepId: a, operationId: anything}
`,
			want:    "gone",
			finding: engine.Finding{Workflow: "w", Step: "a", Field: "operationId"},
		},
		{
			name: "workflow parameter without in",
			src: head10 + `workflows:
  - workflowId: w
    parameters:
      - {name: trace, value: x}
    steps:
      - {stepId: a, operationId: loginUser}
`,
			want:    "in",
			finding: engine.Finding{Workflow: "w", Step: "a", Field: "parameters.trace"},
		},
		{
			name: "external inputs schema reference",
			src: head10 + `workflows:
  - workflowId: w
    inputs:
      $ref: ./elsewhere.json
    steps:
      - {stepId: a, operationId: loginUser}
`,
			want:    "inputs",
			finding: engine.Finding{Workflow: "w", Field: "inputs"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wf := tt.workflow
			if wf == "" {
				wf = "w"
			}
			_, err := engine.Compile(context.Background(), inlineDoc(t, tt.src), wf, testConfig)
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
			if tt.finding != (engine.Finding{}) && !hasFinding(ce, tt.finding) {
				t.Errorf(
					"no finding at %s/%s/%s in %+v",
					tt.finding.Workflow,
					tt.finding.Step,
					tt.finding.Field,
					ce.Findings,
				)
			}
		})
	}
}

func hasFinding(ce *engine.CompileError, want engine.Finding) bool {
	for _, f := range ce.Findings {
		if f.Workflow == want.Workflow && f.Step == want.Step && f.Field == want.Field {
			return true
		}
	}
	return false
}

func TestCompileIgnoresUnreachableWorkflows(t *testing.T) {
	t.Parallel()
	doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    steps:
      - {stepId: a, operationId: loginUser}
  - workflowId: v
    steps:
      - stepId: b
        operationId: loginUser
        successCriteria:
          - {context: $response.body, condition: /a, type: xpath}
        onSuccess:
          - {name: jump, type: goto, workflowId: w}
`)
	compile(t, doc, "w")
}

func TestRequirementsClosure(t *testing.T) {
	t.Parallel()
	w := compile(t, loadDoc(t, "requirements.arazzo.yaml"), "root")
	var got []string
	for _, r := range w.Requirements() {
		got = append(got, r.Source)
	}
	if want := []string{"extra", "petstore", "store"}; !reflect.DeepEqual(got, want) {
		t.Errorf("requirement sources = %v, want %v", got, want)
	}
	petstore := w.Requirements()[1]
	if len(petstore.Security) != 2 || petstore.Security[1].Key != "petstore_auth" ||
		!reflect.DeepEqual(petstore.Security[1].Scopes, []string{"read:pets", "write:pets"}) {
		t.Errorf("petstore security = %+v, want schemes from dep and goto target", petstore.Security)
	}
}

func TestRequirements(t *testing.T) {
	t.Parallel()
	doc := inlineDoc(t, `arazzo: 1.0.1
info: {title: t, version: "1"}
sourceDescriptions:
  - {name: store, url: ./store.openapi.yaml, type: openapi}
  - {name: petstore, url: ./petstore.openapi.yaml, type: openapi}
  - {name: unused, url: ./petstore.openapi.yaml, type: openapi}
workflows:
  - workflowId: w
    steps:
      - {stepId: login, operationId: $sourceDescriptions.petstore.loginUser}
      - stepId: find
        operationId: $sourceDescriptions.petstore.findPetsByStatus
        parameters: [{name: status, in: query, value: sold}]
      - {stepId: add, operationId: $sourceDescriptions.petstore.addPet}
      - stepId: get
        operationId: $sourceDescriptions.store.getOrder
        parameters: [{name: id, in: path, value: o1}]
`)
	w := compile(t, doc, "w")
	got := w.Requirements()
	want := []engine.Requirement{
		{Source: "petstore", Type: engine.SourceOpenAPI, Security: []engine.SecurityScheme{
			{Key: "api_key", Type: "apiKey", In: "header", Name: "api_key"},
			{Key: "petstore_auth", Type: "oauth2", Scopes: []string{"read:pets", "write:pets"}},
		}},
		{Source: "store", Type: engine.SourceOpenAPI, Security: []engine.SecurityScheme{
			{Key: "bearer", Type: "http", Scheme: "bearer", BearerFormat: "JWT"},
			{Key: "mtls", Type: "mutualTLS"},
		}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("requirements:\n got %+v\nwant %+v", got, want)
	}

	got[0].Security[0].Key = "mutated"
	got[0].Security[1].Scopes[0] = "mutated"
	if again := w.Requirements(); !reflect.DeepEqual(again, want) {
		t.Errorf("Requirements shares state with its caller: %+v", again)
	}
}

func TestRequirementsNoSecurity(t *testing.T) {
	t.Parallel()
	doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    steps:
      - {stepId: a, operationId: loginUser}
`)
	want := []engine.Requirement{{Source: "petstore", Type: engine.SourceOpenAPI}}
	if got := compile(t, doc, "w").Requirements(); !reflect.DeepEqual(got, want) {
		t.Errorf("requirements = %+v, want %+v", got, want)
	}
}

func TestCallSecurity(t *testing.T) {
	t.Parallel()
	apiKey := engine.SecurityScheme{Key: "api_key", Type: "apiKey", In: "header", Name: "api_key"}
	tests := []struct {
		operation, params string
		want              []engine.SecurityRequirement
	}{
		{"loginUser", "[]", nil},
		{"getPetById", "[{name: petId, in: path, value: 1}]", []engine.SecurityRequirement{{apiKey}}},
		{"findPetsByStatus", "[{name: status, in: query, value: sold}]", []engine.SecurityRequirement{
			{{Key: "petstore_auth", Type: "oauth2", Scopes: []string{"read:pets"}}},
			{apiKey},
		}},
		{"addPet", "[]", []engine.SecurityRequirement{{
			{Key: "petstore_auth", Type: "oauth2", Scopes: []string{"write:pets", "read:pets"}},
			apiKey,
		}}},
	}
	for _, tt := range tests {
		t.Run(tt.operation, func(t *testing.T) {
			doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: `+tt.operation+`
        parameters: `+tt.params+`
`)
			call := firstCall(t, compile(t, doc, "w"), nil)
			if !reflect.DeepEqual(call.Security, tt.want) {
				t.Errorf("security:\n got %+v\nwant %+v", call.Security, tt.want)
			}
		})
	}
}

func TestOperationResolution(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, target, params string
		want                 engine.Operation
	}{
		{
			"bare operationId",
			"operationId: getPetById",
			"[{name: petId, in: path, value: 1}]",
			engine.Operation{ID: "getPetById", Method: "GET", Path: "/pet/{petId}"},
		},
		{
			"qualified operationId",
			"operationId: $sourceDescriptions.petstore.addPet",
			"[]",
			engine.Operation{ID: "addPet", Method: "POST", Path: "/pet"},
		},
		{
			"operationPath",
			`operationPath: '{$sourceDescriptions.petstore.url}#/paths/~1pet/put'`,
			"[]",
			engine.Operation{ID: "updatePet", Method: "PUT", Path: "/pet"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    steps:
      - stepId: a
        `+tt.target+`
        parameters: `+tt.params+`
        requestBody:
          payload: {}
`)
			call := firstCall(t, compile(t, doc, "w"), nil)
			if call.Operation != tt.want || call.Source != "petstore" || call.Kind != engine.KindHTTP {
				t.Errorf("call = %+v, want operation %+v on petstore", call, tt.want)
			}
		})
	}
}

func TestParameterMerge(t *testing.T) {
	t.Parallel()
	doc := inlineDoc(t, head10+`components:
  parameters:
    page: {name: page, in: query, value: 1}
workflows:
  - workflowId: w
    inputs:
      type: object
      properties:
        trace: {type: string}
        missing: {type: string}
    parameters:
      - {name: X-Trace, in: header, value: $inputs.trace}
      - {name: status, in: query, value: sold}
      - {name: x-shared, in: header, value: wf}
      - {name: X-Absent, in: header, value: $inputs.missing}
    steps:
      - stepId: a
        operationId: findPetsByStatus
        parameters:
          - {name: status, in: query, value: available}
          - {name: X-Shared, in: header, value: step}
          - reference: $components.parameters.page
            value: 2
          - {name: limit, in: query, value: $inputs.missing}
`)
	call := firstCall(t, compile(t, doc, "w"), map[string]any{"trace": "t1"})
	want := []engine.Parameter{
		{Name: "status", In: "query", Value: "available"},
		{Name: "X-Shared", In: "header", Value: "step"},
		{Name: "page", In: "query", Value: json.Number("2")},
		{Name: "X-Trace", In: "header", Value: "t1"},
	}
	if !reflect.DeepEqual(call.Parameters, want) {
		t.Errorf("parameters:\n got %+v\nwant %+v", call.Parameters, want)
	}
}

// bomb is a flow mapping whose last entry expands to width^levels nodes through nested aliases.
func bomb(width, levels int) string {
	parts := []string{"l0: &l0 [" + strings.Repeat("x, ", width-1) + "x]"}
	for i := 1; i < levels; i++ {
		ref := fmt.Sprintf("*l%d", i-1)
		parts = append(parts, fmt.Sprintf("l%d: &l%d [%s%s]", i, i, strings.Repeat(ref+", ", width-1), ref))
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// TestCompileYAMLAliases loads documents without the library's validation,
// which expands aliases itself.
func TestCompileYAMLAliases(t *testing.T) {
	t.Parallel()
	payload := func(v string) string {
		return head10 + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: addPet
        requestBody:
          payload: ` + v + `
`
	}
	inputs := func(v string) string {
		return head10 + `workflows:
  - workflowId: w
    inputs: ` + v + `
    steps:
      - {stepId: a, operationId: loginUser}
`
	}
	billing := func(t *testing.T, src string) engine.Document {
		doc := loadDoc(t, "imports.arazzo.yaml")
		doc.Imports = map[string]engine.Document{"billing": unvalidatedDoc(t, src)}
		return doc
	}
	tests := []struct {
		name     string
		doc      func(*testing.T, string) engine.Document
		workflow string
		src      string
		finding  *engine.Finding // nil: compiles
		want     string          // substring of the error
	}{
		{"cycle in a payload", unvalidatedDoc, "w", payload("&x {name: *x}"), &engine.Finding{}, "root document: line"},
		{
			"cycle in an inputs schema",
			unvalidatedDoc,
			"w",
			inputs("&s {type: object, x-loop: *s}"),
			&engine.Finding{},
			"enclosing",
		},
		{
			"document expansion",
			unvalidatedDoc,
			"w",
			inputs("{type: object, x-bomb: " + bomb(10, 8) + "}"),
			&engine.Finding{},
			"1000000",
		},
		{
			"cycle in an import",
			billing,
			"checkout",
			inputs("&s {type: object, x-loop: *s}"),
			&engine.Finding{},
			`imported document "billing"`,
		},
		{
			"payload expansion", unvalidatedDoc, "w", payload(bomb(10, 5)),
			&engine.Finding{Workflow: "w", Step: "a", Field: "requestBody.payload"}, "100000",
		},
		{
			"inputs expansion", unvalidatedDoc, "w", inputs("{type: object, x-bomb: " + bomb(10, 5) + "}"),
			&engine.Finding{Workflow: "w", Field: "inputs"}, "100000",
		},
		{"payload reuse", unvalidatedDoc, "w", payload("{a: &n {k: 1}, b: *n, c: [*n, *n]}"), nil, ""},
		{
			"inputs reuse",
			unvalidatedDoc,
			"w",
			inputs("{type: object, properties: {a: &str {type: string}, b: *str}}"),
			nil,
			"",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := tt.doc(t, tt.src)
			done := make(chan error, 1)
			go func() {
				_, err := engine.Compile(context.Background(), doc, tt.workflow, testConfig)
				done <- err
			}()
			var err error
			select {
			case err = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("Compile did not return within 5s")
			}
			if tt.finding == nil {
				if err != nil {
					t.Fatalf("Compile: %v", err)
				}
				return
			}
			var ce *engine.CompileError
			if !errors.As(err, &ce) || !hasFinding(ce, *tt.finding) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want finding at %+v mentioning %q", err, *tt.finding, tt.want)
			}
		})
	}
}

// TestCompileNodeBudget: a value reused by many steps is converted for each,
// within one budget per Compile call. It measures the process's allocations,
// so it runs alone, before the parallel tests.
func TestCompileNodeBudget(t *testing.T) {
	doc := func(params []string, steps int) string {
		var b strings.Builder
		b.WriteString(head10 + "workflows:\n  - workflowId: w\n    parameters:\n")
		for _, p := range params {
			b.WriteString("      - " + p + "\n")
		}
		b.WriteString("    steps:\n")
		for i := range steps {
			fmt.Fprintf(&b, "      - {stepId: s%d, operationId: loginUser}\n", i)
		}
		return b.String()
	}
	tests := []struct {
		name string
		src  string
		fail bool
	}{
		// 9^5 nodes: under the document and per-value caps.
		{"inherited bomb", doc([]string{"{name: p, in: query, value: " + bomb(9, 5) + "}"}, 600), true},
		{"many small inherited parameters", doc([]string{
			"{name: a, in: query, value: {x: [1, 2, 3]}}",
			"{name: b, in: header, value: v}",
			"{name: c, in: query, value: [x, y]}",
		}, 300), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := inlineDoc(t, tt.src)
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			done := make(chan error, 1)
			go func() {
				_, err := engine.Compile(context.Background(), d, "w", testConfig)
				done <- err
			}()
			var err error
			select {
			case err = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("Compile did not return within 10s")
			}
			runtime.ReadMemStats(&after)
			if !tt.fail {
				if err != nil {
					t.Fatalf("Compile: %v", err)
				}
				return
			}
			var ce *engine.CompileError
			if !errors.As(err, &ce) || len(ce.Findings) != 1 || !strings.Contains(err.Error(), "1000000") {
				t.Fatalf("err = %v, want one finding on the node budget", err)
			}
			if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 1<<30 {
				t.Errorf("Compile allocated %d MiB", alloc>>20)
			}
		})
	}
}

func TestCompileYAMLAliasValues(t *testing.T) {
	t.Parallel()
	doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    inputs: {type: object, properties: {a: &str {type: string}, b: *str}}
    steps:
      - stepId: a
        operationId: addPet
        requestBody:
          payload: {a: &n {k: 1}, b: *n}
`)
	w := compile(t, doc, "w")
	call := firstCall(t, w, map[string]any{"a": "x", "b": "y"})
	want := map[string]any{"a": map[string]any{"k": json.Number("1")}, "b": map[string]any{"k": json.Number("1")}}
	if !reflect.DeepEqual(call.Body.Payload, want) {
		t.Errorf("payload = %#v, want %#v", call.Body.Payload, want)
	}
	var ie *engine.InputError
	if _, err := w.Start(map[string]any{"b": json.Number("1")}); !errors.As(err, &ie) {
		t.Errorf("Start with non-string b = %v, want *InputError", err)
	}
}

func TestStepTimeout(t *testing.T) {
	t.Parallel()
	tests := []struct {
		ms   string
		want time.Duration
	}{
		{"100", 100 * time.Millisecond},
		{"9223372036854", 9223372036854 * time.Millisecond},
		{"9223372036855", math.MaxInt64},
		{"9223372036854775807", math.MaxInt64},
	}
	for _, tt := range tests {
		t.Run(tt.ms, func(t *testing.T) {
			doc := inlineDoc(t, head11+`workflows:
  - workflowId: w
    steps:
      - {stepId: a, operationId: loginUser, timeout: `+tt.ms+`}
`)
			if got := firstCall(t, compile(t, doc, "w"), nil).Timeout; got != tt.want {
				t.Errorf("timeout = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestContentType(t *testing.T) {
	t.Parallel()
	tests := []struct {
		operation, contentType, want string
	}{
		{"placeOrder", "", "application/vnd.order+json"},
		{"addPet", "", "application/json"},
		{"updatePet", "", "application/x-www-form-urlencoded"},
		{"postInventory", "", "application/json"},
		{"updatePet", "text/plain", "text/plain"},
	}
	for _, tt := range tests {
		t.Run(tt.operation+" "+tt.contentType, func(t *testing.T) {
			ct := ""
			if tt.contentType != "" {
				ct = "contentType: " + tt.contentType
			}
			doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: `+tt.operation+`
        requestBody:
          `+ct+`
          payload: {n: 1}
`)
			call := firstCall(t, compile(t, doc, "w"), nil)
			if call.Body == nil || call.Body.ContentType != tt.want {
				t.Fatalf("body = %+v, want content type %q", call.Body, tt.want)
			}
			if !reflect.DeepEqual(call.Body.Payload, map[string]any{"n": json.Number("1")}) {
				t.Errorf("payload = %#v", call.Body.Payload)
			}
		})
	}
}
