package expr

import (
	"errors"
	"testing"
)

func payload() any {
	return map[string]any{
		"a":     map[string]any{"b": "old"},
		"list":  []any{"x", "y"},
		"items": []any{map[string]any{"id": "1"}, map[string]any{"id": "2"}},
	}
}

func TestReplacementApply(t *testing.T) {
	tests := []struct {
		name string
		spec ReplacementSpec
		want any
	}{
		{
			"pointer replace",
			ReplacementSpec{Target: "/a/b", Value: "new"},
			map[string]any{
				"a":     map[string]any{"b": "new"},
				"list":  []any{"x", "y"},
				"items": payload().(map[string]any)["items"],
			},
		},
		{
			"explicit pointer type",
			ReplacementSpec{Target: "/a/b", TargetSelectorType: "jsonpointer", Value: num("1")},
			map[string]any{
				"a":     map[string]any{"b": num("1")},
				"list":  []any{"x", "y"},
				"items": payload().(map[string]any)["items"],
			},
		},
		{
			"create final key",
			ReplacementSpec{Target: "/a/c", Value: "$inputs.name"},
			map[string]any{
				"a":     map[string]any{"b": "old", "c": "Ada"},
				"list":  []any{"x", "y"},
				"items": payload().(map[string]any)["items"],
			},
		},
		{
			"slice index",
			ReplacementSpec{Target: "/list/1", Value: true},
			map[string]any{
				"a":     map[string]any{"b": "old"},
				"list":  []any{"x", true},
				"items": payload().(map[string]any)["items"],
			},
		},
		{
			"escaped key",
			ReplacementSpec{Target: "/a~1b", Value: "v"},
			map[string]any{
				"a":     map[string]any{"b": "old"},
				"list":  []any{"x", "y"},
				"items": payload().(map[string]any)["items"],
				"a/b":   "v",
			},
		},
		{"root", ReplacementSpec{Target: "", Value: "{$inputs.name}!"}, "Ada!"},
		{
			"structure value",
			ReplacementSpec{Target: "/a", Value: map[string]any{"n": "$inputs.n"}},
			map[string]any{
				"a":     map[string]any{"n": num("3")},
				"list":  []any{"x", "y"},
				"items": payload().(map[string]any)["items"],
			},
		},
		{
			"jsonpath all",
			ReplacementSpec{Target: "$.items[*].id", TargetSelectorType: "jsonpath", Value: "z"},
			map[string]any{
				"a": map[string]any{"b": "old"}, "list": []any{"x", "y"},
				"items": []any{map[string]any{"id": "z"}, map[string]any{"id": "z"}},
			},
		},
		{
			"jsonpath filter",
			ReplacementSpec{Target: "$.items[?@.id == '2'].id", TargetSelectorType: "jsonpath", Value: num("9")},
			map[string]any{
				"a": map[string]any{"b": "old"}, "list": []any{"x", "y"},
				"items": []any{map[string]any{"id": "1"}, map[string]any{"id": num("9")}},
			},
		},
		{"jsonpath root", ReplacementSpec{Target: "$", TargetSelectorType: "jsonpath", Value: "r"}, "r"},
		{
			"jsonpath null value",
			ReplacementSpec{Target: "$.a.b", TargetSelectorType: "jsonpath", Value: nil},
			map[string]any{
				"a":     map[string]any{"b": nil},
				"list":  []any{"x", "y"},
				"items": payload().(map[string]any)["items"],
			},
		},
	}
	for _, v := range []Version{V10, V11} {
		for _, tt := range tests {
			t.Run(verName(v)+"/"+tt.name, func(t *testing.T) {
				r, err := ParseReplacement(tt.spec, v)
				if err != nil {
					t.Fatal(err)
				}
				in := payload()
				got, err := r.Apply(in, testScope())
				if err != nil {
					t.Fatal(err)
				}
				assertEqual(t, got, tt.want)
				assertEqual(t, in, payload())
			})
		}
	}
}

func TestReplacementApplyErrors(t *testing.T) {
	tests := []struct {
		name string
		spec ReplacementSpec
		in   any
	}{
		{"missing parent", ReplacementSpec{Target: "/x/y", Value: "v"}, payload()},
		{"missing parent deeper", ReplacementSpec{Target: "/a/x/y", Value: "v"}, payload()},
		{"index out of range", ReplacementSpec{Target: "/list/5", Value: "v"}, payload()},
		{"append token", ReplacementSpec{Target: "/list/-", Value: "v"}, payload()},
		{"bad index", ReplacementSpec{Target: "/list/x", Value: "v"}, payload()},
		{"through scalar", ReplacementSpec{Target: "/a/b/c", Value: "v"}, payload()},
		{"nil payload", ReplacementSpec{Target: "/a", Value: "v"}, nil},
		{"jsonpath no match", ReplacementSpec{Target: "$.nope", TargetSelectorType: "jsonpath", Value: "v"}, payload()},
		{"bad payload", ReplacementSpec{Target: "/a", Value: "v"}, make(chan int)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := ParseReplacement(tt.spec, V11)
			if err != nil {
				t.Fatal(err)
			}
			got, err := r.Apply(tt.in, testScope())
			if err == nil {
				t.Error("want error")
			}
			if got != nil {
				t.Errorf("result on error = %#v, want nil", got)
			}
		})
	}
}

func TestReplacementParseErrors(t *testing.T) {
	tests := []struct {
		name        string
		spec        ReplacementSpec
		unsupported bool
	}{
		{"bad pointer", ReplacementSpec{Target: "a/b", Value: "v"}, false},
		{"bad jsonpath", ReplacementSpec{Target: "$[?", TargetSelectorType: "jsonpath", Value: "v"}, false},
		{"xpath", ReplacementSpec{Target: "/a", TargetSelectorType: "xpath", Value: "v"}, true},
		{"unknown type", ReplacementSpec{Target: "/a", TargetSelectorType: "nope", Value: "v"}, false},
		{"bad value", ReplacementSpec{Target: "/a", Value: "{$bogus}"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseReplacement(tt.spec, V11)
			if err == nil {
				t.Fatal("want error")
			}
			if errors.Is(err, ErrUnsupported) != tt.unsupported {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestReplacementStepRefs(t *testing.T) {
	r, _ := ParseReplacement(
		ReplacementSpec{Target: "/a", Value: []any{"$steps.b.outputs.x", "$steps.a.outputs.x"}},
		V10,
	)
	assertEqual(t, r.StepRefs(), []string{"a", "b"})
	r, _ = ParseReplacement(ReplacementSpec{Target: "/a", Value: "v"}, V10)
	assertEqual(t, r.StepRefs(), []string(nil))
}
