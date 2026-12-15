package engine_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/bckground/go-arazzo/engine"
)

// message is a delivered AsyncAPI message with a JSON payload.
func message(payload string) engine.Result {
	return engine.Result{ContentType: "application/json", Body: []byte(payload)}
}

// delivery answers the pending call rendered as label, then expects pending.
type delivery struct {
	label   string
	result  engine.Result
	pending []string
}

// deliver answers the pending call rendered as label.
func deliver(t *testing.T, m *engine.Machine, label string, r engine.Result) engine.Call {
	t.Helper()
	for _, e := range m.Pending() {
		if c, ok := e.(engine.Call); ok && trace([]engine.Effect{c})[0] == label {
			if err := m.Deliver(c.Seq, r); err != nil {
				t.Fatalf("deliver %s: %v", label, err)
			}
			return c
		}
	}
	t.Fatalf("%s not pending in %v", label, trace(m.Pending()))
	return engine.Call{}
}

func TestReceiveSteps(t *testing.T) {
	t.Parallel()
	ok := message(`{"status": "ok", "orderId": 7, "shipmentId": 9}`)
	bad := message(`{"status": "bad"}`)
	tests := []struct {
		name       string
		workflow   string
		start      []string // pending after Start
		deliveries []delivery
		outputs    map[string]any
		failure    *engine.Failure
	}{
		{
			name: "receive before send, joined by dependsOn", workflow: "early",
			start: []string{"early/confirm#1", "early/place#1"},
			deliveries: []delivery{
				{"early/place#1", jsonResult(200, `{}`), []string{"early/confirm#1"}},
				{"early/confirm#1", ok, []string{"early/check#1"}},
				{"early/check#1", jsonResult(200, `{}`), nil},
			},
			outputs: map[string]any{"orderId": json.Number("7")},
		},
		{
			name: "settled before the join", workflow: "early",
			start: []string{"early/confirm#1", "early/place#1"},
			deliveries: []delivery{
				{"early/confirm#1", ok, []string{"early/place#1"}},
				{"early/place#1", jsonResult(200, `{}`), []string{"early/check#1"}},
				{"early/check#1", jsonResult(200, `{}`), nil},
			},
			outputs: map[string]any{"orderId": json.Number("7")},
		},
		{
			name:     "failure surfaces only at the join",
			workflow: "early",
			start:    []string{"early/confirm#1", "early/place#1"},
			deliveries: []delivery{
				{"early/confirm#1", bad, []string{"early/place#1"}},
				{"early/place#1", jsonResult(200, `{}`), nil},
			},
			failure: &engine.Failure{
				Workflow: "early",
				Step:     "confirm",
				Kind:     engine.FailureCriteria,
				Message:  "status",
			},
		},
		{
			name: "output reference join", workflow: "refjoin",
			start: []string{"refjoin/confirm#1", "refjoin/ping#1"},
			deliveries: []delivery{
				{"refjoin/ping#1", jsonResult(200, `{}`), []string{"refjoin/confirm#1"}},
				{"refjoin/confirm#1", ok, []string{"refjoin/lookup#1"}},
				{"refjoin/lookup#1", jsonResult(200, `{}`), nil},
			},
			outputs: map[string]any{},
		},
		{
			name: "two receives, first completes first", workflow: "pair",
			start: []string{"pair/confirm#1", "pair/ship#1"},
			deliveries: []delivery{
				{"pair/confirm#1", ok, []string{"pair/ship#1"}},
				{"pair/ship#1", ok, nil},
			},
			outputs: map[string]any{"orderId": json.Number("7"), "shipmentId": json.Number("9")},
		},
		{
			name: "two receives, second completes first", workflow: "pair",
			start: []string{"pair/confirm#1", "pair/ship#1"},
			deliveries: []delivery{
				{"pair/ship#1", ok, []string{"pair/confirm#1"}},
				{"pair/confirm#1", ok, nil},
			},
			outputs: map[string]any{"orderId": json.Number("7"), "shipmentId": json.Number("9")},
		},
		{
			name:     "end joins in document order",
			workflow: "pair",
			start:    []string{"pair/confirm#1", "pair/ship#1"},
			deliveries: []delivery{
				{"pair/ship#1", bad, []string{"pair/confirm#1"}},
				{"pair/confirm#1", bad, nil},
			},
			failure: &engine.Failure{
				Workflow: "pair",
				Step:     "confirm",
				Kind:     engine.FailureCriteria,
				Message:  "status",
			},
		},
		{
			name: "join: success, no action", workflow: "actions",
			start: []string{"actions/confirm#1", "actions/ping#1"},
			deliveries: []delivery{
				{"actions/confirm#1", ok, []string{"actions/ping#1"}},
				{"actions/ping#1", jsonResult(200, `{}`), []string{"actions/use#1"}},
				{"actions/use#1", jsonResult(200, `{}`), []string{"actions/alt#1"}},
				{"actions/alt#1", jsonResult(200, `{}`), nil},
			},
			outputs: map[string]any{"orderId": json.Number("7")},
		},
		{
			name: "join: success end", workflow: "actions",
			start: []string{"actions/confirm#1", "actions/ping#1"},
			deliveries: []delivery{
				{"actions/ping#1", jsonResult(200, `{}`), []string{"actions/confirm#1"}},
				{"actions/confirm#1", message(`{"status": "ok", "next": "end", "orderId": 1}`), nil},
			},
			outputs: map[string]any{"orderId": json.Number("1")},
		},
		{
			name: "join: success goto", workflow: "actions",
			start: []string{"actions/confirm#1", "actions/ping#1"},
			deliveries: []delivery{
				{"actions/ping#1", jsonResult(200, `{}`), []string{"actions/confirm#1"}},
				{
					"actions/confirm#1",
					message(`{"status": "ok", "next": "alt", "orderId": 1}`),
					[]string{"actions/alt#1"},
				},
				{"actions/alt#1", jsonResult(200, `{}`), nil},
			},
			outputs: map[string]any{"orderId": json.Number("1")},
		},
		{
			name: "join: failure retry runs blocking at the join", workflow: "actions",
			start: []string{"actions/confirm#1", "actions/ping#1"},
			deliveries: []delivery{
				{"actions/confirm#1", message(`{"status": "retry"}`), []string{"actions/ping#1"}},
				{"actions/ping#1", jsonResult(200, `{}`), []string{"actions/confirm#2"}},
				{"actions/confirm#2", ok, []string{"actions/use#1"}},
				{"actions/use#1", jsonResult(200, `{}`), []string{"actions/alt#1"}},
				{"actions/alt#1", jsonResult(200, `{}`), nil},
			},
			outputs: map[string]any{"orderId": json.Number("7")},
		},
		{
			name:     "join: failure retry exhausted",
			workflow: "actions",
			start:    []string{"actions/confirm#1", "actions/ping#1"},
			deliveries: []delivery{
				{"actions/ping#1", jsonResult(200, `{}`), []string{"actions/confirm#1"}},
				{"actions/confirm#1", message(`{"status": "retry"}`), []string{"actions/confirm#2"}},
				{"actions/confirm#2", message(`{"status": "retry"}`), nil},
			},
			failure: &engine.Failure{
				Workflow: "actions",
				Step:     "confirm",
				Kind:     engine.FailureCriteria,
				Message:  "status",
			},
		},
		{
			name: "join: failure goto", workflow: "actions",
			start: []string{"actions/confirm#1", "actions/ping#1"},
			deliveries: []delivery{
				{"actions/ping#1", jsonResult(200, `{}`), []string{"actions/confirm#1"}},
				{"actions/confirm#1", message(`{"status": "away"}`), []string{"actions/alt#1"}},
				{"actions/alt#1", jsonResult(200, `{}`), nil},
			},
			outputs: map[string]any{"orderId": nil},
		},
		{
			name:     "join: failure end",
			workflow: "actions",
			start:    []string{"actions/confirm#1", "actions/ping#1"},
			deliveries: []delivery{
				{"actions/confirm#1", message(`{"status": "stop"}`), []string{"actions/ping#1"}},
				{"actions/ping#1", jsonResult(200, `{}`), nil},
			},
			failure: &engine.Failure{
				Workflow: "actions",
				Step:     "confirm",
				Kind:     engine.FailureCriteria,
				Message:  "status",
			},
		},
		{
			name:     "join: call error",
			workflow: "actions",
			start:    []string{"actions/confirm#1", "actions/ping#1"},
			deliveries: []delivery{
				{"actions/confirm#1", engine.Result{Err: "timeout"}, []string{"actions/ping#1"}},
				{"actions/ping#1", jsonResult(200, `{}`), nil},
			},
			failure: &engine.Failure{
				Workflow: "actions",
				Step:     "confirm",
				Kind:     engine.FailureCall,
				Message:  "timeout",
			},
		},
		{
			name: "end join", workflow: "cancel",
			start: []string{"cancel/confirm#1", "cancel/ping#1"},
			deliveries: []delivery{
				{"cancel/ping#1", jsonResult(200, `{}`), []string{"cancel/confirm#1"}},
				{"cancel/confirm#1", ok, nil},
			},
			outputs: map[string]any{},
		},
		{
			name: "sub-workflow joins its own receives", workflow: "outer",
			start: []string{"outer/confirm#1", "inner/ship#1", "inner/ping#1"},
			deliveries: []delivery{
				{"inner/ping#1", jsonResult(200, `{}`), []string{"outer/confirm#1", "inner/ship#1"}},
				{"outer/confirm#1", ok, []string{"inner/ship#1"}},
				{"inner/ship#1", message(`{"shipmentId": 3}`), nil},
			},
			outputs: map[string]any{"orderId": json.Number("7"), "shipmentId": json.Number("3")},
		},
		{
			name: "a receive re-running for its join joins first", workflow: "rerun",
			start: []string{"rerun/first#1", "rerun/second#1"},
			deliveries: []delivery{
				{"rerun/first#1", bad, []string{"rerun/second#1"}},
				{"rerun/second#1", message(`{"ok": true}`), []string{"rerun/first#2"}},
				{"rerun/first#2", ok, nil},
			},
			outputs: map[string]any{},
		},
		{
			name: "starting a receive again joins it", workflow: "again",
			start: []string{"again/confirm#1", "again/ping#1"},
			deliveries: []delivery{
				{"again/ping#1", jsonResult(200, `{"again": true}`), []string{"again/confirm#1"}},
				{"again/confirm#1", message(`{"orderId": 1}`), []string{"again/confirm#1", "again/ping#1"}},
				{"again/ping#1", jsonResult(200, `{}`), []string{"again/confirm#1"}},
				{"again/confirm#1", message(`{"orderId": 2}`), nil},
			},
			outputs: map[string]any{"orderId": json.Number("2")},
		},
	}
	doc := loadDoc(t, "async.arazzo.yaml")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := start(t, compile(t, doc, tt.workflow), nil)
			if got := trace(m.Pending()); !slices.Equal(got, tt.start) {
				t.Fatalf("pending after start = %v, want %v", got, tt.start)
			}
			for _, d := range tt.deliveries {
				deliver(t, m, d.label, d.result)
				if got := trace(m.Pending()); !slices.Equal(got, d.pending) {
					t.Fatalf("after %s: pending = %v, want %v", d.label, got, d.pending)
				}
			}
			out, done := m.Outcome()
			if !done {
				t.Fatal("not finished")
			}
			checkOutcome(t, out, tt.outputs, tt.failure)
		})
	}
}

