package engine_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/bckground/go-arazzo/engine"
)

var selectorInputs = map[string]any{"pet": map[string]any{"name": "rex", "status": "sold", "tag": "good"}}

func TestSelectorObjects(t *testing.T) {
	t.Parallel()
	w := compile(t, loadDoc(t, "selectors.arazzo.yaml"), "select")
	calls, out := drive(t, start(t, w, selectorInputs),
		jsonResult(200, `[{"name": "max", "owner": "ada"}, {"name": "other"}]`),
		jsonResult(200, `{}`),
	)
	wantParams := []engine.Parameter{
		{Name: "status", In: "query", Value: "sold"},
		{Name: "X-Pet", In: "header", Value: "rex"},
		{Name: "filter", In: "querystring", Value: "name=rex&limit=5"},
	}
	if !reflect.DeepEqual(calls[0].Parameters, wantParams) {
		t.Errorf("parameters:\n got %#v\nwant %#v", calls[0].Parameters, wantParams)
	}
	wantPayload := map[string]any{
		"name":  "max",
		"owner": "ada",
		"tags": []any{
			map[string]any{"id": json.Number("1"), "label": "a"},
			map[string]any{"id": json.Number("2"), "label": "good"},
		},
	}
	if calls[1].Body == nil || !reflect.DeepEqual(calls[1].Body.Payload, wantPayload) {
		t.Errorf("payload:\n got %#v\nwant %#v", calls[1].Body, wantPayload)
	}
	checkOutcome(t, out, map[string]any{}, nil)
}
