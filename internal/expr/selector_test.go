package expr

import (
	"errors"
	"testing"
)

func TestSelector(t *testing.T) {
	tests := []struct {
		name string
		spec SelectorSpec
		want any
	}{
		{"jsonpath one", SelectorSpec{Context: "$response.body", Selector: "$.items[*].id", Type: "jsonpath"}, "7"},
		{
			"jsonpath one number",
			SelectorSpec{Context: "$response.body", Selector: "$.count", Type: "jsonpath", TypeVersion: "rfc9535"},
			num("2"),
		},
		{
			"jsonpath many",
			SelectorSpec{Context: "$response.body", Selector: "$.nums[*]", Type: "jsonpath"},
			[]any{num("1"), num("2"), num("3")},
		},
		{
			"jsonpath filter many",
			SelectorSpec{Context: "$response.body", Selector: "$.nums[?@ >= 2]", Type: "jsonpath"},
			[]any{num("2"), num("3")},
		},
		{"jsonpath none", SelectorSpec{Context: "$response.body", Selector: "$.nope", Type: "jsonpath"}, nil},
		{
			"jsonpath structure",
			SelectorSpec{Context: "$response.body", Selector: "$.items[0]", Type: "jsonpath"},
			map[string]any{"id": "7"},
		},
		{"jsonpath nil context", SelectorSpec{Context: "$response.body#/nope", Selector: "$", Type: "jsonpath"}, nil},
		{"jsonpath null node", SelectorSpec{Context: "$inputs.nil", Selector: "$", Type: "jsonpath"}, nil},
		{"jsonpointer", SelectorSpec{Context: "$response.body", Selector: "/items/0/id", Type: "jsonpointer"}, "7"},
		{"jsonpointer missing", SelectorSpec{Context: "$response.body", Selector: "/nope", Type: "jsonpointer"}, nil},
		{"jsonpointer root", SelectorSpec{Context: "$statusCode", Selector: "", Type: "jsonpointer"}, num("200")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := ParseSelector(tt.spec, V11)
			if err != nil {
				t.Fatal(err)
			}
			assertEqual(t, s.Eval(testScope()), tt.want)
		})
	}
}

func TestSelectorNoSubstitution(t *testing.T) {
	s, err := ParseSelector(
		SelectorSpec{Context: "$response.body", Selector: "$.items[?@.id == '{$inputs.id}']", Type: "jsonpath"},
		V11,
	)
	if err != nil {
		t.Fatal(err)
	}
	assertEqual(t, s.Eval(testScope()), nil)
}

func TestSelectorStepRefs(t *testing.T) {
	s, _ := ParseSelector(SelectorSpec{Context: "$steps.b.outputs.o", Selector: "$", Type: "jsonpath"}, V11)
	assertEqual(t, s.StepRefs(), []string{"b"})
}

func TestSelectorErrors(t *testing.T) {
	tests := []struct {
		name        string
		spec        SelectorSpec
		unsupported bool
	}{
		{"xpath", SelectorSpec{Context: "$response.body", Selector: "/a", Type: "xpath"}, true},
		{
			"jsonpath draft",
			SelectorSpec{
				Context:     "$response.body",
				Selector:    "$",
				Type:        "jsonpath",
				TypeVersion: "draft-goessner-dispatch-jsonpath-00",
			},
			true,
		},
		{"unknown type", SelectorSpec{Context: "$response.body", Selector: "$", Type: "nope"}, false},
		{"empty type", SelectorSpec{Context: "$response.body", Selector: "$"}, false},
		{"bad context", SelectorSpec{Context: "nope", Selector: "$", Type: "jsonpath"}, false},
		{"bad jsonpath", SelectorSpec{Context: "$response.body", Selector: "$[?", Type: "jsonpath"}, false},
		{"bad pointer", SelectorSpec{Context: "$response.body", Selector: "a", Type: "jsonpointer"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseSelector(tt.spec, V11)
			if err == nil {
				t.Fatal("want error")
			}
			if errors.Is(err, ErrUnsupported) != tt.unsupported {
				t.Errorf("err = %v", err)
			}
		})
	}
}