func TestAsyncExample(t *testing.T) {
	t.Parallel()
	w := compile(t, loadDoc(t, "async.arazzo.yaml"), "example")
	inputs := map[string]any{"correlationId": "c1", "productDetails": map[string]any{"productId": "p1", "quantity": 2}}
	m := start(t, w, inputs)
	send := deliver(t, m, "example/placeOrder#1", engine.Result{})
	wantSend := engine.Call{
		Seq: 1, Workflow: "example", Step: "placeOrder", Attempt: 1, Source: "orders", Kind: engine.KindSend,
		Operation:  engine.Operation{ID: "placeOrder", Channel: "orders"},
		Parameters: []engine.Parameter{{Name: "requestId", In: "header", Value: "c1"}},
		Body: &engine.Body{ContentType: "application/json", Payload: map[string]any{
			"productId": "p1", "quantity": json.Number("2"),
		}},
	}
	if !reflect.DeepEqual(send, wantSend) {
		t.Errorf("send:\n got %+v\nwant %+v", send, wantSend)
	}
	receive := deliver(t, m, "example/confirmOrder#1", message(`{"orderId": "o1"}`))
	wantReceive := engine.Call{
		Seq: 2, Workflow: "example", Step: "confirmOrder", Attempt: 1, Source: "orders", Kind: engine.KindReceive,
		Operation:     engine.Operation{ID: "confirmOrder", Channel: "confirmations"},
		CorrelationID: "c1", Timeout: 6 * time.Second,
	}
	if !reflect.DeepEqual(receive, wantReceive) {
		t.Errorf("receive:\n got %+v\nwant %+v", receive, wantReceive)
	}
	out, _ := m.Outcome()
	checkOutcome(t, out, map[string]any{"orderId": "o1"}, nil)
}

