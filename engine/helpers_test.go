package engine_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bckground/go-arazzo/engine"
	"github.com/speakeasy-api/openapi/arazzo"
)

var testConfig = engine.Config{MaxRetryDelay: time.Minute}

// loadDoc loads testdata/<name> and its source descriptions.
func loadDoc(t *testing.T, name string) engine.Document {
	t.Helper()
	path := filepath.Join("testdata", name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return parseDoc(t, path, bytes.NewReader(data))
}

// inlineDoc parses src as if it were a file in testdata, so relative source URLs resolve there.
func inlineDoc(t *testing.T, src string) engine.Document {
	t.Helper()
	return parseDoc(t, filepath.Join("testdata", "inline.arazzo.yaml"), strings.NewReader(src))
}

// unvalidatedDoc parses src like inlineDoc, without imports, skipping the
// library's validation, which would expand its YAML aliases.
func unvalidatedDoc(t *testing.T, src string) engine.Document {
	t.Helper()
	ctx := context.Background()
	abs, err := filepath.Abs(filepath.Join("testdata", "inline.arazzo.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := arazzo.Unmarshal(ctx, strings.NewReader(src), arazzo.WithSkipValidation())
	if err != nil {
		t.Fatal(err)
	}
	sources, _ := arazzo.LoadSourceDescriptions(ctx, a, arazzo.LoadSourcesOptions{DocumentLocation: abs})
	return newDocument(t, a, sources)
}

// parseDoc parses the document at path from r with its source descriptions
// and, from disk, one Imports entry per loaded arazzo source description,
// recursively. A document already on the import path is not imported again,
// so the tree is finite.
func parseDoc(t *testing.T, path string, r io.Reader) engine.Document {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	return parseTree(t, abs, r, nil)
}

func parseTree(t *testing.T, abs string, r io.Reader, ancestors []string) engine.Document {
	t.Helper()
	ctx := context.Background()
	a, _, err := arazzo.Unmarshal(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	sources, _ := arazzo.LoadSourceDescriptions(ctx, a, arazzo.LoadSourcesOptions{DocumentLocation: abs})
	doc := newDocument(t, a, sources)
	ancestors = append(slices.Clone(ancestors), abs)
	for _, sd := range a.SourceDescriptions {
		loaded := sources.Get(sd.Name)
		if loaded == nil || loaded.Arazzo == nil || slices.Contains(ancestors, loaded.Location) {
			continue
		}
		data, err := os.ReadFile(loaded.Location)
		if err != nil {
			t.Fatal(err)
		}
		if doc.Imports == nil {
			doc.Imports = map[string]engine.Document{}
		}
		doc.Imports[sd.Name] = parseTree(t, loaded.Location, bytes.NewReader(data), ancestors)
	}
	return doc
}

func compile(t *testing.T, doc engine.Document, workflowID string) *engine.Workflow {
	t.Helper()
	w, err := engine.Compile(context.Background(), doc, workflowID, testConfig)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	return w
}

func start(t *testing.T, w *engine.Workflow, inputs map[string]any) *engine.Machine {
	t.Helper()
	m, err := w.Start(inputs)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	return m
}

// drive answers each pending call with the next result until the machine finishes.
func drive(t *testing.T, m *engine.Machine, results ...engine.Result) ([]engine.Call, engine.Outcome) {
	t.Helper()
	var calls []engine.Call
	for {
		if out, ok := m.Outcome(); ok {
			if len(results) > 0 {
				t.Fatalf("finished with %d unused results", len(results))
			}
			return calls, out
		}
		pending := m.Pending()
		if len(pending) != 1 {
			t.Fatalf("pending = %d effects, want 1", len(pending))
		}
		call, ok := pending[0].(engine.Call)
		if !ok {
			t.Fatalf("pending %T, want Call", pending[0])
		}
		calls = append(calls, call)
		if len(results) == 0 {
			t.Fatalf("no result left for call %d (%s)", call.Seq, call.Step)
		}
		if err := m.Deliver(call.Seq, results[0]); err != nil {
			t.Fatalf("deliver %d: %v", call.Seq, err)
		}
		results = results[1:]
	}
}

// driveEffects answers each pending call with the next result and wakes each
// pending sleep, until the machine finishes. It returns every effect seen.
func driveEffects(t *testing.T, m *engine.Machine, results ...engine.Result) ([]engine.Effect, engine.Outcome) {
	t.Helper()
	var effects []engine.Effect
	for {
		if out, ok := m.Outcome(); ok {
			if len(results) > 0 {
				t.Fatalf("finished with %d unused results", len(results))
			}
			return effects, out
		}
		pending := m.Pending()
		if len(pending) != 1 {
			t.Fatalf("pending = %d effects, want 1", len(pending))
		}
		effects = append(effects, pending[0])
		switch e := pending[0].(type) {
		case engine.Sleep:
			if err := m.Wake(e.Seq); err != nil {
				t.Fatalf("wake %d: %v", e.Seq, err)
			}
		case engine.Call:
			if len(results) == 0 {
				t.Fatalf("no result left for call %d (%s)", e.Seq, e.Step)
			}
			if err := m.Deliver(e.Seq, results[0]); err != nil {
				t.Fatalf("deliver %d: %v", e.Seq, err)
			}
			results = results[1:]
		}
	}
}

// trace renders effects as "workflow/step#attempt" for calls and "sleep <d>" for sleeps.
func trace(effects []engine.Effect) []string {
	out := make([]string, len(effects))
	for i, e := range effects {
		switch e := e.(type) {
		case engine.Call:
			out[i] = fmt.Sprintf("%s/%s#%d", e.Workflow, e.Step, e.Attempt)
		case engine.Sleep:
			out[i] = fmt.Sprintf("sleep %v", e.Duration)
		}
	}
	return out
}

// firstCall starts w and returns its first pending call.
func firstCall(t *testing.T, w *engine.Workflow, inputs map[string]any) engine.Call {
	t.Helper()
	pending := start(t, w, inputs).Pending()
	if len(pending) == 0 {
		t.Fatal("nothing pending")
	}
	return pending[0].(engine.Call)
}

func newDocument(t *testing.T, a *arazzo.Arazzo, sources *arazzo.SourceDocuments) engine.Document {
	t.Helper()
	doc, err := engine.NewDocument(context.Background(), a, sources)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}
