package engine_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bckground/go-arazzo/engine"
)

var (
	apiKeyScheme = engine.SecurityScheme{Key: "api_key", Type: "apiKey", In: "header", Name: "api_key"}
	petInputs    = map[string]any{"username": "ada", "password": "pw"}
)

func TestPet10(t *testing.T) {
	w := compile(t, loadDoc(t, "pet-1.0.arazzo.yaml"), "loginUserAndRetrievePet")
	m := start(t, w, petInputs)
	if _, ok := m.Outcome(); ok {
		t.Fatal("finished before any result")
	}
	login := jsonResult(200, `"tok"`)
	login.Headers = map[string][]string{"X-Expires-After": {"2027-01-01"}}
	calls, out := drive(t, m, login, jsonResult(200, `[{"id": 1, "name": "rex"}]`))

	want := []engine.Call{
		{
			Seq: 1, Workflow: "loginUserAndRetrievePet", Step: "loginStep", Attempt: 1, Source: "petstore",
			Kind:      engine.KindHTTP,
			Operation: engine.Operation{ID: "loginUser", Method: "GET", Path: "/user/login"},
			Parameters: []engine.Parameter{
				{Name: "username", In: "query", Value: "ada"},
				{Name: "password", In: "query", Value: "pw"},
			},
		},
		{
			Seq: 2, Workflow: "loginUserAndRetrievePet", Step: "getPetStep", Attempt: 1, Source: "petstore",
			Kind:      engine.KindHTTP,
			Operation: engine.Operation{ID: "findPetsByStatus", Method: "GET", Path: "/pet/findByStatus"},
			Parameters: []engine.Parameter{
				{Name: "status", In: "query", Value: "available"},
				{Name: "Authorization", In: "header", Value: "tok"},
			},
			Security: []engine.SecurityRequirement{
				{{Key: "petstore_auth", Type: "oauth2", Scopes: []string{"read:pets"}}},
				{apiKeyScheme},
			},
		},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Errorf("calls:\n got %+v\nwant %+v", calls, want)
	}
	wantOut := engine.Outcome{Outputs: map[string]any{
		"available": []any{map[string]any{"id": json.Number("1"), "name": "rex"}},
		"expires":   "2027-01-01",
	}}
	if !reflect.DeepEqual(out, wantOut) {
		t.Errorf("outcome = %+v, want %+v", out, wantOut)
	}
	if p := m.Pending(); len(p) != 0 {
		t.Errorf("pending after outcome = %v", p)
	}
}

func TestPet11(t *testing.T) {
	w := compile(t, loadDoc(t, "pet-1.1.arazzo.yaml"), "loginUserAndBuyPet")
	calls, out := drive(t, start(t, w, petInputs),
		jsonResult(200, `"tok"`),
		jsonResult(200, `[{"id": 7, "name": "rex", "status": "Available"}]`),
		jsonResult(200, `{"id": 99}`),
	)
	if len(calls) != 3 {
		t.Fatalf("calls = %d, want 3", len(calls))
	}
	if c := calls[0]; c.Operation.ID != "loginUser" || c.Seq != 1 {
		t.Errorf("first call = %+v", c)
	}
	get := calls[1]
	if get.Timeout != 6*time.Second {
		t.Errorf("timeout = %v, want 6s", get.Timeout)
	}
	if got := get.Parameters[1]; got != (engine.Parameter{Name: "Authorization", In: "header", Value: "Bearer tok"}) {
		t.Errorf("authorization = %+v", got)
	}
	wantAdd := engine.Call{
		Seq: 3, Workflow: "loginUserAndBuyPet", Step: "addPetStep", Attempt: 1, Source: "petstore",
		Kind:       engine.KindHTTP,
		Operation:  engine.Operation{ID: "addPet", Method: "POST", Path: "/pet"},
		Parameters: []engine.Parameter{{Name: "X-Origin", In: "header", Value: "pet-1.1.arazzo.yaml"}},
		Body: &engine.Body{ContentType: "application/json", Payload: map[string]any{
			"id": json.Number("7"), "name": "copy of rex", "owner": "ada",
		}},
		Security: []engine.SecurityRequirement{{
			{Key: "petstore_auth", Type: "oauth2", Scopes: []string{"write:pets", "read:pets"}},
			apiKeyScheme,
		}},
	}
	if !reflect.DeepEqual(calls[2], wantAdd) {
		t.Errorf("add call:\n got %+v\nwant %+v", calls[2], wantAdd)
	}
	wantOut := map[string]any{"petId": json.Number("7"), "created": json.Number("99")}
	if out.Failure != nil || !reflect.DeepEqual(out.Outputs, wantOut) {
		t.Errorf("outcome = %+v, want outputs %v", out, wantOut)
	}
}