// TestCancelledReceives: workflow failure and goto workflowId cancel in-flight
// receives; their late results are stale and change nothing.
func TestCancelledReceives(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		ping    engine.Result
		pending []string
		failure bool
	}{
		{"workflow failure", jsonResult(500, `{}`), nil, true},
		{"goto workflowId", jsonResult(200, `{"away": true}`), []string{"elsewhere/e#1"}, false},
	}
	w := compile(t, loadDoc(t, "async.arazzo.yaml"), "cancel")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := start(t, w, nil)
			confirm := m.Pending()[0].(engine.Call)
			deliver(t, m, "cancel/ping#1", tt.ping)
			if got := trace(m.Pending()); !slices.Equal(got, tt.pending) {
				t.Fatalf("pending = %v, want %v", got, tt.pending)
			}
			if out, done := m.Outcome(); done != tt.failure || (done && out.Failure == nil) {
				t.Fatalf("outcome = %+v, %v", out, done)
			}
			before := snapshot(t, m)
			if err := m.Deliver(confirm.Seq, message(`{}`)); !errors.Is(err, engine.ErrStaleEffect) {
				t.Errorf("late Deliver = %v, want ErrStaleEffect", err)
			}
			if after := snapshot(t, m); !bytes.Equal(after, before) {
				t.Errorf("late Deliver changed state:\n%s\nwant\n%s", after, before)
			}
		})
	}
}

