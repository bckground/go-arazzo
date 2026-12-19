package expr

import (
	"encoding/json"
	"math"
	"testing"
)

func TestNormalize(t *testing.T) {
	type tagged struct {
		A int    `json:"a"`
		B string `json:"b,omitempty"`
	}
	tests := []struct {
		name    string
		in      any
		want    any
		wantErr bool
	}{
		{"nil", nil, nil, false},
		{"bool", true, true, false},
		{"string", "s", "s", false},
		{"int", 5, num("5"), false},
		{"int64", int64(-5), num("-5"), false},
		{"uint8", uint8(7), num("7"), false},
		{"float", 1.5, num("1.5"), false},
		{"whole float", 3.0, num("3"), false},
		{"json.Number", num("1e3"), num("1e3"), false},
		{"json.Number not a number", num("abc"), nil, true},
		{"empty json.Number", num(""), nil, true},
		{"json.Number with leading zero", num("01"), nil, true},
		{"json.Number with trailing dot", num("1."), nil, true},
		{"nested invalid json.Number", map[string]any{"a": []any{num("1"), num("NaN")}}, nil, true},
		{"nested", []any{1, map[string]any{"a": 2.5}}, []any{num("1"), map[string]any{"a": num("2.5")}}, false},
		{"typed map", map[string]string{"a": "b"}, map[string]any{"a": "b"}, false},
		{"typed slice", []int{1, 2}, []any{num("1"), num("2")}, false},
		{"struct", tagged{A: 1}, map[string]any{"a": num("1")}, false},
		{"nan", math.NaN(), nil, true},
		{"chan", make(chan int), nil, true},
		{"func in map", map[string]any{"f": func() {}}, nil, true},
		{
			"invalid utf-8",
			[]any{"a\xffb", map[string]any{"k\xff": "v\xff"}},
			[]any{"a\uFFFDb", map[string]any{"k\uFFFD": "v\uFFFD"}},
			false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Normalize(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr {
				assertEqual(t, got, tt.want)
			}
		})
	}
}

func TestNormalizeErrorDeterministic(t *testing.T) {
	in := map[string]any{
		"a": make(chan int), "b": func() {}, "c": math.NaN(), "d": make(chan string),
		"e": math.Inf(1), "f": complex(1, 2), "g": make(chan bool), "h": math.Inf(-1),
	}
	_, first := Normalize(in)
	for range 50 {
		if _, err := Normalize(in); err.Error() != first.Error() {
			t.Fatalf("%v != %v", err, first)
		}
	}
}

func TestNormalizeCopies(t *testing.T) {
	in := map[string]any{"a": []any{"x"}}
	out, _ := Normalize(in)
	out.(map[string]any)["a"].([]any)[0] = "y"
	assertEqual(t, in["a"].([]any)[0], "x")
}

func TestDecodeBody(t *testing.T) {
	tests := []struct {
		name, ct, body string
		want           any
	}{
		{"json", "application/json", `{"a":1.50}`, map[string]any{"a": json.Number("1.50")}},
		{"json charset", "application/json; charset=utf-8", `[1]`, []any{num("1")}},
		{"plus json", "application/problem+json", `{"a":true}`, map[string]any{"a": true}},
		{"upper case type", "Application/JSON", `"s"`, "s"},
		{"bad json", "application/json", `{`, "{"},
		{"trailing data", "application/json", `1 2`, "1 2"},
		{"empty ct valid json", "", `{"a":null}`, map[string]any{"a": nil}},
		{"empty ct invalid json", "", `hello`, "hello"},
		{"text", "text/plain", `{"a":1}`, `{"a":1}`},
		{"empty body", "application/json", ``, nil},
		{"empty body text", "text/plain", ``, nil},
		{"bad content type", ";;;", `{"a":1}`, `{"a":1}`},
		{"invalid utf-8 text", "text/plain", "a\xffb", "a\uFFFDb"},
		{"invalid utf-8 not json", "", "a\xffb", "a\uFFFDb"},
		{"invalid utf-8 json string", "application/json", "\"a\xffb\"", "a\uFFFDb"},
		{"binary", "application/octet-stream", "\x00\xff\xfe", "AP/+"},
		{"binary padded", "image/png", "\x89P", "iVA="},
		{"binary upper case type", "Application/PDF", "%PDF", "JVBERg=="},
		{"binary looks like json", "application/octet-stream", `{}`, "e30="},
		{"xml", "application/xml", "<a>\xff</a>", "<a>\uFFFD</a>"},
		{"text xml", "text/xml", "<a/>", "<a/>"},
		{"plus xml", "application/atom+xml", "<a/>", "<a/>"},
		{"form", "application/x-www-form-urlencoded", "a=1", "a=1"},
		{"text html", "text/html; charset=utf-8", "<p>", "<p>"},
		{"bad parameter", "text/plain; x", "hi", "hi"},
		{"empty body binary", "application/octet-stream", ``, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertEqual(t, DecodeBody(tt.ct, []byte(tt.body)), tt.want)
		})
	}
}
