package engine_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bckground/go-arazzo/engine"
)

// petDocIn writes the pet-1.0 fixture and its OpenAPI document to dir, the
// latter edited by edit, and loads them from there.
func petDocIn(t *testing.T, dir string, edit func(string) string) engine.Document {
	t.Helper()
	for _, name := range []string{"pet-1.0.arazzo.yaml", "petstore.openapi.yaml"} {
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		if name == "petstore.openapi.yaml" {
			data = []byte(edit(string(data)))
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "pet-1.0.arazzo.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return parseDoc(t, path, bytes.NewReader(data))
}

func snapshot(t *testing.T, m *engine.Machine) []byte {
	t.Helper()
	b, err := m.Snapshot()
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	return b
}

func restore(t *testing.T, w *engine.Workflow, b []byte) *engine.Machine {
	t.Helper()
	m, err := w.Restore(b)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	return m
}

// snapshotField decodes one top-level field of a snapshot.
func snapshotField(t *testing.T, b []byte, name string) string {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	return string(fields[name])
}

func TestRestoreAcceptsAnotherCompilation(t *testing.T) {
	t.Parallel()
	doc := loadDoc(t, "pet-1.0.arazzo.yaml")
	w := compile(t, doc, "loginUserAndRetrievePet")
	m := start(t, w, petInputs)
	b := snapshot(t, m)
	fp := snapshotField(t, b, "fingerprint")
	restore(t, compile(t, doc, "loginUserAndRetrievePet"), b)
	for range 5 {
		other := compile(t, petDocIn(t, t.TempDir(), func(s string) string { return s }), "loginUserAndRetrievePet")
		r := restore(t, other, b)
		if !reflect.DeepEqual(r.Pending(), m.Pending()) {
			t.Errorf("pending = %+v, want %+v", r.Pending(), m.Pending())
		}
		if got := snapshotField(t, snapshot(t, start(t, other, petInputs)), "fingerprint"); got != fp {
			t.Errorf("fingerprint = %s, want %s", got, fp)
		}
	}
}

func TestRestoreRejectsMismatch(t *testing.T) {
	t.Parallel()
	const src = head10 + `workflows:
  - workflowId: w
    steps:
      - {stepId: a, operationId: loginUser, parameters: [{name: username, in: query, value: ada}]}
  - workflowId: v
    steps:
      - {stepId: a, operationId: loginUser, parameters: [{name: username, in: query, value: ada}]}
`
	ctx := context.Background()
	doc := inlineDoc(t, src)
	b := snapshot(t, start(t, compile(t, doc, "w"), nil))
	var fields map[string]any
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	fields["version"] = 1
	otherVersion, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	otherConfig, err := engine.Compile(ctx, doc, "w", engine.Config{MaxRetryDelay: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	otherSource, err := engine.Compile(ctx, petDocIn(t, t.TempDir(), func(s string) string {
		return strings.Replace(s, "/user/login:", "/user/signin:", 1)
	}), "loginUserAndRetrievePet", testConfig)
	if err != nil {
		t.Fatal(err)
	}
	petSnap := snapshot(
		t,
		start(t, compile(t, loadDoc(t, "pet-1.0.arazzo.yaml"), "loginUserAndRetrievePet"), petInputs),
	)
	tests := []struct {
		name     string
		w        *engine.Workflow
		snapshot []byte
	}{
		{"other workflow ID", compile(t, doc, "v"), b},
		{"other config", otherConfig, b},
		{"other document", compile(t, inlineDoc(t, strings.Replace(src, "value: ada", "value: bob", 1)), "w"), b},
		{"other source document", otherSource, petSnap},
		{"other format version", compile(t, doc, "w"), otherVersion},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := tt.w.Restore(tt.snapshot); !errors.Is(err, engine.ErrSnapshotMismatch) {
				t.Errorf("Restore = %v, want ErrSnapshotMismatch", err)
			}
		})
	}
	if _, err := compile(t, doc, "w").Restore([]byte(`{`)); err == nil {
		t.Error("Restore of malformed JSON succeeded")
	}
}

func TestSnapshotPreservesNumbers(t *testing.T) {
	t.Parallel()
	doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    inputs: {type: object, properties: {big: {type: integer}}}
    steps:
      - stepId: a
        operationId: loginUser
        parameters:
          - {name: username, in: query, value: $inputs.big}
        outputs:
          body: $response.body
      - stepId: b
        operationId: loginUser
    outputs:
      in: $inputs.big
      body: $steps.a.outputs.body
`)
	w := compile(t, doc, "w")
	const big = "9007199254740993" // 2^53 + 1
	m := start(t, w, map[string]any{"big": json.Number(big)})
	m = restore(t, w, snapshot(t, m))
	if p := m.Pending()[0].(engine.Call).Parameters[0].Value; p != json.Number(big) {
		t.Errorf("parameter = %#v, want json.Number(%s)", p, big)
	}
	if err := m.Deliver(1, jsonResult(200, `{"n": 18446744073709551617, "f": 1.50}`)); err != nil {
		t.Fatal(err)
	}
	m = restore(t, w, snapshot(t, m))
	if err := m.Deliver(2, jsonResult(200, `{}`)); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"in":   json.Number(big),
		"body": map[string]any{"n": json.Number("18446744073709551617"), "f": json.Number("1.50")},
	}
	out, _ := m.Outcome()
	if out.Failure != nil || !reflect.DeepEqual(out.Outputs, want) {
		t.Errorf("outcome = %#v, want outputs %#v", out, want)
	}
}

// TestSnapshotOfFinishedMachines covers every way a machine finishes: frames
// and pending effects serialise as empty arrays, and a restored machine keeps
// the outcome.
func TestSnapshotOfFinishedMachines(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		src     string
		results []engine.Result
	}{
		{"success", head10 + `workflows:
  - workflowId: w
    steps:
      - {stepId: a, operationId: loginUser, outputs: {body: $response.body}}
    outputs:
      body: $steps.a.outputs.body
`, []engine.Result{jsonResult(200, `{}`)}},
		{"failure without effects", head10 + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: addPet
        requestBody:
          payload: {name: x}
          replacements:
            - {target: /missing/deep, value: y}
`, nil},
		{"loop guard", head10 + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: addPet
        requestBody:
          payload: {name: x}
          replacements:
            - {target: /missing/deep, value: y}
        onFailure:
          - {name: again, type: goto, stepId: a}
`, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := compile(t, inlineDoc(t, tt.src), "w")
			m := start(t, w, nil)
			_, want := driveEffects(t, m, tt.results...)
			b := snapshot(t, m)
			for _, field := range []string{"frames", "pending"} {
				if got := snapshotField(t, b, field); got != "[]" {
					t.Errorf("%s = %s, want []", field, got)
				}
			}
			r := restore(t, w, b)
			if got, ok := r.Outcome(); !ok || !reflect.DeepEqual(got, want) {
				t.Errorf("outcome = %+v, %v; want %+v", got, ok, want)
			}
			if p := r.Pending(); len(p) != 0 {
				t.Errorf("pending = %v", p)
			}
			if again := snapshot(t, r); !bytes.Equal(again, b) {
				t.Errorf("snapshot of restored machine:\n%s\nwant\n%s", again, b)
			}
		})
	}
}

// refDoc writes a document whose OpenAPI path item is an external reference to
// an operation with the given method, and loads it.
func refDoc(t *testing.T, method string) engine.Document {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"main.arazzo.yaml": `arazzo: 1.0.1
info: {title: t, version: "1"}
sourceDescriptions:
  - {name: api, url: ./api.openapi.yaml, type: openapi}
workflows:
  - workflowId: w
    steps:
      - {stepId: a, operationId: login}
`,
		"api.openapi.yaml": `openapi: 3.1.0
info: {title: API, version: "1"}
paths:
  /login:
    $ref: ./paths.yaml#/login
`,
		"paths.yaml": `login:
  ` + method + `:
    operationId: login
    responses:
      "200": {description: ok}
`,
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "main.arazzo.yaml")
	return parseDoc(t, path, strings.NewReader(files["main.arazzo.yaml"]))
}

func TestFingerprintCoversExternalReferences(t *testing.T) {
	t.Parallel()
	get, post := compile(t, refDoc(t, "get"), "w"), compile(t, refDoc(t, "post"), "w")
	m := start(t, get, nil)
	if c := m.Pending()[0].(engine.Call); c.Operation.Method != "GET" {
		t.Fatalf("method = %s, want GET", c.Operation.Method)
	}
	b := snapshot(t, m)
	other := snapshotField(t, snapshot(t, start(t, post, nil)), "fingerprint")
	if fp := snapshotField(t, b, "fingerprint"); fp == other {
		t.Errorf("fingerprints equal: %s", fp)
	}
	if _, err := post.Restore(b); !errors.Is(err, engine.ErrSnapshotMismatch) {
		t.Errorf("Restore = %v, want ErrSnapshotMismatch", err)
	}
	restore(t, compile(t, refDoc(t, "get"), "w"), b)
}

// TestInvalidUTF8NeverEntersState: JSON cannot carry invalid UTF-8, so the
// machine replaces it at ingest, as JSON would, and snapshots change nothing.
// A machine restored before and after the first delivery ends as the
// uninterrupted one.
func TestInvalidUTF8NeverEntersState(t *testing.T) {
	t.Parallel()
	const bad, fixed = "a\xffb", "a�b"
	doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    inputs: {type: object, properties: {name: {type: string}, obj: {type: object}}}
    steps:
      - stepId: a
        operationId: loginUser
        outputs: {body: $response.body, header: $response.header.X-Bad, url: $url}
      - {stepId: b, operationId: loginUser}
    outputs:
      in: $inputs.name
      obj: $inputs.obj
      body: $steps.a.outputs.body
      header: $steps.a.outputs.header
      url: $steps.a.outputs.url
`)
	w := compile(t, doc, "w")
	outputs := func(name string, v any) map[string]any {
		out := map[string]any{"in": nil, "obj": nil, "body": nil, "header": nil, "url": nil}
		out[name] = v
		return out
	}
	tests := []struct {
		name   string
		inputs map[string]any
		result engine.Result
		want   engine.Outcome
	}{
		{
			"input",
			map[string]any{"name": bad},
			engine.Result{Status: 200},
			engine.Outcome{Outputs: outputs("in", fixed)},
		},
		{
			"input key",
			map[string]any{"obj": map[string]any{bad: "x"}},
			engine.Result{Status: 200},
			engine.Outcome{Outputs: outputs("obj", map[string]any{fixed: "x"})},
		},
		{
			"text body", nil,
			engine.Result{Status: 200, ContentType: "text/plain", Body: []byte(bad)},
			engine.Outcome{Outputs: outputs("body", fixed)},
		},
		{
			"header value", nil,
			engine.Result{Status: 200, Headers: map[string][]string{"X-Bad": {bad}}},
			engine.Outcome{Outputs: outputs("header", fixed)},
		},
		{"url", nil, engine.Result{Status: 200, URL: bad}, engine.Outcome{Outputs: outputs("url", fixed)}},
		{
			"error",
			nil,
			engine.Result{Err: bad},
			engine.Outcome{
				Failure: &engine.Failure{Workflow: "w", Step: "a", Kind: engine.FailureCall, Message: fixed},
			},
		},
	}
	roundTrip := func(t *testing.T, m *engine.Machine) *engine.Machine {
		t.Helper()
		b := snapshot(t, m)
		r := restore(t, w, b)
		if again := snapshot(t, r); !bytes.Equal(again, b) {
			t.Errorf("snapshot of restored machine:\n%s\nwant\n%s", again, b)
		}
		return r
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := start(t, w, tt.inputs)
			r := roundTrip(t, m)
			for _, m := range []*engine.Machine{m, r} {
				if err := m.Deliver(1, tt.result); err != nil {
					t.Fatal(err)
				}
			}
			r = roundTrip(t, r)
			for _, m := range []*engine.Machine{m, r} {
				if _, done := m.Outcome(); !done {
					if err := m.Deliver(2, jsonResult(200, `{}`)); err != nil {
						t.Fatal(err)
					}
				}
			}
			got, _ := m.Outcome()
			if gotR, _ := r.Outcome(); !reflect.DeepEqual(gotR, got) {
				t.Errorf("restored outcome = %#v, uninterrupted %#v", gotR, got)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("outcome = %#v, want %#v", got, tt.want)
			}
		})
	}
}

