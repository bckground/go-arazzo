package expr

import "testing"

func TestExpressionEval(t *testing.T) {
	tests := []struct {
		src  string
		ver  Version
		want any
	}{
		{"$url", V10, "https://x.test/pets"},
		{"$method", V10, "GET"},
		{"$statusCode", V10, num("200")},
		{"$self", V11, "https://x.test/arazzo.yaml"},
		{"$request.header.X-Id", V10, "abc"},
		{"$request.header.x-id", V11, "abc"},
		{"$request.header.Nope", V10, nil},
		{"$request.query.q", V10, "term"},
		{"$request.path.id", V11, num("9")},
		{"$request.body#/in", V10, "req"},
		{"$request.payload#/in", V11, "req"},
		{"$response.header.content-type", V10, "application/json"},
		{"$response.body", V10, testScope().Response.Body},
		{"$response.body#/items/0/id", V10, "7"},
		{"$response.body#/count", V11, num("2")},
		{"$response.body#/missing", V10, nil},
		{"$response.body#/items/5", V10, nil},
		{"$response.body#", V10, testScope().Response.Body},
		{"$response.payload#/count", V11, num("2")},
		{"$message.header.K", V11, "v"},
		{"$message.payload#/a", V11, "m"},
		{"$message.body#/a", V11, "m"},
		{"$inputs.name", V10, "Ada"},
		{"$inputs.name", V11, "Ada"},
		{"$inputs.obj#/list/1", V11, num("2")},
		{"$inputs.obj#/a~1b", V11, nil},
		{"$inputs.nope", V11, nil},
		{"$inputs.nil", V11, nil},
		{"$inputs.a.b", V10, "dotted"},
		{"$inputs.a.b", V11, "dotted"},
		{"$outputs.out", V10, "o1"},
		{"$outputs.out#/x", V11, nil},
		{"$steps.s1.outputs.token", V10, "tok"},
		{"$steps.s1.outputs.obj#/a", V11, "sa"},
		{"$steps.zz.outputs.x", V11, nil},
		{"$workflows.w.outputs.r", V10, "wr"},
		{"$workflows.w.inputs.i", V11, "wi"},
		{"$workflows.zz.inputs.i", V11, nil},
		{"$sourceDescriptions.api.url", V10, "https://x.test/api.json"},
		{"$sourceDescriptions.zz.url", V11, nil},
	}
	for _, tt := range tests {
		t.Run(tt.src+"/"+verName(tt.ver), func(t *testing.T) {
			e, err := ParseExpression(tt.src, tt.ver)
			if err != nil {
				t.Fatal(err)
			}
			assertEqual(t, e.Eval(testScope()), tt.want)
		})
	}
}

func verName(v Version) string {
	if v == V10 {
		return "1.0"
	}
	return "1.1"
}

func TestExpressionAbsentData(t *testing.T) {
	for _, src := range []string{
		"$url", "$method", "$statusCode", "$self", "$request.header.a", "$request.query.a", "$response.body#/a",
		"$message.payload", "$inputs.a", "$outputs.a", "$steps.s.outputs.a", "$workflows.w.outputs.a",
		"$sourceDescriptions.s.url",
	} {
		e, err := ParseExpression(src, V11)
		if err != nil {
			t.Fatal(src, err)
		}
		if got := e.Eval(&Scope{}); got != nil {
			t.Errorf("%s: got %#v, want nil", src, got)
		}
		if got := e.Eval(nil); got != nil {
			t.Errorf("%s nil scope: got %#v, want nil", src, got)
		}
	}
}

func TestExpressionInvalid(t *testing.T) {
	tests := []struct {
		src string
		ver Version
	}{
		{"", V10},
		{"foo", V10},
		{"{$url}", V10},
		{"$bogus", V10},
		{"$url.x", V10},
		{"$url#/a", V11},
		{"$steps.s1", V10},
		{"$steps.s1.outputs", V11},
		{"$steps.s1.inputs.a", V10},
		{"$workflows.w.x.a", V10},
		{"$workflows.w", V11},
		{"$sourceDescriptions.api", V11},
		{"$response", V10},
		{"$response.body.count", V10},
		{"$response.body.count", V11},
		{"$response.cookie.a", V11},
		{"$response.header", V10},
		{"$response.header.x#/a", V11},
		{"$inputs", V10},
		{"$inputs", V11},
		{"$inputs.obj#/list/1", V10},
		{"$workflows.w.inputs.i#/x", V10},
		{"$inputs.x#bad", V10},
		{"$inputs.x#bad", V11},
		{"$inputs.x#/a~2", V11},
		{"$self", V10},
		{"$message.payload", V10},
		{"$response.payload", V10},
		{"$components.parameters.p", V11},
		{"$sourceDescriptions.api.url#/a", V11},
	}
	for _, tt := range tests {
		t.Run(tt.src+"/"+verName(tt.ver), func(t *testing.T) {
			if _, err := ParseExpression(tt.src, tt.ver); err == nil {
				t.Error("want error")
			}
		})
	}
}

func TestExpressionStepRefs(t *testing.T) {
	e, _ := ParseExpression("$steps.s1.outputs.token", V10)
	assertEqual(t, e.StepRefs(), []string{"s1"})
	e, _ = ParseExpression("$inputs.x", V10)
	assertEqual(t, e.StepRefs(), []string(nil))
	e, _ = ParseExpression("$workflows.w.outputs.r", V10)
	assertEqual(t, e.StepRefs(), []string(nil))
}
