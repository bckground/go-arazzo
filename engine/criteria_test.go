package engine_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/bckground/go-arazzo/engine"
)

func TestRegexAndJSONPathCriteria(t *testing.T) {
	t.Parallel()
	ok := jsonResult(200, `{"items": [{"ok": false}, {"ok": true}]}`)
	ok.Headers = map[string][]string{"X-Id": {"ok-42"}}
	badID := ok
	badID.Headers = map[string][]string{"X-Id": {"nope-42"}}
	noMatch := jsonResult(200, `{"items": [{"ok": false}]}`)
	noMatch.Headers = ok.Headers
	tests := []struct {
		name    string
		result  engine.Result
		failure *engine.Failure
	}{
		{"both pass", ok, nil},
		{
			"regex fails",
			badID,
			&engine.Failure{Workflow: "match", Step: "add", Kind: engine.FailureCriteria, Message: "^ok-"},
		},
		{
			"jsonpath fails",
			noMatch,
			&engine.Failure{Workflow: "match", Step: "add", Kind: engine.FailureCriteria, Message: "$.items"},
		},
	}
	w := compile(t, loadDoc(t, "criteria.arazzo.yaml"), "match")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, out := driveEffects(t, start(t, w, map[string]any{"name": "rex"}), tt.result)
			checkOutcome(t, out, map[string]any{}, tt.failure)
		})
	}
}

func TestPayloadReplacements(t *testing.T) {
	t.Parallel()
	w := compile(t, loadDoc(t, "criteria.arazzo.yaml"), "match")
	call := firstCall(t, w, map[string]any{"name": "rex"})
	want := map[string]any{"name": "rex", "tags": []any{"x", "x"}, "meta": map[string]any{"owner": "rex!"}}
	if call.Body == nil || !reflect.DeepEqual(call.Body.Payload, want) {
		t.Errorf("payload = %#v, want %#v", call.Body, want)
	}
}

func TestPayloadReplacementFailure(t *testing.T) {
	t.Parallel()
	w := compile(t, loadDoc(t, "criteria.arazzo.yaml"), "broken")
	effects, out := driveEffects(t, start(t, w, nil))
	if len(effects) != 0 {
		t.Errorf("effects = %v, want none", trace(effects))
	}
	checkOutcome(
		t,
		out,
		nil,
		&engine.Failure{Workflow: "broken", Step: "add", Kind: engine.FailureCall, Message: "/missing/deep"},
	)

	effects, out = driveEffects(t, start(t, w, map[string]any{"recover": true}), jsonResult(200, `{}`))
	if got, want := trace(effects), []string{"broken/login#1"}; !slices.Equal(got, want) {
		t.Errorf("effects = %v, want %v (failure actions apply)", got, want)
	}
	checkOutcome(t, out, map[string]any{}, nil)
}
