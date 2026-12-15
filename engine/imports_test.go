package engine_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bckground/go-arazzo/engine"
	"github.com/speakeasy-api/openapi/arazzo"
)

// importResults answers the dependencies and login of checkout.
var importResults = []engine.Result{jsonResult(200, `{}`), jsonResult(200, `{}`), jsonResult(200, `{}`)}

func TestImports(t *testing.T) {
	t.Parallel()
	type call struct{ workflow, step, source, op string }
	deps := []call{
		{"setup", "s", "petstore", "loginUser"},
		{"billing/setup", "s", "billing/petstore", "getOrder"},
		{"checkout", "login", "petstore", "loginUser"},
	}
	charge := []call{
		{"billing/tax/compute", "c", "billing/tax/petstore", "findPetsByStatus"},
		{"billing/charge", "order", "billing/petstore", "getOrder"},
	}
	refund := call{"billing/refund", "r", "billing/petstore", "getOrder"}
	tests := []struct {
		name     string
		workflow string
		results  []engine.Result
		calls    []call
		outputs  map[string]any
		failure  *engine.Failure
	}{
		{
			name:     "across two levels",
			workflow: "checkout",
			results: append(
				slices.Clone(importResults),
				jsonResult(200, `[{"rate": "r7"}]`),
				jsonResult(200, `{"id": "o9"}`),
			),
			calls: slices.Concat(deps, charge),
			outputs: map[string]any{
				"receipt":    "o9",
				"who":        "./petstore.openapi.yaml",
				"billingWho": "./store.openapi.yaml",
			},
		},
		{
			name:     "imported failure, goto an imported workflow",
			workflow: "checkout",
			results: append(
				slices.Clone(importResults),
				jsonResult(200, `[{"rate": "r7"}]`),
				jsonResult(500, `{}`),
				jsonResult(200, `{}`),
			),
			calls:   slices.Concat(deps, charge, []call{refund}),
			outputs: map[string]any{"refunded": json.Number("200")},
		},
		{
			name: "failure in an imported workflow", workflow: "checkout",
			results: append(slices.Clone(importResults), engine.Result{Err: "down"}, jsonResult(500, `{}`)),
			calls:   slices.Concat(deps, charge[:1], []call{refund}),
			failure: &engine.Failure{Workflow: "billing/refund", Step: "r", Kind: engine.FailureCriteria},
		},
		{
			name: "imported step dependency of a workflow with the same ID", workflow: "orphan",
			results: []engine.Result{jsonResult(200, `{}`)},
			calls:   deps[:1],
			failure: &engine.Failure{Workflow: "orphan", Step: "o", Kind: engine.FailureDependency},
		},
	}
	w := map[string]*engine.Workflow{}
	doc := loadDoc(t, "imports.arazzo.yaml")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if w[tt.workflow] == nil {
				w[tt.workflow] = compile(t, doc, tt.workflow)
			}
			calls, out := drive(t, start(t, w[tt.workflow], nil), tt.results...)
			var got []call
			for _, c := range calls {
				got = append(got, call{c.Workflow, c.Step, c.Source, c.Operation.ID})
			}
			if !reflect.DeepEqual(got, tt.calls) {
				t.Errorf("calls:\n got %v\nwant %v", got, tt.calls)
			}
			checkOutcome(t, out, tt.outputs, tt.failure)
		})
	}
}

