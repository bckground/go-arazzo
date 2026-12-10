package expr

import (
	"errors"
	"testing"
)

func TestSimpleCriterion(t *testing.T) {
	tests := []struct {
		cond string
		want bool
	}{
		{"true", true},
		{"false", false},
		{"$statusCode == 200", true},
		{"$statusCode != 200", false},
		{"$statusCode >= 200 && $statusCode < 300", true},
		{"$statusCode <= 199", false},
		{"$statusCode > 199", true},
		{"$statusCode == '200'", true},
		{"'200' == $statusCode", true},
		{"$statusCode == 'abc'", false},
		{"$statusCode != 'abc'", true},
		{"$statusCode == 200.0", true},
		{"$statusCode == 2e2", true},
		{"$method == 'get'", true},
		{"$response.body.count == 2", true},
		{"$response.body.count > 1", true},
		{"$response.body.items[0].id == '7'", true},
		{"$response.body.items[3].id == null", true},
		{"$response.body#/items/0/id == '7'", true},
		{"$response.body.name == 'WIDGET'", true},
		{"$response.body.name != 'gadget'", true},
		{"$response.body.name < 'Zed'", true},
		{"$response.body.ok", true},
		{"$response.body.ok == true", true},
		{"!$response.body.ok", false},
		{"!($statusCode == 404)", true},
		{"!(!true)", true},
		{"$response.body.missing == null", true},
		{"$response.body.name == null", false},
		{"$response.body.name != null", true},
		{"null == null", true},
		{"null != null", false},
		{"null == 0", false},
		{"null == ''", false},
		{"'it''s' == 'IT''S'", true},
		{"-1 < 0", true},
		{"true || false && false", true},
		{"(true || false) && false", false},
		{"true || $inputs.zz.q == 1", true},
		{"!true == false", true},
		{"true == true && 1 < 2", true},
		{"  $statusCode==200  ", true},
		{"($statusCode == 200)", true},
		{"$inputs.a.b == 'dotted'", true},
		{"$inputs.a.c == 'other'", true},
		{"$inputs.obj.a == 'x'", true},
		{"$inputs.obj.list[1] == 2", true},
		{"$inputs.n > 2.5", true},
		{"$request.header.X-Id == 'abc'", true},
		{"$request.query.q == 'term'", true},
		{"$request.path.id == 9", true},
		{"$steps.s1.outputs.token == 'tok'", true},
		{"$steps.s1.outputs.obj.a == 'sa'", true},
		{"$workflows.w.outputs.r == 'wr'", true},
		{"$outputs.out == 'o1'", true},
		{"$inputs.obj == $inputs.obj", true},
		{"$inputs.obj != $inputs.a", true},
		// errors evaluate to false
		{"$response.body.name", false},
		{"1 < null", false},
		{"null < 1", false},
		{"!1", false},
		{"1 && true", false},
		{"true && 'x'", false},
		{"'a' < 1", false},
		{"true < false", false},
		{"1e1000001 == 0", false},
		{"1e1000001 != 0", false},
		{"1e1000001 == 1e-1000001", false},
		{"'1e1000001' == 0", false},
		{"$inputs.huge == 0", false},
		{"$response.body.huge == 0", false},
		{"$response.body.huge < 1", false},
		{"1e999 == 1e999", true},
		{"1e-999 < 1", true},
	}
	for _, v := range []Version{V10, V11} {
		for _, tt := range tests {
			t.Run(verName(v)+"/"+tt.cond, func(t *testing.T) {
				c, err := ParseCriterion(CriterionSpec{Condition: tt.cond}, v)
				if err != nil {
					t.Fatal(err)
				}
				if got := c.Eval(testScope()); got != tt.want {
					t.Errorf("got %v, want %v", got, tt.want)
				}
			})
		}
	}
}

