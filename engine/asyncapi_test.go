package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bckground/go-arazzo/engine"
)

const headAsync = `arazzo: 1.1.0
info: {title: t, version: "1"}
sourceDescriptions:
  - {name: petstore, url: ./petstore.openapi.yaml, type: openapi}
  - {name: orders, url: ./orders.asyncapi.yaml, type: asyncapi}
`

func TestAsyncAPICalls(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		step string
		want engine.Call
	}{
		{
			name: "send by operationId",
			step: `operationId: $sourceDescriptions.orders.placeOrder
        action: send
        timeout: 250
        parameters: [{name: requestId, in: header, value: $inputs.id}]
        requestBody:
          payload: {item: $inputs.item}`,
			want: engine.Call{
				Kind: engine.KindSend, Operation: engine.Operation{ID: "placeOrder", Channel: "orders"},
				Parameters: []engine.Parameter{{Name: "requestId", In: "header", Value: "r1"}},
				Body:       &engine.Body{ContentType: "application/json", Payload: map[string]any{"item": "book"}},
				Timeout:    250 * time.Millisecond,
			},
		},
		{
			name: "send by channelPath",
			step: `channelPath: '{$sourceDescriptions.orders.url}#/channels/shipments'
        action: send
        requestBody:
          payload: {item: $inputs.item}`,
			want: engine.Call{
				Kind:      engine.KindSend,
				Operation: engine.Operation{Channel: "shipments"},
				Body: &engine.Body{
					ContentType: "application/vnd.shipment+json",
					Payload:     map[string]any{"item": "book"},
				},
			},
		},
		{
			name: "send to a component channel",
			step: `channelPath: '{$sourceDescriptions.orders.url}#/components/channels/audit'
        action: send
        requestBody:
          payload: x`,
			want: engine.Call{
				Kind: engine.KindSend, Operation: engine.Operation{Channel: "audit"},
				Body: &engine.Body{ContentType: "application/json", Payload: "x"},
			},
		},
		{
			name: "send to a root channel defined in components",
			step: `operationId: $sourceDescriptions.orders.auditOrder
        action: send
        requestBody:
          payload: x`,
			want: engine.Call{
				Kind: engine.KindSend, Operation: engine.Operation{ID: "auditOrder", Channel: "audited"},
				Body: &engine.Body{ContentType: "application/json", Payload: "x"},
			},
		},
		{
			name: "receive",
			step: `operationId: $sourceDescriptions.orders.confirmOrder
        action: receive
        correlationId: $inputs.id
        timeout: 6000`,
			want: engine.Call{
				Kind: engine.KindReceive, Operation: engine.Operation{ID: "confirmOrder", Channel: "confirmations"},
				CorrelationID: "r1", Timeout: 6 * time.Second,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := inlineDoc(t, headAsync+`workflows:
  - workflowId: w
    inputs: {type: object, properties: {id: {type: string}, item: {type: string}}}
    steps:
      - stepId: a
        `+tt.step+`
`)
			got := firstCall(t, compile(t, doc, "w"), map[string]any{"id": "r1", "item": "book"})
			want := tt.want
			want.Seq, want.Workflow, want.Step, want.Attempt, want.Source = 1, "w", "a", 1, "orders"
			if !reflect.DeepEqual(got, want) {
				t.Errorf("call:\n got %+v\nwant %+v", got, want)
			}
		})
	}
}

func TestAsyncAPIRequirements(t *testing.T) {
	t.Parallel()
	doc := inlineDoc(t, headAsync+`workflows:
  - workflowId: w
    steps:
      - {stepId: a, operationId: $sourceDescriptions.orders.placeOrder, action: send}
      - {stepId: b, operationId: $sourceDescriptions.petstore.loginUser}
`)
	want := []engine.Requirement{
		{Source: "orders", Type: engine.SourceAsyncAPI},
		{Source: "petstore", Type: engine.SourceOpenAPI},
	}
	if got := compile(t, doc, "w").Requirements(); !reflect.DeepEqual(got, want) {
		t.Errorf("requirements = %+v, want %+v", got, want)
	}
}

