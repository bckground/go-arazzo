package engine_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bckground/go-arazzo/engine"
	"github.com/speakeasy-api/openapi/arazzo"
)

// TestCompileWhileCallerUsesDocument: a Document holds its own copy, so the
// caller may validate and marshal its parsed document while Compile runs.
func TestCompileWhileCallerUsesDocument(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join("testdata", "pet-1.0.arazzo.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	a, doc := newDoc(t, path, string(data), nil)
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 4 {
			a.Validate(ctx)
			if err := arazzo.Marshal(ctx, a, io.Discard); err != nil {
				t.Errorf("marshal: %v", err)
			}
		}
	})
	for range 4 {
		wg.Go(func() {
			if _, err := engine.Compile(ctx, doc, "loginUserAndRetrievePet", testConfig); err != nil {
				t.Errorf("compile: %v", err)
			}
		})
	}
	wg.Wait()
}

// TestNewDocumentSeesModelEdits: edits to the parsed model made before
// NewDocument count, though not yet written back to its YAML nodes.
func TestNewDocumentSeesModelEdits(t *testing.T) {
	t.Parallel()
	src := head10 + `workflows:
  - workflowId: w
    steps:
      - {stepId: a, operationId: loginUser}
`
	_, doc := newDoc(t, filepath.Join("testdata", "inline.arazzo.yaml"), src, func(a *arazzo.Arazzo) {
		a.Workflows[0].WorkflowID = "renamed"
	})
	compile(t, doc, "renamed")
}

// TestFindingsKeepLines: validation findings give lines of the document as
// written, blank lines and comments included.
func TestFindingsKeepLines(t *testing.T) {
	t.Parallel()
	src := head10 + `

# a comment

workflows:
  - workflowId: w
    steps:
      - stepId: a
`
	before, _, _ := strings.Cut(src, "- stepId: a")
	line := strings.Count(before, "\n") + 1
	_, err := engine.Compile(context.Background(), inlineDoc(t, src), "w", testConfig)
	var ce *engine.CompileError
	if !errors.As(err, &ce) {
		t.Fatalf("compile = %v, want a CompileError", err)
	}
	want := fmt.Sprintf("[%d:", line)
	for _, f := range ce.Findings {
		if strings.HasPrefix(f.Message, want) {
			return
		}
	}
	t.Errorf("findings = %+v, want one at line %d", ce.Findings, line)
}

// newDoc parses src as if read from path, applies edit, if set, to the parsed
// model, and makes a Document of it. It returns the parsed model too.
func newDoc(t *testing.T, path, src string, edit func(*arazzo.Arazzo)) (*arazzo.Arazzo, engine.Document) {
	t.Helper()
	ctx := context.Background()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := arazzo.Unmarshal(ctx, strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(a)
	}
	sources, _ := arazzo.LoadSourceDescriptions(ctx, a, arazzo.LoadSourcesOptions{DocumentLocation: abs})
	doc, err := engine.NewDocument(ctx, a, sources)
	if err != nil {
		t.Fatal(err)
	}
	return a, doc
}