// TestFingerprintCoversAsyncAPIChannels: the Arazzo document is unchanged; the
// operation's channel in the AsyncAPI document differs.
func TestFingerprintCoversAsyncAPIChannels(t *testing.T) {
	t.Parallel()
	doc := func(channel string) engine.Document {
		dir := t.TempDir()
		files := map[string]string{
			"main.arazzo.yaml": `arazzo: 1.1.0
info: {title: t, version: "1"}
sourceDescriptions:
  - {name: api, url: ./api.asyncapi.yaml, type: asyncapi}
workflows:
  - workflowId: w
    steps:
      - {stepId: a, operationId: notify, action: send}
`,
			"api.asyncapi.yaml": `asyncapi: 3.0.0
info: {title: API, version: "1"}
channels:
  first: {address: first}
  second: {address: second}
operations:
  notify:
    action: send
    channel: {$ref: '#/channels/` + channel + `'}
`,
		}
		for name, src := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return parseDoc(t, filepath.Join(dir, "main.arazzo.yaml"), strings.NewReader(files["main.arazzo.yaml"]))
	}
	first, second := compile(t, doc("first"), "w"), compile(t, doc("second"), "w")
	m := start(t, first, nil)
	if c := m.Pending()[0].(engine.Call); c.Operation.Channel != "first" || c.Kind != engine.KindSend {
		t.Fatalf("call = %+v, want a send on channel first", c)
	}
	if _, err := second.Restore(snapshot(t, m)); !errors.Is(err, engine.ErrSnapshotMismatch) {
		t.Errorf("Restore = %v, want ErrSnapshotMismatch", err)
	}
}