func TestImportRequirements(t *testing.T) {
	t.Parallel()
	got := compile(t, loadDoc(t, "imports.arazzo.yaml"), "checkout").Requirements()
	want := []engine.Requirement{
		{Source: "billing/petstore", Type: engine.SourceOpenAPI, Security: []engine.SecurityScheme{
			{Key: "bearer", Type: "http", Scheme: "bearer", BearerFormat: "JWT"},
			{Key: "mtls", Type: "mutualTLS"},
		}},
		{Source: "billing/tax/petstore", Type: engine.SourceOpenAPI, Security: []engine.SecurityScheme{
			{Key: "api_key", Type: "apiKey", In: "header", Name: "api_key"},
			{Key: "petstore_auth", Type: "oauth2", Scopes: []string{"read:pets"}},
		}},
		{Source: "petstore", Type: engine.SourceOpenAPI},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("requirements:\n got %+v\nwant %+v", got, want)
	}
	only := []engine.Requirement{{Source: "petstore", Type: engine.SourceOpenAPI}}
	if got := compile(t, loadDoc(t, "imports.arazzo.yaml"), "setup").Requirements(); !reflect.DeepEqual(got, only) {
		t.Errorf("requirements of setup = %+v, want %+v", got, only)
	}
}

// withoutImport loads imports.arazzo.yaml without the document imported at path.
func withoutImport(t *testing.T, path ...string) engine.Document {
	t.Helper()
	var drop func(engine.Document, []string) engine.Document
	drop = func(d engine.Document, path []string) engine.Document {
		imports := map[string]engine.Document{}
		for name, sub := range d.Imports {
			switch {
			case name != path[0]:
				imports[name] = sub
			case len(path) > 1:
				imports[name] = drop(sub, path[1:])
			}
		}
		d.Imports = imports
		return d
	}
	return drop(loadDoc(t, "imports.arazzo.yaml"), path)
}

// writeDocs writes files to a new directory and loads main from there.
func writeDocs(t *testing.T, main string, files map[string]string) engine.Document {
	t.Helper()
	dir := t.TempDir()
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"petstore.openapi.yaml", "store.openapi.yaml"} {
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return parseDoc(t, filepath.Join(dir, main), strings.NewReader(files[main]))
}

const importHead = head11 + `  - {name: lib, url: ./lib.arazzo.yaml, type: arazzo}
`

func TestImportErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		doc      func(t *testing.T) engine.Document
		workflow string
		want     string
		finding  engine.Finding
	}{
		{
			name: "missing import", workflow: "checkout",
			doc:     func(t *testing.T) engine.Document { return withoutImport(t, "billing") },
			want:    `"billing"`,
			finding: engine.Finding{Workflow: "checkout", Field: "dependsOn[1]"},
		},
		{
			name: "missing import, step", workflow: "checkout",
			doc:     func(t *testing.T) engine.Document { return withoutImport(t, "billing") },
			want:    `"billing"`,
			finding: engine.Finding{Workflow: "checkout", Step: "pay", Field: "workflowId"},
		},
		{
			name: "missing import, action target", workflow: "checkout",
			doc:     func(t *testing.T) engine.Document { return withoutImport(t, "billing") },
			want:    `"billing"`,
			finding: engine.Finding{Workflow: "checkout", Step: "pay", Field: "onFailure[0].workflowId"},
		},
		{
			name: "missing import, step dependsOn", workflow: "orphan",
			doc:     func(t *testing.T) engine.Document { return withoutImport(t, "billing") },
			want:    `"billing"`,
			finding: engine.Finding{Workflow: "orphan", Step: "o", Field: "dependsOn[0]"},
		},
		{
			name: "missing nested import", workflow: "checkout",
			doc:     func(t *testing.T) engine.Document { return withoutImport(t, "billing", "tax") },
			want:    `"billing/tax"`,
			finding: engine.Finding{Workflow: "billing/charge", Step: "rate", Field: "workflowId"},
		},
		{
			name: "invalid imported document", workflow: "w",
			doc: func(t *testing.T) engine.Document {
				return writeDocs(t, "main.arazzo.yaml", map[string]string{
					"main.arazzo.yaml": importHead + `workflows:
  - workflowId: w
    steps:
      - {stepId: a, workflowId: $sourceDescriptions.lib.v}
`,
					"lib.arazzo.yaml": head10 + `workflows:
  - workflowId: v
    steps:
      - stepId: b
        operationId: loginUser
        operationPath: '{$sourceDescriptions.petstore.url}#/paths/~1user~1login/get'
`,
				})
			},
			want: "lib: ",
		},
		{
			name: "1.1 feature in an imported 1.0 document", workflow: "w",
			doc: func(t *testing.T) engine.Document {
				return writeDocs(t, "main.arazzo.yaml", map[string]string{
					"main.arazzo.yaml": importHead + `workflows:
  - workflowId: w
    steps:
      - {stepId: a, workflowId: $sourceDescriptions.lib.v}
`,
					"lib.arazzo.yaml": head10 + `workflows:
  - workflowId: v
    steps:
      - stepId: b
        operationId: loginUser
        outputs:
          token: {context: $response.body, selector: $.token, type: jsonpath}
`,
				})
			},
			want: "selector object requires Arazzo 1.1",
		},
		{
			name: "same qualified workflow ID", workflow: "w",
			doc: func(t *testing.T) engine.Document {
				return writeDocs(t, "main.arazzo.yaml", map[string]string{
					"main.arazzo.yaml": importHead + `workflows:
  - workflowId: w
    dependsOn: [lib/v, $sourceDescriptions.lib.v]
    steps:
      - {stepId: a, operationId: loginUser}
  - workflowId: lib/v
    steps:
      - {stepId: b, operationId: loginUser}
`,
					"lib.arazzo.yaml": head10 + `workflows:
  - workflowId: v
    steps:
      - {stepId: c, operationId: loginUser}
`,
				})
			},
			want:    `"lib/v"`,
			finding: engine.Finding{Workflow: "w", Field: "dependsOn[1]"},
		},
		{
			name: "same client key", workflow: "w",
			doc: func(t *testing.T) engine.Document {
				return writeDocs(t, "main.arazzo.yaml", map[string]string{
					"main.arazzo.yaml": `arazzo: 1.1.0
info: {title: t, version: "1"}
sourceDescriptions:
  - {name: lib/petstore, url: ./petstore.openapi.yaml, type: openapi}
  - {name: lib, url: ./lib.arazzo.yaml, type: arazzo}
workflows:
  - workflowId: w
    steps:
      - {stepId: a, workflowId: $sourceDescriptions.lib.v}
      - {stepId: b, operationId: loginUser}
`,
					"lib.arazzo.yaml": head10 + `workflows:
  - workflowId: v
    steps:
      - {stepId: c, operationId: loginUser}
`,
				})
			},
			want:    `"lib/petstore"`,
			finding: engine.Finding{Workflow: "lib/v", Step: "c"},
		},
		{
			name: "workflow of a source description that is not arazzo", workflow: "w",
			doc: func(t *testing.T) engine.Document {
				return inlineDoc(t, head11+`  - {name: gone, url: ./missing.openapi.yaml, type: openapi}
workflows:
  - workflowId: w
    steps:
      - {stepId: a, workflowId: $sourceDescriptions.gone.v}
`)
			},
			want:    "not an arazzo source description",
			finding: engine.Finding{Workflow: "w", Step: "a", Field: "workflowId"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := engine.Compile(context.Background(), tt.doc(t), tt.workflow, testConfig)
			var ce *engine.CompileError
			if !errors.As(err, &ce) {
				t.Fatalf("err = %v, want *CompileError", err)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %q, want it to contain %q", err, tt.want)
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

// cyclicImports loads two documents that import each other and whose
// workflows reference each other, sharing one Imports map each, as a loader
// memoising by URL would.
func cyclicImports(t *testing.T) engine.Document {
	t.Helper()
	a := writeDocs(t, "a.arazzo.yaml", map[string]string{
		"a.arazzo.yaml": head11 + `  - {name: b, url: ./b.arazzo.yaml, type: arazzo}
workflows:
  - workflowId: w
    steps:
      - stepId: s
        operationId: loginUser
        onSuccess:
          - {name: away, type: goto, workflowId: $sourceDescriptions.b.v}
`,
		"b.arazzo.yaml": head11 + `  - {name: a, url: ./a.arazzo.yaml, type: arazzo}
workflows:
  - workflowId: v
    steps:
      - stepId: s
        operationId: loginUser
        onSuccess:
          - {name: back, type: goto, workflowId: $sourceDescriptions.a.w}
`,
	})
	b := a.Imports["b"]
	b.Imports = map[string]engine.Document{"a": a}
	a.Imports["b"] = b
	return a
}

func TestImportCycle(t *testing.T) {
	t.Parallel()
	doc := cyclicImports(t)
	done := make(chan error, 1)
	go func() {
		_, err := engine.Compile(context.Background(), doc, "w", testConfig)
		done <- err
	}()
	var err error
	select {
	case err = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Compile did not return")
	}
	var ce *engine.CompileError
	if !errors.As(err, &ce) || !strings.Contains(err.Error(), "import cycle: b -> a") {
		t.Fatalf("err = %v, want an import cycle finding", err)
	}
	if want := (engine.Finding{Workflow: "b/v", Step: "s", Field: "onSuccess[0].workflowId"}); !hasFinding(ce, want) {
		t.Errorf("no finding at b/v/s/onSuccess[0].workflowId in %+v", ce.Findings)
	}
}

func TestCompileCancelled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := engine.Compile(
		ctx,
		loadDoc(t, "imports.arazzo.yaml"),
		"checkout",
		testConfig,
	); !errors.Is(
		err,
		context.Canceled,
	) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

// TestImportVersions: a 1.0 document imported by a 1.1 one imports a 1.1
// document, whose 1.1 Selector Object output feeds the 1.0 caller.
func TestImportVersions(t *testing.T) {
	t.Parallel()
	for file, want := range map[string]string{
		"imports.arazzo.yaml": "1.1", "billing.arazzo.yaml": "1.0", "tax.arazzo.yaml": "1.1",
	} {
		data, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			t.Fatal(err)
		}
		a, _, err := arazzo.Unmarshal(context.Background(), bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(a.Arazzo, want) {
			t.Fatalf("%s: version %s, want %s", file, a.Arazzo, want)
		}
	}
	doc := loadDoc(t, "imports.arazzo.yaml")
	results := append(slices.Clone(importResults), jsonResult(200, `[{"rate": "r7"}]`), jsonResult(200, `{"id": "o9"}`))
	calls, _ := drive(t, start(t, compile(t, doc, "checkout"), nil), results...)
	want := []engine.Parameter{{Name: "id", In: "path", Value: "r7"}}
	if got := calls[len(calls)-1].Parameters; !reflect.DeepEqual(got, want) {
		t.Errorf("parameters = %+v, want %+v", got, want)
	}
}

func TestImportsUnreachable(t *testing.T) {
	t.Parallel()
	// An import only unreachable workflows reference is neither needed nor checked.
	compile(t, withoutImport(t, "billing"), "setup")
}

func TestFingerprintCoversImports(t *testing.T) {
	t.Parallel()
	files := map[string]string{}
	for _, name := range []string{"imports.arazzo.yaml", "billing.arazzo.yaml", "tax.arazzo.yaml"} {
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		files[name] = string(data)
	}
	b := snapshot(t, start(t, compile(t, writeDocs(t, "imports.arazzo.yaml", files), "checkout"), nil))
	restore(t, compile(t, writeDocs(t, "imports.arazzo.yaml", files), "checkout"), b)
	files["tax.arazzo.yaml"] = strings.Replace(files["tax.arazzo.yaml"], "value: sold", "value: pending", 1)
	if _, err := compile(
		t,
		writeDocs(t, "imports.arazzo.yaml", files),
		"checkout",
	).Restore(b); !errors.Is(
		err,
		engine.ErrSnapshotMismatch,
	) {
		t.Errorf("Restore after editing a nested import = %v, want ErrSnapshotMismatch", err)
	}
}
