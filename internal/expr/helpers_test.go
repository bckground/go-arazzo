package expr

import (
	"encoding/json"
	"reflect"
	"strconv"
	"testing"
)

func num(s string) json.Number { return json.Number(s) }

func testScope() *Scope {
	code := 200
	big := map[string]any{}
	for i := range 20 {
		big["k"+strconv.Itoa(i)] = num(strconv.Itoa(i))
	}
	return &Scope{
		Inputs: map[string]any{
			"name": "Ada",
			"id":   "7",
			"n":    num("3"),
			"obj":  map[string]any{"a": "x", "list": []any{num("1"), num("2")}},
			"a.b":  "dotted",
			"a":    map[string]any{"b": "nested", "c": "other"},
			"big":  big,
			"flag": true,
			"huge": num("1e1000001"),
			"nil":  nil,
		},
		Steps: map[string]map[string]any{
			"s1": {"token": "tok", "obj": map[string]any{"a": "sa"}},
			"s2": {"x": num("1")},
		},
		Outputs: map[string]any{"out": "o1"},
		Workflows: map[string]WorkflowIO{
			"w": {Inputs: map[string]any{"i": "wi"}, Outputs: map[string]any{"r": "wr"}},
		},
		Sources: map[string]map[string]any{"api": {"url": "https://x.test/api.json"}},
		Self:    "https://x.test/arazzo.yaml",
		URL:     "https://x.test/pets",
		Method:  "GET",

		StatusCode: &code,
		Request: &Message{
			Header: map[string][]string{"X-Id": {"abc", "def"}},
			Query:  map[string]any{"q": "term"},
			Path:   map[string]any{"id": num("9")},
			Body:   map[string]any{"in": "req"},
		},
		Response: &Message{
			Header: map[string][]string{"Content-Type": {"application/json"}},
			Body: map[string]any{
				"items": []any{map[string]any{"id": "7"}},
				"count": num("2"),
				"ok":    true,
				"name":  "Widget",
				"huge":  num("1e1000001"),
				"nums":  []any{num("1"), num("2"), num("3")},
			},
		},
		Message: &Message{
			Header: map[string][]string{"K": {"v"}},
			Body:   map[string]any{"a": "m"},
		},
	}
}

func assertEqual(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v, want %#v", got, want)
	}
}