func TestStepFailure(t *testing.T) {
	tests := []struct {
		name    string
		result  engine.Result
		kind    engine.FailureKind
		message string
	}{
		{"criteria", jsonResult(401, `{}`), engine.FailureCriteria, "$statusCode == 200"},
		{"result error", engine.Result{Err: "connection refused"}, engine.FailureCall, "connection refused"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := compile(t, loadDoc(t, "pet-1.0.arazzo.yaml"), "loginUserAndRetrievePet")
			m := start(t, w, petInputs)
			calls, out := drive(t, m, tt.result)
			if len(calls) != 1 {
				t.Errorf("calls = %d, want 1", len(calls))
			}
			f := out.Failure
			if f == nil || f.Workflow != "loginUserAndRetrievePet" || f.Step != "loginStep" || f.Kind != tt.kind ||
				!strings.Contains(f.Message, tt.message) {
				t.Fatalf("failure = %+v, want kind %s mentioning %q", f, tt.kind, tt.message)
			}
			if out.Outputs != nil {
				t.Errorf("outputs on failure = %v", out.Outputs)
			}
			if p := m.Pending(); len(p) != 0 {
				t.Errorf("pending after failure = %v", p)
			}
		})
	}
}

func TestNoCriteriaSucceedsOnAnyStatus(t *testing.T) {
	doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    steps:
      - {stepId: a, operationId: loginUser}
`)
	_, out := drive(t, start(t, compile(t, doc, "w"), nil), jsonResult(500, `{}`))
	if out.Failure != nil {
		t.Errorf("failure = %+v, want success", out.Failure)
	}
}

func TestResultScope(t *testing.T) {
	res := jsonResult(201, `{"ok": true}`)
	res.URL = "https://petstore.test/v1/pet?status=sold"
	res.Headers = map[string][]string{"X-Rate": {"10", "11"}}
	doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: addPet
        parameters:
          - {name: status, in: query, value: sold}
          - {name: X-Trace, in: header, value: 42}
        requestBody:
          payload: {n: 5}
        successCriteria:
          - condition: $response.body#/ok == true
        outputs:
          url: $url
          method: $method
          sentStatus: $request.query.status
          sentTrace: $request.header.x-trace
          sentBody: $request.body#/n
          status: $statusCode
          rate: $response.header.x-rate
          again: $outputs.status
          missing: $response.body#/nope
    outputs:
      url: $steps.a.outputs.url
      method: $steps.a.outputs.method
      sentStatus: $steps.a.outputs.sentStatus
      sentTrace: $steps.a.outputs.sentTrace
      sentBody: $steps.a.outputs.sentBody
      status: $steps.a.outputs.status
      rate: $steps.a.outputs.rate
      again: $steps.a.outputs.again
      missing: $steps.a.outputs.missing
`)
	_, out := drive(t, start(t, compile(t, doc, "w"), nil), res)
	want := map[string]any{
		"url":        "https://petstore.test/v1/pet?status=sold",
		"method":     "POST",
		"sentStatus": "sold",
		"sentTrace":  "42",
		"sentBody":   json.Number("5"),
		"status":     json.Number("201"),
		"rate":       "10",
		"again":      json.Number("201"),
		"missing":    nil,
	}
	if !reflect.DeepEqual(out.Outputs, want) {
		t.Errorf("outputs:\n got %#v\nwant %#v", out.Outputs, want)
	}
}