// TestRetryDetourToReceiveBlocks: a retry detour runs its receive target blocking.
func TestRetryDetourToReceiveBlocks(t *testing.T) {
	t.Parallel()
	doc := inlineDoc(t, headAsync+`workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: $sourceDescriptions.petstore.loginUser
        successCriteria: [{condition: $statusCode == 200}]
        onFailure:
          - {name: again, type: retry, stepId: confirm}
      - stepId: confirm
        operationId: $sourceDescriptions.orders.confirmOrder
        action: receive
`)
	m := start(t, compile(t, doc, "w"), nil)
	deliver(t, m, "w/a#1", jsonResult(500, `{}`))
	if got, want := trace(m.Pending()), []string{"w/confirm#1"}; !slices.Equal(got, want) {
		t.Fatalf("pending = %v, want %v", got, want)
	}
	deliver(t, m, "w/confirm#1", message(`{}`))
	if got, want := trace(m.Pending()), []string{"w/a#2"}; !slices.Equal(got, want) {
		t.Fatalf("pending = %v, want %v (detour done before the retry)", got, want)
	}
}

// TestJoinsBeforeReading: steps join the receives whose outputs they read,
// through inherited parameters too, and so do retry detour targets.
func TestJoinsBeforeReading(t *testing.T) {
	t.Parallel()
	doc := loadDoc(t, "async.arazzo.yaml")
	t.Run("inherited parameter", func(t *testing.T) {
		m := start(t, compile(t, doc, "inherited"), nil)
		if got, want := trace(m.Pending()), []string{"inherited/confirm#1"}; !slices.Equal(got, want) {
			t.Fatalf("pending = %v, want %v", got, want)
		}
		deliver(t, m, "inherited/confirm#1", message(`{"orderId": 5}`))
		use := m.Pending()[0].(engine.Call)
		if want := []engine.Parameter{
			{Name: "petId", In: "path", Value: json.Number("5")},
		}; !reflect.DeepEqual(
			use.Parameters,
			want,
		) {
			t.Errorf("use parameters = %+v, want %+v", use.Parameters, want)
		}
	})
	t.Run("detour target", func(t *testing.T) {
		m := start(t, compile(t, doc, "detourjoin"), nil)
		deliver(t, m, "detourjoin/a#1", jsonResult(500, `{}`))
		if got, want := trace(m.Pending()), []string{"detourjoin/confirm#1"}; !slices.Equal(got, want) {
			t.Fatalf("pending = %v, want %v (the detour target waits for its dependency)", got, want)
		}
		deliver(t, m, "detourjoin/confirm#1", message(`{"orderId": 7}`))
		use := m.Pending()[0].(engine.Call)
		if want := []engine.Parameter{
			{Name: "petId", In: "path", Value: json.Number("7")},
		}; use.Step != "use" ||
			!reflect.DeepEqual(use.Parameters, want) {
			t.Errorf("detour call = %+v, want use with %+v", use, want)
		}
	})
}

// TestReceiveParameters: a receive passes its parameters; its request body is
// ignored and reads no step outputs.
func TestReceiveParameters(t *testing.T) {
	t.Parallel()
	m := start(t, compile(t, loadDoc(t, "async.arazzo.yaml"), "inherited"), nil)
	confirm := m.Pending()[0].(engine.Call)
	if want := []engine.Parameter{
		{Name: "X-Filter", In: "header", Value: "urgent"},
	}; !reflect.DeepEqual(confirm.Parameters, want) ||
		confirm.Body != nil {
		t.Errorf("receive = %+v, want parameters %+v and no body", confirm, want)
	}

	doc := inlineDoc(t, headAsync+`workflows:
  - workflowId: w
    steps:
      - stepId: first
        operationId: $sourceDescriptions.orders.confirmOrder
        action: receive
        outputs: {id: $message.payload#/id}
      - stepId: second
        operationId: $sourceDescriptions.orders.shipOrder
        action: receive
        requestBody:
          payload: {x: $steps.first.outputs.id, y: $steps.third.outputs.id}
      - stepId: third
        operationId: $sourceDescriptions.orders.confirmOrder
        action: receive
        outputs: {id: $message.payload#/id}
`)
	m = start(t, compile(t, doc, "w"), nil)
	if got, want := trace(m.Pending()), []string{"w/first#1", "w/second#1", "w/third#1"}; !slices.Equal(got, want) {
		t.Errorf("pending = %v, want %v (no join, no forward reference)", got, want)
	}
}