func TestSimpleCriterionExplicitType(t *testing.T) {
	c, err := ParseCriterion(CriterionSpec{Condition: "1 == 1", Type: "simple"}, V10)
	if err != nil || !c.Eval(&Scope{}) {
		t.Fatal(err)
	}
}

func TestSimpleCriterionSyntaxErrors(t *testing.T) {
	for _, cond := range []string{
		"", "$statusCode ==", "(", ")", "(true", "'abc", "1 +", "==", "&& true", "true &&", "!", "1 2",
		"false && $nope", "$nope.x == 1", "$response.body.items[x]", "$response.body.items[1", "$bogus == 1", "$response.body.count#/a == 1",
		"true |", "1 = 1", "$inputs.x[0].", "1 <> 2",
	} {
		if _, err := ParseCriterion(CriterionSpec{Condition: cond}, V11); err == nil {
			t.Errorf("%q: want error", cond)
		}
	}
}

func TestSimpleNestedUnrepresentable(t *testing.T) {
	huge := num("1e1000001")
	bodies := []struct {
		name string
		body any
		want bool
	}{
		{"normal", map[string]any{"a": []any{num("1")}}, true},
		{"object", map[string]any{"a": huge}, false},
		{"array", []any{num("1"), huge}, false},
		{"deep", map[string]any{"a": []any{map[string]any{"b": huge}}}, false},
	}
	for _, b := range bodies {
		for _, op := range []string{"==", "!="} {
			t.Run(b.name+"/"+op, func(t *testing.T) {
				c, err := ParseCriterion(CriterionSpec{Condition: "$response.body " + op + " $request.body"}, V11)
				if err != nil {
					t.Fatal(err)
				}
				sc := &Scope{Response: &Message{Body: b.body}, Request: &Message{Body: clone(b.body)}}
				want := b.want
				if op == "!=" {
					want = false
				}
				if got := c.Eval(sc); got != want {
					t.Errorf("got %v, want %v", got, want)
				}
			})
		}
	}
}

func TestSimpleUnrepresentableSymmetric(t *testing.T) {
	huge := num("1e1000001")
	pairs := []struct {
		name string
		a, b any
	}{
		{"huge/string", huge, "abc"},
		{"string/huge", "abc", huge},
		{"huge/null", huge, nil},
		{"null/huge", nil, huge},
		{"huge/bool", huge, true},
		{"bool/huge", true, huge},
		{"huge/object", huge, map[string]any{"a": "x"}},
		{"object/object", map[string]any{"a": "x"}, map[string]any{"a": huge}},
		{"object/object swapped", map[string]any{"a": huge}, map[string]any{"a": "x"}},
		{"array/array", []any{huge}, []any{num("1"), num("2")}},
		{"array/array swapped", []any{num("1"), num("2")}, []any{huge}},
		{"missing key", map[string]any{"a": huge}, map[string]any{"b": num("1")}},
		{"missing key swapped", map[string]any{"b": num("1")}, map[string]any{"a": huge}},
	}
	for _, p := range pairs {
		for _, op := range []string{"==", "!=", "<", "<=", ">", ">="} {
			t.Run(p.name+"/"+op, func(t *testing.T) {
				c, err := ParseCriterion(CriterionSpec{Condition: "$inputs.a " + op + " $inputs.b"}, V11)
				if err != nil {
					t.Fatal(err)
				}
				if c.Eval(&Scope{Inputs: map[string]any{"a": p.a, "b": p.b}}) {
					t.Error("want false")
				}
			})
		}
	}
}

func TestJSONPathTemplateStaticSyntax(t *testing.T) {
	_, err := ParseCriterion(
		CriterionSpec{Context: "$response.body", Condition: "$.items[?@.id == '{$inputs.id}'", Type: "jsonpath"},
		V11,
	)
	if err == nil {
		t.Error("want parse error")
	}
	if _, err := ParseCriterion(
		CriterionSpec{Context: "$response.body", Condition: "$.items[?@.id == {$inputs.id}]", Type: "jsonpath"},
		V11,
	); err != nil {
		t.Errorf("placeholder outside literal: %v", err)
	}
}