func TestStaleEffect(t *testing.T) {
	w := compile(t, loadDoc(t, "pet-1.0.arazzo.yaml"), "loginUserAndRetrievePet")
	m := start(t, w, petInputs)
	before := effectsJSON(t, m.Pending())
	for _, seq := range []int{0, 2, 99} {
		if err := m.Deliver(seq, jsonResult(200, `"tok"`)); !errors.Is(err, engine.ErrStaleEffect) {
			t.Errorf("Deliver(%d) = %v, want ErrStaleEffect", seq, err)
		}
	}
	if err := m.Wake(1); !errors.Is(err, engine.ErrStaleEffect) {
		t.Errorf("Wake(1) = %v, want ErrStaleEffect", err)
	}
	if after := effectsJSON(t, m.Pending()); after != before {
		t.Errorf("stale delivery changed pending:\n%s\n%s", before, after)
	}
	if err := m.Deliver(1, jsonResult(200, `"tok"`)); err != nil {
		t.Fatal(err)
	}
	if err := m.Deliver(1, jsonResult(200, `"tok"`)); !errors.Is(err, engine.ErrStaleEffect) {
		t.Errorf("second Deliver(1) = %v, want ErrStaleEffect", err)
	}
	if err := m.Deliver(2, jsonResult(500, ``)); err != nil {
		t.Fatal(err)
	}
	if err := m.Deliver(2, jsonResult(200, `[]`)); !errors.Is(err, engine.ErrStaleEffect) {
		t.Errorf("Deliver after outcome = %v, want ErrStaleEffect", err)
	}
	if out, _ := m.Outcome(); out.Failure == nil || out.Failure.Step != "getPetStep" {
		t.Errorf("outcome = %+v", out)
	}
}

func TestPendingIsACopy(t *testing.T) {
	w := compile(t, loadDoc(t, "pet-1.1.arazzo.yaml"), "loginUserAndBuyPet")
	m := start(t, w, petInputs)
	for _, r := range []engine.Result{jsonResult(200, `"tok"`), jsonResult(200, `[{"id": 7, "name": "rex", "status": "available"}]`)} {
		if err := m.Deliver(m.Pending()[0].Sequence(), r); err != nil {
			t.Fatal(err)
		}
	}
	before := effectsJSON(t, m.Pending())
	c := m.Pending()[0].(engine.Call)
	c.Parameters[0].Value = "x"
	c.Body.Payload.(map[string]any)["id"] = "x"
	c.Security[0][0].Scopes[0] = "x"
	if after := effectsJSON(t, m.Pending()); after != before {
		t.Errorf("mutating Pending's result changed the machine:\n%s\n%s", before, after)
	}
	if again := firstCall(t, w, petInputs); again.Security != nil {
		t.Errorf("login call security = %v", again.Security)
	}
	other := compile(t, loadDoc(t, "pet-1.1.arazzo.yaml"), "loginUserAndBuyPet")
	if !reflect.DeepEqual(w.Requirements(), other.Requirements()) {
		t.Error("mutating a call changed the workflow")
	}
}

func TestInputs(t *testing.T) {
	pet := compile(t, loadDoc(t, "pet-1.0.arazzo.yaml"), "loginUserAndRetrievePet")
	tests := []struct {
		name   string
		inputs map[string]any
		want   string // InputError message substring; empty: valid
	}{
		{"valid", petInputs, ""},
		{"missing", map[string]any{"username": "ada"}, "password"},
		{"wrong type", map[string]any{"username": "ada", "password": 5}, "/password"},
		{"nil", nil, "username"},
		{"not JSON", map[string]any{"username": "ada", "password": func() {}}, "func"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := pet.Start(tt.inputs)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("Start = %v", err)
				}
				return
			}
			var ie *engine.InputError
			if !errors.As(err, &ie) || ie.Workflow != "loginUserAndRetrievePet" || !strings.Contains(ie.Message, tt.want) {
				t.Errorf("Start = %v, want InputError mentioning %q", err, tt.want)
			}
		})
	}
}