// TestRestoreRejectsInvalidState edits a valid snapshot of a machine with a
// completed dependency, an in-flight receive and a sub-workflow frame.
func TestRestoreRejectsInvalidState(t *testing.T) {
	t.Parallel()
	w := compile(t, inlineDoc(t, `arazzo: 1.1.0
info: {title: t, version: "1"}
sourceDescriptions:
  - {name: petstore, url: ./petstore.openapi.yaml, type: openapi}
  - {name: orders, url: ./orders.asyncapi.yaml, type: asyncapi}
workflows:
  - workflowId: w
    dependsOn: [d]
    steps:
      - stepId: confirm
        operationId: $sourceDescriptions.orders.confirmOrder
        action: receive
        correlationId: r1
      - {stepId: sub, workflowId: v}
  - workflowId: d
    steps:
      - {stepId: a, operationId: $sourceDescriptions.petstore.loginUser}
  - workflowId: v
    steps:
      - {stepId: b, operationId: $sourceDescriptions.petstore.loginUser}
`), "w")
	m := start(t, w, nil)
	if err := m.Deliver(1, jsonResult(200, `{}`)); err != nil {
		t.Fatal(err)
	}
	if got, want := trace(m.Pending()), []string{"w/confirm#1", "v/b#1"}; !slices.Equal(got, want) {
		t.Fatalf("pending = %v, want %v", got, want)
	}
	valid := snapshot(t, m)
	restore(t, w, valid)

	type state = map[string]any
	frame := func(s state, i int) state { return s["frames"].([]any)[i].(state) }
	pending := func(s state, i int) state { return s["pending"].([]any)[i].(state) }
	tests := []struct {
		name string
		edit func(state)
		want string // substring of the error
	}{
		{"header only", func(s state) {
			for k := range s {
				if k != "version" && k != "fingerprint" {
					delete(s, k)
				}
			}
		}, "outcome or frames"},
		{"outcome and frames", func(s state) { s["outcome"] = state{"outputs": state{}} }, "outcome or frames"},
		{
			"outcome and pending",
			func(s state) { s["outcome"], s["frames"] = state{"outputs": state{}}, []any{} },
			"pending",
		},
		{"no completed map", func(s state) { delete(s, "completed") }, "completed"},
		{"unknown completed workflow", func(s state) { s["completed"].(state)["nope"] = state{} }, "nope"},
		{"unknown frame workflow", func(s state) { frame(s, 1)["workflow"] = "nope" }, "nope"},
		{
			"unknown replaced workflow",
			func(s state) { frame(s, 1)["replaced"] = []any{state{"workflow": "nope"}} },
			"nope",
		},
		{"no step outputs", func(s state) { frame(s, 0)["outputs"] = nil }, "outputs"},
		{"step past the end", func(s state) { frame(s, 1)["step"] = 2 }, "step 2"},
		{"negative step", func(s state) { frame(s, 1)["step"] = -1 }, "step -1"},
		{"dependency out of range", func(s state) { frame(s, 0)["deps"] = 2 }, "dependency 2"},
		{"join step out of range", func(s state) { frame(s, 0)["join"] = state{"step": 3, "attempt": 1} }, "step 3"},
		{"detour step out of range", func(s state) { frame(s, 0)["detour"] = state{"step": 2} }, "detour step 2"},
		{"unknown detour workflow", func(s state) {
			frame(s, 0)["detour"] = state{"step": -1, "workflow": "nope", "running": true}
		}, "nope"},
		{"detour after the last step", func(s state) {
			f := frame(s, 1)
			f["step"], f["detour"] = 1, state{"step": 0}
		}, "detour"},
		{
			"in-flight step out of range",
			func(s state) { frame(s, 0)["inFlight"].([]any)[0].(state)["step"] = 5 },
			"step 5",
		},
		{"settled step out of range", func(s state) {
			inf := frame(s, 0)["inFlight"].([]any)[0].(state)
			inf["step"], inf["settled"] = 5, state{"outputs": state{}}
		}, "step 5"},
		{"caller after its last step", func(s state) { frame(s, 0)["step"] = 2 }, "caller"},
		{"awaited step after the last", func(s state) { frame(s, 1)["step"] = 1 }, "awaits"},
		{"empty effect", func(s state) { s["pending"].([]any)[1] = state{} }, "effect"},
		{"duplicate seq", func(s state) { pending(s, 1)["call"].(state)["seq"] = 2 }, "seq 2"},
		{"seq not below next", func(s state) { s["nextSeq"] = 3 }, "seq 3"},
		{"nothing pending", func(s state) { s["pending"] = []any{} }, "nothing pending"},
		{"two blocking effects", func(s state) {
			s["nextSeq"], s["pending"] = 5, append(s["pending"].([]any), state{"sleep": state{"seq": 4}})
		}, "blocking"},
		{"in-flight call not pending", func(s state) { s["pending"] = s["pending"].([]any)[1:] }, "in-flight"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var s state
			if err := json.Unmarshal(valid, &s); err != nil {
				t.Fatal(err)
			}
			tt.edit(s)
			b, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			_, err = w.Restore(b)
			if !errors.Is(err, engine.ErrSnapshotInvalid) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Restore = %v, want ErrSnapshotInvalid mentioning %q", err, tt.want)
			}
		})
	}
}