func TestCriterionContext(t *testing.T) {
	tests := []struct {
		name string
		spec CriterionSpec
		want bool
	}{
		{"simple resolved", CriterionSpec{Context: "$response.body", Condition: "true"}, true},
		{"simple nil context", CriterionSpec{Context: "$response.body#/nope", Condition: "true"}, false},
		{"simple no context", CriterionSpec{Condition: "true"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := ParseCriterion(tt.spec, V11)
			if err != nil {
				t.Fatal(err)
			}
			if got := c.Eval(testScope()); got != tt.want {
				t.Errorf("got %v", got)
			}
		})
	}
	if _, err := ParseCriterion(CriterionSpec{Context: "nope", Condition: "true"}, V11); err == nil {
		t.Error("invalid context: want error")
	}
	c, _ := ParseCriterion(CriterionSpec{Context: "$steps.q.outputs.o", Condition: "$steps.a.outputs.x == 1"}, V11)
	assertEqual(t, c.StepRefs(), []string{"a", "q"})
}

func TestJSONPathSubstitutionEscapes(t *testing.T) {
	body := map[string]any{
		"items": []any{map[string]any{"id": "7"}, map[string]any{"id": "O'Brien"}, map[string]any{"id": `a\b`}},
	}
	tests := []struct {
		name, cond, val string
		want            bool
	}{
		{"benign", `$.items[?@.id == '{$inputs.v}']`, "7", true},
		{"benign miss", `$.items[?@.id == '{$inputs.v}']`, "8", false},
		{"injection single", `$.items[?@.id == '{$inputs.v}']`, `x' || @.id == '7`, false},
		{"injection double", `$.items[?@.id == "{$inputs.v}"]`, `x" || @.id == "7`, false},
		{"quote literal match", `$.items[?@.id == '{$inputs.v}']`, `O'Brien`, true},
		{"backslash literal match", `$.items[?@.id == '{$inputs.v}']`, `a\b`, true},
		{"outside literal unchanged", `$.items[?@.id == {$inputs.v}]`, `'7'`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := ParseCriterion(
				CriterionSpec{Context: "$response.body", Condition: tt.cond, Type: "jsonpath"},
				V11,
			)
			if err != nil {
				t.Fatal(err)
			}
			sc := &Scope{Inputs: map[string]any{"v": tt.val}, Response: &Message{Body: body}}
			if got := c.Eval(sc); got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSimple10Grammar(t *testing.T) {
	// $self and $message exist only in 1.1.
	if _, err := ParseCriterion(CriterionSpec{Condition: "$self == 'x'"}, V10); err == nil {
		t.Error("1.0: want error")
	}
	if _, err := ParseCriterion(CriterionSpec{Condition: "$self != null"}, V11); err != nil {
		t.Error(err)
	}
}

func TestRegexCriterion(t *testing.T) {
	tests := []struct {
		name, ctx, cond string
		want            bool
	}{
		{"match", "$response.body#/name", "^Wid", true},
		{"unanchored", "$response.body#/name", "idg", true},
		{"no match", "$response.body#/name", "^get", false},
		{"case sensitive", "$response.body#/name", "widget", false},
		{"number stringified", "$statusCode", `^2\d\d$`, true},
		{"structure as json", "$inputs.obj", `"a":"x"`, true},
		{"nil context", "$response.body#/missing", ".*", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := ParseCriterion(CriterionSpec{Context: tt.ctx, Condition: tt.cond, Type: "regex"}, V11)
			if err != nil {
				t.Fatal(err)
			}
			if got := c.Eval(testScope()); got != tt.want {
				t.Errorf("got %v", got)
			}
		})
	}
}

func TestJSONPathCriterion(t *testing.T) {
	tests := []struct {
		cond string
		want bool
	}{
		{"$.items[?@.id == '7']", true},
		{"$.items[?@.id == '9']", false},
		{"$.count", true},
		{"$.nope", false},
		{"$.nums[?@ > 2]", true},
		{"$.nums[?@ > 3]", false},
		{"$.nums[?@ == 2]", true},
		{"$.items[?@.id == '{$inputs.id}']", true},
		{"$.items[?@.id == '{$inputs.nope}']", false},
		{"$.items[?@.id == '{$steps.s2.outputs.x}']", false},
	}
	for _, v := range []Version{V10, V11} {
		for _, tt := range tests {
			t.Run(verName(v)+"/"+tt.cond, func(t *testing.T) {
				c, err := ParseCriterion(CriterionSpec{
					Context: "$response.body", Condition: tt.cond, Type: "jsonpath", TypeVersion: "rfc9535",
				}, v)
				if err != nil {
					t.Fatal(err)
				}
				if got := c.Eval(testScope()); got != tt.want {
					t.Errorf("got %v, want %v", got, tt.want)
				}
			})
		}
	}
}

func TestJSONPathCriterionNilContext(t *testing.T) {
	c, _ := ParseCriterion(CriterionSpec{Context: "$response.body#/nope", Condition: "$", Type: "jsonpath"}, V11)
	if c.Eval(testScope()) {
		t.Error("nil context must fail")
	}
}

func TestCriterionStepRefs(t *testing.T) {
	c, _ := ParseCriterion(
		CriterionSpec{Condition: "$steps.b.outputs.x == 1 && $steps.a.outputs.y == $steps.b.outputs.z"},
		V10,
	)
	assertEqual(t, c.StepRefs(), []string{"a", "b"})
	c, _ = ParseCriterion(CriterionSpec{Context: "$steps.s.outputs.o", Condition: "x", Type: "regex"}, V10)
	assertEqual(t, c.StepRefs(), []string{"s"})
	c, _ = ParseCriterion(
		CriterionSpec{Context: "$response.body", Condition: "$[?@.a == '{$steps.q.outputs.o}']", Type: "jsonpath"},
		V10,
	)
	assertEqual(t, c.StepRefs(), []string{"q"})
	c, _ = ParseCriterion(CriterionSpec{Condition: "true"}, V10)
	assertEqual(t, c.StepRefs(), []string(nil))
}

func TestCriterionParseErrors(t *testing.T) {
	tests := []struct {
		name        string
		spec        CriterionSpec
		unsupported bool
	}{
		{"regex bad pattern", CriterionSpec{Context: "$statusCode", Condition: "(", Type: "regex"}, false},
		{"regex no context", CriterionSpec{Condition: "a", Type: "regex"}, false},
		{"regex bad context", CriterionSpec{Context: "nope", Condition: "a", Type: "regex"}, false},
		{"jsonpath no context", CriterionSpec{Condition: "$", Type: "jsonpath"}, false},
		{"jsonpath bad syntax", CriterionSpec{Context: "$statusCode", Condition: "$[?", Type: "jsonpath"}, false},
		{"unknown type", CriterionSpec{Context: "$statusCode", Condition: "a", Type: "nope"}, false},
		{
			"xpath",
			CriterionSpec{Context: "$response.body", Condition: "/a", Type: "xpath", TypeVersion: "xpath-30"},
			true,
		},
		{"jsonpath draft", CriterionSpec{
			Context: "$response.body", Condition: "$", Type: "jsonpath",
			TypeVersion: "draft-goessner-dispatch-jsonpath-00",
		}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseCriterion(tt.spec, V11)
			if err == nil {
				t.Fatal("want error")
			}
			if errors.Is(err, ErrUnsupported) != tt.unsupported {
				t.Errorf("Is(ErrUnsupported) = %v, err %v", !tt.unsupported, err)
			}
		})
	}
}
