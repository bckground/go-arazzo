package expr

import (
	"reflect"
	"strings"
	"testing"
)

var malformed = []string{
	"",
	" ",
	"$",
	"$$",
	"${",
	"{",
	"}",
	"{}",
	"{$",
	"{$}",
	"{$}}",
	"{{$url}}",
	"$.",
	"$..",
	"$[",
	"$]",
	"$#",
	"#",
	"#/",
	"$response.body#",
	"$response.body##/a",
	"$response.body#/~",
	"$response.body#/~9",
	"$inputs.#/a",
	"$inputs..a",
	"$inputs.a.",
	"$steps..outputs.x",
	"$steps.a.outputs.",
	"$workflows...",
	"$sourceDescriptions..",
	"$response.header.",
	"$response.header.\x00",
	"\x00",
	"\xff\xfe",
	"$inputs.\xff",
	"'",
	"''",
	"'''",
	"(",
	"()",
	"((((",
	"))))",
	"!!!!",
	"&&",
	"||",
	"<",
	">=",
	"==",
	"1e",
	"1e+",
	"1e999999999 < 2",
	"1e999999999 == 1e-999999999",
	"-",
	"--1",
	"1.",
	".1",
	"0x10",
	"1_0",
	"[0]",
	"$url[0]",
	"$url.",
	"$url..a",
	"$url[",
	"$url[]",
	"$url[-1]",
	"$url[99999999999999999999]",
	"true false",
	"null null",
	"$response.body[0][1][2]",
	"$[?",
	"$[?@",
	"$[?(@.a ==",
	"$..[?@..a]",
	"$.a[?@.b ==]",
	"[[[",
	"(*",
	"\\",
	"\"",
	strings.Repeat("(", 5000),
	strings.Repeat("!", 5000),
	strings.Repeat("[", 5000),
	"{$" + strings.Repeat("a", 5000),
	strings.Repeat("$.a", 3000),
	"$.a[?" + strings.Repeat("(@.a || ", 500),
}

func TestMalformedNoPanic(_ *testing.T) {
	scopes := []*Scope{testScope(), {}, nil}
	for _, v := range []Version{V10, V11} {
		for _, s := range malformed {
			if e, err := ParseExpression(s, v); err == nil {
				for _, sc := range scopes {
					e.Eval(sc)
				}
			}
			if val, err := ParseValue(s, v); err == nil {
				for _, sc := range scopes {
					val.Eval(sc)
				}
			}
			for _, typ := range []string{"", "simple", "regex", "jsonpath", "xpath", "x"} {
				c, err := ParseCriterion(CriterionSpec{Condition: s, Context: s, Type: typ}, v)
				if err == nil {
					for _, sc := range scopes {
						c.Eval(sc)
					}
				}
				c, err = ParseCriterion(CriterionSpec{Condition: s, Context: "$response.body", Type: typ}, v)
				if err == nil {
					for _, sc := range scopes {
						c.Eval(sc)
					}
				}
			}
			for _, typ := range []string{"", "jsonpath", "jsonpointer", "xpath"} {
				if sel, err := ParseSelector(
					SelectorSpec{Context: "$response.body", Selector: s, Type: typ},
					v,
				); err == nil {
					for _, sc := range scopes {
						sel.Eval(sc)
					}
				}
				if sel, err := ParseSelector(SelectorSpec{Context: s, Selector: "$", Type: typ}, v); err == nil {
					for _, sc := range scopes {
						sel.Eval(sc)
					}
				}
				if r, err := ParseReplacement(
					ReplacementSpec{Target: s, TargetSelectorType: typ, Value: s},
					v,
				); err == nil {
					for _, in := range []any{payload(), nil, "s", []any{}, map[string]any{}} {
						for _, sc := range scopes {
							_, _ = r.Apply(in, sc)
						}
					}
				}
			}
		}
	}
}

func TestMalformedValues(_ *testing.T) {
	for _, in := range []any{
		nil, make(chan int), func() {},
		map[string]any{"context": 1, "selector": 2, "type": 3},
		map[string]any{"context": "$response.body"},
		map[int]string{1: "a"},
		[]any{nil, nil},
		map[string]any{"context": "$response.body", "selector": "$.a", "type": "jsonpath", "extra": 1},
	} {
		if v, err := ParseValue(in, V11); err == nil {
			v.Eval(&Scope{})
		}
	}
}

func TestDeterminism(t *testing.T) {
	sc := testScope()
	big := sc.Inputs["big"]
	sc.Response.Body = map[string]any{"m": big}
	val, err := ParseValue(map[string]any{
		"s":  "all={$inputs.big} and {$response.body#/m}",
		"k":  "$inputs.big",
		"j":  map[string]any{"context": "$response.body", "selector": "$.m.*", "type": "jsonpath"},
		"ls": []any{"{$inputs.big}"},
	}, V11)
	if err != nil {
		t.Fatal(err)
	}
	want := val.Eval(sc)
	for range 100 {
		if got := val.Eval(sc); !reflect.DeepEqual(got, want) {
			t.Fatalf("nondeterministic:\n%v\n%v", got, want)
		}
	}
	s := want.(map[string]any)["s"].(string)
	if !strings.Contains(s, `"k0":0,"k1":1,"k10":10,"k11":11`) {
		t.Errorf("keys not sorted: %s", s)
	}
	r, _ := ParseReplacement(ReplacementSpec{Target: "/m/k5", Value: "$inputs.big"}, V11)
	first, _ := r.Apply(sc.Response.Body, sc)
	for range 100 {
		got, _ := r.Apply(sc.Response.Body, sc)
		if !reflect.DeepEqual(got, first) {
			t.Fatal("replacement nondeterministic")
		}
	}
}