func TestAsyncAPIScope(t *testing.T) {
	t.Parallel()
	doc := inlineDoc(t, headAsync+`workflows:
  - workflowId: w
    steps:
      - stepId: send
        operationId: $sourceDescriptions.orders.placeOrder
        action: send
        parameters: [{name: requestId, in: header, value: r1}]
        outputs:
          message: $message.payload
          status: $statusCode
          request: $request.header.requestId
      - stepId: receive
        operationId: $sourceDescriptions.orders.confirmOrder
        action: receive
        successCriteria:
          - condition: $message.payload#/status == 'ok'
        outputs:
          orderId: $message.payload#/orderId
          requestId: $message.header.requestId
          status: $statusCode
          url: $url
          method: $method
          response: $response.body
    outputs:
      sendMessage: $steps.send.outputs.message
      sendStatus: $steps.send.outputs.status
      sendRequest: $steps.send.outputs.request
      orderId: $steps.receive.outputs.orderId
      requestId: $steps.receive.outputs.requestId
      status: $steps.receive.outputs.status
      url: $steps.receive.outputs.url
      method: $steps.receive.outputs.method
      response: $steps.receive.outputs.response
`)
	_, out := drive(t, start(t, compile(t, doc, "w"), nil),
		engine.Result{URL: "ignored", Headers: map[string][]string{"X": {"y"}}},
		engine.Result{
			ContentType: "application/json", Body: []byte(`{"status": "ok", "orderId": 7}`),
			Headers: map[string][]string{"requestid": {"r1"}}, URL: "ignored",
		},
	)
	want := map[string]any{
		"sendMessage": nil, "sendStatus": nil, "sendRequest": "r1",
		"orderId": json.Number("7"), "requestId": "r1", "status": nil, "url": nil, "method": nil, "response": nil,
	}
	checkOutcome(t, out, want, nil)
}

func TestAsyncAPICompileErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		src         string
		want        string
		unsupported bool
		finding     engine.Finding
	}{
		{
			name: "AsyncAPI 2.x",
			src: `arazzo: 1.1.0
info: {title: t, version: "1"}
sourceDescriptions:
  - {name: orders, url: ./orders-2.asyncapi.yaml, type: asyncapi}
workflows:
  - workflowId: w
    steps:
      - {stepId: a, operationId: placeOrder, action: send}
`,
			want: "not loaded: missing, or not AsyncAPI 3.x", unsupported: true,
			finding: engine.Finding{Workflow: "w", Step: "a", Field: "operationId"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := engine.Compile(context.Background(), inlineDoc(t, tt.src), "w", testConfig)
			var ce *engine.CompileError
			if !errors.As(err, &ce) {
				t.Fatalf("err = %v, want *CompileError", err)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %q, want it to contain %q", err, tt.want)
			}
			if got := errors.Is(err, engine.ErrUnsupported); got != tt.unsupported {
				t.Errorf("errors.Is(ErrUnsupported) = %v, want %v", got, tt.unsupported)
			}
			if !hasFinding(ce, tt.finding) {
				t.Errorf("no finding at %+v in %+v", tt.finding, ce.Findings)
			}
		})
	}
}

// TestAsyncAPIChannelUndetermined: an operation whose channel is not one of the
// document's channels yields a finding, not an empty channel.
func TestAsyncAPIChannelUndetermined(t *testing.T) {
	t.Parallel()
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
components:
  channels:
    hidden: {address: hidden}
operations:
  notify:
    action: send
    channel: {$ref: '#/components/channels/hidden'}
`,
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	doc := parseDoc(t, filepath.Join(dir, "main.arazzo.yaml"), strings.NewReader(files["main.arazzo.yaml"]))
	_, err := engine.Compile(context.Background(), doc, "w", testConfig)
	var ce *engine.CompileError
	if !errors.As(err, &ce) || !hasFinding(ce, engine.Finding{Workflow: "w", Step: "a", Field: "operationId"}) ||
		!strings.Contains(err.Error(), "channel") {
		t.Errorf("err = %v, want a finding at w/a/operationId about its channel", err)
	}
}