// TestRestoreRejectsInvalidCompensationState edits a snapshot taken while a
// compensation runs.
func TestRestoreRejectsInvalidCompensationState(t *testing.T) {
	t.Parallel()
	w := compile(t, loadDoc(t, "compensation.arazzo.yaml"), "linear")
	m := start(t, w, nil)
	for seq, r := range []engine.Result{jsonResult(200, `{}`), jsonResult(200, `{}`), {Err: "down"}} {
		if err := m.Deliver(seq+1, r); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := trace(m.Pending()), []string{"undoB/u#1"}; !slices.Equal(got, want) {
		t.Fatalf("pending = %v, want %v", got, want)
	}
	valid := snapshot(t, m)
	restore(t, w, valid)

	type state = map[string]any
	frame := func(s state, i int) state { return s["frames"].([]any)[i].(state) }
	tests := []struct {
		name string
		edit func(state)
		want string // substring of the error
	}{
		{"unknown target", func(s state) {
			frame(s, 0)["compensations"].([]any)[0].(state)["target"] = "nope"
		}, "compensation target"},
		{
			"compensation of a workflow that is not failing",
			func(s state) { delete(frame(s, 0), "failing") },
			"not failing",
		},
		{"compensation without one noted", func(s state) { delete(frame(s, 0), "compensations") }, "none noted"},
		{"noted in a compensation run", func(s state) {
			frame(s, 1)["compensations"] = frame(s, 0)["compensations"]
		}, "in a compensation run"},
		{"failing workflow on top", func(s state) { s["frames"] = s["frames"].([]any)[:1] }, "runs no compensation"},
		{"stopped without a failed compensation", func(s state) { s["stopped"] = true }, "stopped"},
		{"failing workflow with in-flight steps", func(s state) {
			frame(s, 0)["inFlight"] = []any{state{"step": 2, "seq": 3}}
			s["pending"] = append(s["pending"].([]any), state{"call": state{"seq": 3}})
		}, "has in-flight steps"},
		{"compensations pending after the outcome", func(s state) {
			s["frames"], s["pending"] = []any{}, []any{}
			s["outcome"] = state{"failure": state{"workflow": "linear", "kind": "call"}}
			s["compensations"] = []any{state{"target": "undoA"}}
		}, "pending after the outcome"},
		{"compensations reported after a success", func(s state) {
			s["frames"], s["pending"] = []any{}, []any{}
			s["outcome"] = state{"outputs": state{}, "compensations": []any{state{"target": "undoA"}}}
		}, "without a failure"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var s state
			if err := json.Unmarshal(valid, &s); err != nil {
				t.Fatal(err)
			}
			tt.edit(s)
			b, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			_, err = w.Restore(b)
			if !errors.Is(err, engine.ErrSnapshotInvalid) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Restore = %v, want ErrSnapshotInvalid mentioning %q", err, tt.want)
			}
		})
	}
}

func TestSnapshotFormatVersion(t *testing.T) {
	t.Parallel()
	w := compile(t, loadDoc(t, "compensation.arazzo.yaml"), "linear")
	if got := snapshotField(t, snapshot(t, start(t, w, nil)), "version"); got != "2" {
		t.Errorf("snapshot format version = %s, want 2", got)
	}
}