func TestInputsDeterministicMessage(t *testing.T) {
	doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    inputs:
      type: object
      additionalProperties: false
      properties:
        a: {type: string}
        b: {type: string}
        c: {type: string}
    steps:
      - {stepId: a, operationId: loginUser}
`)
	w := compile(t, doc, "w")
	in := map[string]any{"a": 1, "b": 2, "c": 3, "x": 1, "y": 2, "z": 3}
	_, first := w.Start(in)
	if first == nil {
		t.Fatal("want an error")
	}
	for range 20 {
		if _, err := w.Start(in); err.Error() != first.Error() {
			t.Fatalf("message changed:\n%s\n%s", first, err)
		}
	}
}

func TestInputsReferenceComponents(t *testing.T) {
	doc := inlineDoc(t, head10+`components:
  inputs:
    creds:
      type: object
      required: [token]
workflows:
  - workflowId: w
    inputs:
      $ref: '#/components/inputs/creds'
    steps:
      - {stepId: a, operationId: loginUser}
`)
	w := compile(t, doc, "w")
	var ie *engine.InputError
	if _, err := w.Start(nil); !errors.As(err, &ie) || !strings.Contains(ie.Message, "token") {
		t.Errorf("Start(nil) = %v, want InputError about token", err)
	}
	start(t, w, map[string]any{"token": "t"})
}

func TestInputsNormalizedWithoutDefaults(t *testing.T) {
	doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    inputs:
      type: object
      properties:
        user: {type: integer}
        password: {type: string}
    steps:
      - stepId: a
        operationId: loginUser
        parameters:
          - {name: username, in: query, value: $inputs.user}
          - {name: password, in: query, value: $inputs.password}
`)
	call := firstCall(t, compile(t, doc, "w"), map[string]any{"user": 42, "extra": []int{1}})
	want := []engine.Parameter{{Name: "username", In: "query", Value: json.Number("42")}}
	if !reflect.DeepEqual(call.Parameters, want) {
		t.Errorf("parameters = %#v, want %#v", call.Parameters, want)
	}

	doc = inlineDoc(t, head10+`workflows:
  - workflowId: w
    inputs:
      type: object
      properties:
        user: {type: string, default: anonymous}
    steps:
      - stepId: a
        operationId: loginUser
        parameters:
          - {name: username, in: query, value: $inputs.user}
`)
	if call := firstCall(t, compile(t, doc, "w"), nil); call.Parameters != nil {
		t.Errorf("default applied: %v", call.Parameters)
	}
}

func TestNoInputsSchemaAcceptsAnything(t *testing.T) {
	doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    steps:
      - {stepId: a, operationId: loginUser}
`)
	start(t, compile(t, doc, "w"), map[string]any{"x": []int{1}, "y": struct{ A int }{1}})
}

func TestDeterminism(t *testing.T) {
	w := compile(t, loadDoc(t, "pet-1.1.arazzo.yaml"), "loginUserAndBuyPet")
	run := func() string {
		calls, out := drive(t, start(t, w, petInputs),
			jsonResult(200, `"tok"`),
			jsonResult(200, `[{"id": 7, "name": "rex", "status": "available", "a": 1, "b": 2, "c": 3}]`),
			jsonResult(200, `{"id": 99}`),
		)
		b, err := json.Marshal(struct {
			Calls   []engine.Call
			Outcome engine.Outcome
		}{calls, out})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	first := run()
	for range 10 {
		if got := run(); got != first {
			t.Fatalf("runs differ:\n%s\n%s", first, got)
		}
	}
}

func effectsJSON(t *testing.T, effects []engine.Effect) string {
	t.Helper()
	b, err := json.Marshal(effects)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
