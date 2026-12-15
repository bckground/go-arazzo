package engine_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/bckground/go-arazzo/engine"
)

func TestRetry(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		results []engine.Result
		trace   []string
		failure *engine.Failure
	}{
		{
			name:    "delay then success",
			results: []engine.Result{jsonResult(503, `{}`), jsonResult(200, `{}`)},
			trace:   []string{"retry/a#1", "sleep 2s", "retry/a#2"},
		},
		{
			name: "exhausted retry then next action",
			results: []engine.Result{
				jsonResult(503, `{}`),
				jsonResult(503, `{}`),
				jsonResult(503, `{}`),
				jsonResult(200, `{}`),
			},
			trace: []string{"retry/a#1", "sleep 2s", "retry/a#2", "sleep 2s", "retry/a#3", "retry/fallback#1"},
		},
		{
			name:    "default limit is one",
			results: []engine.Result{jsonResult(500, `{}`), jsonResult(500, `{}`), jsonResult(200, `{}`)},
			trace:   []string{"retry/a#1", "retry/a#2", "retry/fallback#1"},
		},
		{
			name: "counters are per action",
			results: []engine.Result{
				jsonResult(503, `{}`),
				jsonResult(500, `{}`),
				jsonResult(503, `{}`),
				jsonResult(200, `{}`),
			},
			trace: []string{"retry/a#1", "sleep 2s", "retry/a#2", "retry/a#3", "sleep 2s", "retry/a#4"},
		},
		{
			name:    "no matching action",
			results: []engine.Result{jsonResult(418, `{}`)},
			trace:   []string{"retry/a#1"},
			failure: &engine.Failure{
				Workflow: "retry",
				Step:     "a",
				Kind:     engine.FailureCriteria,
				Message:  "$statusCode == 200",
			},
		},
		{
			name:    "step detour after the delay",
			results: []engine.Result{jsonResult(401, `{}`), jsonResult(200, `{"token": "t2"}`), jsonResult(200, `{}`)},
			trace:   []string{"retry/a#1", "sleep 1s", "retry/login#1", "retry/a#2"},
		},
		{
			name:    "step detour failure",
			results: []engine.Result{jsonResult(401, `{}`), jsonResult(500, `{}`)},
			trace:   []string{"retry/a#1", "sleep 1s", "retry/login#1"},
			failure: &engine.Failure{Workflow: "retry", Step: "a", Kind: engine.FailureDetour, Message: "login"},
		},
		{
			name:    "workflow detour",
			results: []engine.Result{jsonResult(403, `{}`), jsonResult(200, `{"token": "t3"}`), jsonResult(200, `{}`)},
			trace:   []string{"retry/a#1", "auth/x#1", "retry/a#2"},
		},
		{
			name:    "workflow detour failure",
			results: []engine.Result{jsonResult(403, `{}`), jsonResult(500, `{}`)},
			trace:   []string{"retry/a#1", "auth/x#1"},
			failure: &engine.Failure{Workflow: "retry", Step: "a", Kind: engine.FailureDetour, Message: "auth"},
		},
	}
	w := compile(t, loadDoc(t, "retry.arazzo.yaml"), "retry")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			effects, out := driveEffects(t, start(t, w, nil), tt.results...)
			if got := trace(effects); !slices.Equal(got, tt.trace) {
				t.Errorf("effects = %v, want %v", got, tt.trace)
			}
			checkOutcome(t, out, map[string]any{}, tt.failure)
			for i, e := range effects {
				if e.Sequence() != i+1 {
					t.Errorf("effect %d has seq %d", i, e.Sequence())
				}
			}
		})
	}
}

