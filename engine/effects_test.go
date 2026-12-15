package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bckground/go-arazzo/engine"
)

const big = "9007199254740993" // 2^53 + 1

func TestCallJSONRoundTrip(t *testing.T) {
	t.Parallel()
	in := engine.Call{
		Seq:      3,
		Workflow: "wf",
		Step:     "s1",
		Attempt:  2,
		Source:   "petstore",
		Kind:     engine.KindHTTP,
		Operation: engine.Operation{
			ID: "getPet", Method: "GET", Path: "/pets/{id}",
		},
		Parameters: []engine.Parameter{{Name: "id", In: "path", Value: json.Number(big)}},
		Body: &engine.Body{
			ContentType: "application/json",
			Payload:     map[string]any{"n": json.Number(big), "l": []any{json.Number(big), "x", nil, true}},
		},
		CorrelationID: json.Number(big),
		Timeout:       1500 * time.Millisecond,
		Security: []engine.SecurityRequirement{{
			{Key: "k", Type: "http", Scheme: "bearer", BearerFormat: "JWT", Scopes: []string{"a"}},
		}},
	}
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"correlationId"`, `"bearerFormat"`, `"contentType"`, `"timeout":1500000000`} {
		if !strings.Contains(string(data), key) {
			t.Errorf("missing %s in %s", key, data)
		}
	}
	var out engine.Call
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Errorf("round trip mismatch:\n in: %#v\nout: %#v", in, out)
	}
}

func TestOutcomeJSONRoundTrip(t *testing.T) {
	t.Parallel()
	tests := map[string]engine.Outcome{
		"outputs": {Outputs: map[string]any{"id": json.Number(big), "xs": []any{json.Number("1")}}},
		"failure": {Failure: &engine.Failure{Workflow: "w", Step: "s", Kind: "criteria", Message: "m"}},
	}
	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			data, err := json.Marshal(in)
			if err != nil {
				t.Fatal(err)
			}
			var out engine.Outcome
			if err := json.Unmarshal(data, &out); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(in, out) {
				t.Errorf("round trip mismatch:\n in: %#v\nout: %#v", in, out)
			}
		})
	}
}

type fakeClient struct{ res engine.Result }

func (f fakeClient) Do(context.Context, engine.Call) (engine.Result, error) { return f.res, nil }

func TestClientsDo(t *testing.T) {
	t.Parallel()
	clients := engine.Clients{
		"a": fakeClient{engine.Result{Status: 200}},
		"b": fakeClient{engine.Result{Status: 404}},
	}
	tests := []struct {
		source  string
		status  int
		wantErr bool
	}{
		{"a", 200, false},
		{"b", 404, false},
		{"c", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.source, func(t *testing.T) {
			res, err := clients.Do(context.Background(), engine.Call{Source: tt.source})
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if res.Status != tt.status {
				t.Errorf("status = %d, want %d", res.Status, tt.status)
			}
		})
	}
}

func TestEffectsImplementEffect(t *testing.T) {
	t.Parallel()
	effects := []engine.Effect{engine.Call{Seq: 4}, engine.Sleep{Seq: 5}}
	for i, want := range []int{4, 5} {
		if got := effects[i].Sequence(); got != want {
			t.Errorf("effects[%d].Sequence() = %d, want %d", i, got, want)
		}
	}
}

func TestErrors(t *testing.T) {
	t.Parallel()
	var (
		cfg  error = &engine.ConfigError{Field: "f", Message: "bad"}
		comp error = &engine.CompileError{Findings: []engine.Finding{
			{Workflow: "w", Message: "a", Err: engine.ErrUnsupported},
			{Workflow: "w", Message: "b"},
		}}
		miss error = &engine.MissingClientsError{Missing: []engine.Requirement{{Source: "z"}, {Source: "a"}}}
		in   error = &engine.InputError{Workflow: "w", Message: "bad"}
		wf   error = &engine.WorkflowError{Failure: engine.Failure{Workflow: "w", Step: "s", Message: "boom"}}
	)

	t.Run("messages", func(t *testing.T) {
		tests := []struct {
			err  error
			want []string
		}{
			{cfg, []string{"f", "bad"}},
			{comp, []string{"a", "b"}},
			{miss, []string{"a, z"}},
			{in, []string{"w", "bad"}},
			{wf, []string{"w", "s", "boom"}},
		}
		for _, tt := range tests {
			for _, w := range tt.want {
				if !strings.Contains(tt.err.Error(), w) {
					t.Errorf("%T message %q lacks %q", tt.err, tt.err.Error(), w)
				}
			}
		}
	})

	t.Run("missing clients does not reorder input", func(t *testing.T) {
		m := &engine.MissingClientsError{Missing: []engine.Requirement{{Source: "z"}, {Source: "a"}}}
		_ = m.Error()
		if m.Missing[0].Source != "z" {
			t.Error("Error mutated Missing")
		}
	})

	t.Run("is", func(t *testing.T) {
		if !errors.Is(comp, engine.ErrUnsupported) {
			t.Error("CompileError should match ErrUnsupported")
		}
		if errors.Is(comp, engine.ErrStaleEffect) {
			t.Error("CompileError must not match ErrStaleEffect")
		}
		if errors.Is(&engine.CompileError{Findings: []engine.Finding{{Message: "x"}}}, engine.ErrUnsupported) {
			t.Error("finding without cause must not match")
		}
	})

	t.Run("as", func(t *testing.T) {
		tests := []struct {
			name string
			err  error
			ok   func(error) bool
		}{
			{"config", cfg, func(e error) bool { var t *engine.ConfigError; return errors.As(e, &t) }},
			{"compile", comp, func(e error) bool { var t *engine.CompileError; return errors.As(e, &t) }},
			{"missing", miss, func(e error) bool { var t *engine.MissingClientsError; return errors.As(e, &t) }},
			{"input", in, func(e error) bool { var t *engine.InputError; return errors.As(e, &t) }},
			{"workflow", wf, func(e error) bool { var t *engine.WorkflowError; return errors.As(e, &t) }},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				if !tt.ok(fmt.Errorf("wrapped: %w", tt.err)) {
					t.Error("errors.As failed")
				}
				if !tt.ok(tt.err) {
					t.Error("errors.As failed on unwrapped")
				}
			})
		}
		var c *engine.ConfigError
		if errors.As(wf, &c) {
			t.Error("WorkflowError must not match ConfigError")
		}
	})
}
