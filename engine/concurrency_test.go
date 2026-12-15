package engine_test

import (
	"context"
	"reflect"
	"sync"
	"testing"

	"github.com/bckground/go-arazzo/engine"
)

func TestCompileConcurrently(t *testing.T) {
	t.Parallel()
	doc := loadDoc(t, "imports.arazzo.yaml")
	ids := []string{"checkout", "setup", "orphan", "local"}
	want := map[string][]engine.Requirement{}
	for _, id := range ids {
		want[id] = compile(t, doc, id).Requirements()
	}
	var wg sync.WaitGroup
	for i := range 4 * len(ids) {
		id := ids[i%len(ids)]
		wg.Go(func() {
			w, err := engine.Compile(context.Background(), doc, id, testConfig)
			if err != nil {
				t.Errorf("compile %s: %v", id, err)
				return
			}
			if got := w.Requirements(); !reflect.DeepEqual(got, want[id]) {
				t.Errorf("requirements of %s = %+v, want %+v", id, got, want[id])
			}
		})
	}
	wg.Wait()
}

// TestRunWhileCompiling runs machines of a compiled workflow while other
// goroutines compile the same document.
func TestRunWhileCompiling(t *testing.T) {
	t.Parallel()
	doc := loadDoc(t, "imports.arazzo.yaml")
	w := compile(t, doc, "setup")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := engine.Compile(context.Background(), doc, "checkout", testConfig); err != nil {
				t.Errorf("compile: %v", err)
			}
		})
		wg.Go(func() {
			m, err := w.Start(nil)
			if err != nil {
				t.Errorf("start: %v", err)
				return
			}
			snap, err := m.Snapshot()
			if err != nil {
				t.Errorf("snapshot: %v", err)
				return
			}
			if m, err = w.Restore(snap); err != nil {
				t.Errorf("restore: %v", err)
				return
			}
			if err := m.Deliver(m.Pending()[0].Sequence(), jsonResult(200, `{}`)); err != nil {
				t.Errorf("deliver: %v", err)
				return
			}
			out, ok := m.Outcome()
			if !ok || out.Failure != nil || out.Outputs["who"] == nil {
				t.Errorf("outcome = %+v, %v", out, ok)
			}
		})
	}
	wg.Wait()
}