func TestRetryUsesDetourContext(t *testing.T) {
	t.Parallel()
	w := compile(t, loadDoc(t, "retry.arazzo.yaml"), "retry")
	effects, _ := driveEffects(t, start(t, w, nil),
		jsonResult(401, `{}`), jsonResult(200, `{"token": "t2"}`),
		jsonResult(403, `{}`), jsonResult(200, `{"token": "t3"}`),
		jsonResult(200, `{}`))
	last := effects[len(effects)-1].(engine.Call)
	want := []engine.Parameter{
		{Name: "username", In: "query", Value: "t2"},
		{Name: "password", In: "query", Value: "t3"},
	}
	if last.Attempt != 3 || !reflect.DeepEqual(last.Parameters, want) {
		t.Errorf("last call = %+v, want attempt 3 with %+v", last, want)
	}
}

func TestRetryDelay(t *testing.T) {
	t.Parallel()
	const now = "Wed, 09 Dec 2026 10:00:00 GMT"
	tests := []struct {
		name    string
		max     time.Duration
		headers map[string][]string
		err     string
		want    time.Duration // 0: no Sleep
	}{
		{name: "retryAfter", want: 2 * time.Second},
		{name: "no response", err: "reset", want: 2 * time.Second},
		{name: "seconds", headers: map[string][]string{"Retry-After": {"5"}}, want: 5 * time.Second},
		{name: "seconds, lower-case name", headers: map[string][]string{"retry-after": {"7"}}, want: 7 * time.Second},
		{name: "first value", headers: map[string][]string{"Retry-After": {"3", "9"}}, want: 3 * time.Second},
		{name: "zero seconds", headers: map[string][]string{"Retry-After": {"0"}}, want: 0},
		{
			name:    "date",
			headers: map[string][]string{"Retry-After": {"Wed, 09 Dec 2026 10:00:10 GMT"}, "Date": {now}},
			want:    10 * time.Second,
		},
		{
			name:    "date, RFC 850",
			headers: map[string][]string{"Retry-After": {"Wednesday, 09-Dec-26 10:00:04 GMT"}, "Date": {now}},
			want:    4 * time.Second,
		},
		{
			name:    "past date",
			headers: map[string][]string{"Retry-After": {"Wed, 09 Dec 2026 09:59:00 GMT"}, "Date": {now}},
			want:    0,
		},
		{
			name:    "date without Date header",
			headers: map[string][]string{"Retry-After": {"Wed, 09 Dec 2026 10:00:10 GMT"}},
			want:    2 * time.Second,
		},
		{
			name:    "date with invalid Date header",
			headers: map[string][]string{"Retry-After": {"Wed, 09 Dec 2026 10:00:10 GMT"}, "Date": {"yesterday"}},
			want:    2 * time.Second,
		},
		{name: "invalid value", headers: map[string][]string{"Retry-After": {"-5"}}, want: 2 * time.Second},
		{name: "decimal value", headers: map[string][]string{"Retry-After": {"1.5"}}, want: 2 * time.Second},
		{name: "seconds clamped", headers: map[string][]string{"Retry-After": {"3600"}}, want: time.Minute},
		{
			name:    "huge seconds clamped",
			headers: map[string][]string{"Retry-After": {"99999999999999999999"}},
			want:    time.Minute,
		},
		{
			name:    "date clamped",
			headers: map[string][]string{"Retry-After": {"Thu, 10 Dec 2026 10:00:00 GMT"}, "Date": {now}},
			want:    time.Minute,
		},
		{name: "retryAfter clamped", max: time.Second, want: time.Second},
	}
	doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        successCriteria:
          - condition: $statusCode == 200
        onFailure:
          - {name: again, type: retry, retryAfter: 2}
`)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testConfig
			if tt.max > 0 {
				cfg.MaxRetryDelay = tt.max
			}
			w, err := engine.Compile(context.Background(), doc, "w", cfg)
			if err != nil {
				t.Fatal(err)
			}
			m := start(t, w, nil)
			res := engine.Result{Status: 503, Headers: tt.headers, Err: tt.err}
			if err := m.Deliver(1, res); err != nil {
				t.Fatal(err)
			}
			next := m.Pending()[0]
			if tt.want == 0 {
				if c, ok := next.(engine.Call); !ok || c.Attempt != 2 || c.Seq != 2 {
					t.Errorf("next = %+v, want the second attempt", next)
				}
				return
			}
			if s, ok := next.(engine.Sleep); !ok || s != (engine.Sleep{Seq: 2, Duration: tt.want}) {
				t.Errorf("next = %+v, want Sleep{2, %v}", next, tt.want)
			}
		})
	}
}

func TestWakeAndDeliverKinds(t *testing.T) {
	t.Parallel()
	w := compile(t, loadDoc(t, "retry.arazzo.yaml"), "retry")
	m := start(t, w, nil)
	if err := m.Wake(1); !errors.Is(err, engine.ErrStaleEffect) {
		t.Errorf("Wake(call) = %v, want ErrStaleEffect", err)
	}
	if err := m.Deliver(1, jsonResult(503, `{}`)); err != nil {
		t.Fatal(err)
	}
	before := effectsJSON(t, m.Pending())
	if err := m.Deliver(2, jsonResult(200, `{}`)); !errors.Is(err, engine.ErrStaleEffect) {
		t.Errorf("Deliver(sleep) = %v, want ErrStaleEffect", err)
	}
	if err := m.Wake(3); !errors.Is(err, engine.ErrStaleEffect) {
		t.Errorf("Wake(3) = %v, want ErrStaleEffect", err)
	}
	if after := effectsJSON(t, m.Pending()); after != before {
		t.Errorf("stale answers changed pending:\n%s\n%s", before, after)
	}
	if err := m.Wake(2); err != nil {
		t.Fatal(err)
	}
	if err := m.Wake(2); !errors.Is(err, engine.ErrStaleEffect) {
		t.Errorf("second Wake(2) = %v, want ErrStaleEffect", err)
	}
	if c, ok := m.Pending()[0].(engine.Call); !ok || c.Seq != 3 || c.Attempt != 2 {
		t.Errorf("pending after wake = %+v", m.Pending())
	}
}

func TestRetryCounterResetsWhenControlLeaves(t *testing.T) {
	t.Parallel()
	doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        successCriteria:
          - condition: $statusCode == 200
        onFailure:
          - {name: again, type: retry, criteria: [{condition: $statusCode == 500}]}
          - {name: away, type: goto, stepId: b}
      - stepId: b
        operationId: loginUser
        onSuccess:
          - {name: back, type: goto, stepId: a, criteria: [{condition: $response.body#/back == true}]}
`)
	effects, out := driveEffects(t, start(t, compile(t, doc, "w"), nil),
		jsonResult(500, `{}`), jsonResult(500, `{}`), jsonResult(200, `{"back": true}`),
		jsonResult(500, `{}`), jsonResult(200, `{}`), jsonResult(200, `{}`))
	want := []string{"w/a#1", "w/a#2", "w/b#1", "w/a#1", "w/a#2", "w/b#1"}
	if got := trace(effects); !slices.Equal(got, want) {
		t.Errorf("effects = %v, want %v", got, want)
	}
	checkOutcome(t, out, map[string]any{}, nil)
}

func TestDetourWorkflowInvalidInputs(t *testing.T) {
	t.Parallel()
	doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        successCriteria:
          - condition: $statusCode == 200
        onFailure:
          - {name: again, type: retry, workflowId: strict}
  - workflowId: strict
    inputs: {type: object, minProperties: 1}
    steps:
      - {stepId: b, operationId: loginUser}
`)
	effects, out := driveEffects(t, start(t, compile(t, doc, "w"), nil), jsonResult(500, `{}`))
	if len(effects) != 1 {
		t.Errorf("effects = %v, want one call", trace(effects))
	}
	checkOutcome(t, out, nil, &engine.Failure{Workflow: "w", Step: "a", Kind: engine.FailureInput, Message: "strict"})
}
