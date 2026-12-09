package engine_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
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

func parseDoc(t *testing.T, path string, r io.Reader) engine.Document {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a, _, err := arazzo.Unmarshal(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	sources, _ := arazzo.LoadSourceDescriptions(ctx, a, arazzo.LoadSourcesOptions{DocumentLocation: abs})
	return engine.Document{Arazzo: a, Sources: sources}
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

// firstCall starts w and returns its first pending call.
func firstCall(t *testing.T, w *engine.Workflow, inputs map[string]any) engine.Call {
	t.Helper()
	pending := start(t, w, inputs).Pending()
	if len(pending) == 0 {
		t.Fatal("nothing pending")
	}
	return pending[0].(engine.Call)
}
