package expr

import "testing"

func TestParseValueEval(t *testing.T) {
	selObj := map[string]any{"context": "$response.body", "selector": "$.count", "type": "jsonpath"}
	tests := []struct {
		name string
		in   any
		ver  Version
		want any
	}{
		{"nil", nil, V10, nil},
		{"bool", true, V10, true},
		{"int", 5, V10, num("5")},
		{"number", num("1.50"), V11, num("1.50")},
		{"plain string", "hello", V10, "hello"},
		{"dollar prose", "$5 please", V10, "$5 please"},
		{"unclosed brace", "a {$inputs.name", V10, "a {$inputs.name"},
		{"whole expression typed", "$inputs.n", V10, num("3")},
		{"whole expression map", "$inputs.obj", V11, map[string]any{"a": "x", "list": []any{num("1"), num("2")}}},
		{"whole braced is embedding", "{$inputs.n}", V10, "3"},
		{"dollar number literal", "$5.00", V10, "$5.00"},
		{"unknown root literal", "$foo.bar", V11, "$foo.bar"},
		{"whole unresolved", "$inputs.nope", V10, nil},
		{"embed string", "hi {$inputs.name}!", V10, "hi Ada!"},
		{"embed number", "n={$inputs.n}", V11, "n=3"},
		{"embed bool", "{$inputs.flag}/x", V11, "true/x"},
		{"embed nil", "[{$inputs.nope}]", V11, "[]"},
		{"embed map sorted", "o={$inputs.obj}", V10, `o={"a":"x","list":[1,2]}`},
		{"embed slice", "l={$response.body#/nums}", V10, "l=[1,2,3]"},
		{"embed string unescaped", "{$inputs.html}!", V10, "<a&b>!"},
		{"embed two", "{$inputs.name}-{$steps.s1.outputs.token}", V10, "Ada-tok"},
		{"embed pointer", "{$inputs.obj#/a}-z", V11, "x-z"},
		{"list", []any{"$inputs.name", 1}, V10, []any{"Ada", num("1")}},
		{
			"map",
			map[string]any{"k": "{$inputs.name}!", "n": []any{"$inputs.n"}},
			V10,
			map[string]any{"k": "Ada!", "n": []any{num("3")}},
		},
		{"selector 1.1", selObj, V11, num("2")},
		{"selector with expression type object", map[string]any{
			"context": "$response.body", "selector": "$.count",
			"type": map[string]any{"type": "jsonpath", "version": "rfc9535"},
		}, V11, num("2")},
		{"jsonpointer selector with expression type object", map[string]any{
			"context":  "$response.body",
			"selector": "/count", "type": map[string]any{"type": "jsonpointer", "version": "rfc6901"},
		}, V11, num("2")},
		{
			"selector shape in 1.0 is a map", selObj, V10,
			map[string]any{"context": testScope().Response.Body, "selector": "$.count", "type": "jsonpath"},
		},
	}
	sc := testScope()
	sc.Inputs["html"] = "<a&b>"
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v, err := ParseValue(tt.in, tt.ver)
			if err != nil {
				t.Fatal(err)
			}
			assertEqual(t, v.Eval(sc), tt.want)
		})
	}
}

func TestParseValueEmbedHTMLInJSON(t *testing.T) {
	sc := &Scope{Inputs: map[string]any{"o": map[string]any{"k": "<&>"}}}
	v, _ := ParseValue("x{$inputs.o}", V10)
	assertEqual(t, v.Eval(sc), `x{"k":"<&>"}`)
}

func TestParseValueLiteralIsolation(t *testing.T) {
	v, _ := ParseValue(map[string]any{"a": []any{"x"}}, V10)
	first := v.Eval(&Scope{})
	first.(map[string]any)["a"].([]any)[0] = "mutated"
	assertEqual(t, v.Eval(&Scope{}), map[string]any{"a": []any{"x"}})
}

func TestParseValueErrors(t *testing.T) {
	for _, in := range []any{
		"{$bogus}",
		"$steps.login.output.token",
		"$response.body.count",
		"$self",
		"$inputs",
		"$components.parameters.p",
		"a {$inputs} b",
		"{$response.body.count}",
		map[string]any{"k": "{$bogus}"},
		[]any{"{$bogus}"},
		make(chan int),
	} {
		if _, err := ParseValue(in, V10); err == nil {
			t.Errorf("%#v: want error", in)
		}
	}
}

func TestParseValueSelectorErrors(t *testing.T) {
	for _, in := range []any{
		map[string]any{"context": "$response.body", "selector": "$.a", "type": "xpath"},
		map[string]any{"context": "$response.body", "selector": "$.a", "type": "nope"},
		map[string]any{"context": "nope", "selector": "$.a", "type": "jsonpath"},
		map[string]any{"context": "$response.body", "selector": "/a", "type": map[string]any{"type": "xpath", "version": "xpath-30"}},
		map[string]any{
			"context": "$response.body", "selector": "$.a",
			"type": map[string]any{"type": "jsonpath", "version": "draft-goessner-dispatch-jsonpath-00"},
		},
	} {
		if _, err := ParseValue(in, V11); err == nil {
			t.Errorf("%#v: want error", in)
		}
	}
}

func TestValueStepRefs(t *testing.T) {
	v, _ := ParseValue(map[string]any{
		"a": "{$steps.b.outputs.x}-{$steps.a.outputs.y}",
		"c": []any{"$steps.b.outputs.z", "$inputs.q"},
	}, V10)
	assertEqual(t, v.StepRefs(), []string{"a", "b"})
	v, _ = ParseValue("plain", V10)
	assertEqual(t, v.StepRefs(), []string(nil))
}
