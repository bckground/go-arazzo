package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bckground/go-arazzo/engine"
)

func petExecutable(t *testing.T, client engine.Client) *engine.Executable {
	t.Helper()
	w := compile(t, loadDoc(t, "pet-1.0.arazzo.yaml"), "loginUserAndRetrievePet")
	e, err := w.Bind(engine.Clients{"petstore": client})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestRunSuccess(t *testing.T) {
	t.Parallel()
	client := newScriptClient(reply{res: jsonResult(200, `"tok"`)}, reply{res: jsonResult(200, `[]`)})
	out, err := petExecutable(t, client).Run(context.Background(), petInputs)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]any{"available": []any{}, "expires": nil}; !reflect.DeepEqual(out, want) {
		t.Errorf("outputs = %v, want %v", out, want)
	}
	calls := client.recorded()
	if len(calls) != 2 || calls[0].Seq != 1 || calls[1].Seq != 2 || calls[1].Step != "getPetStep" {
		t.Errorf("calls = %+v", calls)
	}
}

func TestRunFailure(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		reply   reply
		kind    engine.FailureKind
		message string
	}{
		{"criteria", reply{res: jsonResult(401, `{}`)}, engine.FailureCriteria, "$statusCode == 200"},
		{"result error", reply{res: engine.Result{Err: "reset"}}, engine.FailureCall, "reset"},
		{"client error", reply{err: errors.New("dial failed")}, engine.FailureCall, "dial failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := petExecutable(t, newScriptClient(tt.reply)).Run(context.Background(), petInputs)
			var we *engine.WorkflowError
			if !errors.As(err, &we) {
				t.Fatalf("err = %v, want *WorkflowError", err)
			}
			if f := we.Failure; f.Step != "loginStep" || f.Kind != tt.kind || !strings.Contains(f.Message, tt.message) {
				t.Errorf("failure = %+v, want kind %s mentioning %q", f, tt.kind, tt.message)
			}
		})
	}
}

func TestRunInputError(t *testing.T) {
	t.Parallel()
	client := newScriptClient()
	_, err := petExecutable(t, client).Run(context.Background(), nil)
	var ie *engine.InputError
	if !errors.As(err, &ie) {
		t.Errorf("err = %v, want *InputError", err)
	}
	if n := len(client.recorded()); n != 0 {
		t.Errorf("%d calls made", n)
	}
}

func TestStartRejectsInvalidNumber(t *testing.T) {
	t.Parallel()
	w := compile(t, loadDoc(t, "pet-1.0.arazzo.yaml"), "loginUserAndRetrievePet")
	inputs := maps.Clone(petInputs)
	inputs["extra"] = json.Number("abc")
	var ie *engine.InputError
	if _, err := w.Start(inputs); !errors.As(err, &ie) {
		t.Errorf("Start = %v, want *InputError", err)
	}
}

func TestBindMissingClients(t *testing.T) {
	t.Parallel()
	doc := inlineDoc(t, `arazzo: 1.0.1
info: {title: t, version: "1"}
sourceDescriptions:
  - {name: store, url: ./store.openapi.yaml, type: openapi}
  - {name: petstore, url: ./petstore.openapi.yaml, type: openapi}
workflows:
  - workflowId: w
    steps:
      - {stepId: a, operationId: $sourceDescriptions.petstore.loginUser}
      - stepId: b
        operationId: $sourceDescriptions.store.getOrder
        parameters: [{name: id, in: path, value: o1}]
`)
	w := compile(t, doc, "w")
	tests := []struct {
		name    string
		clients engine.Clients
		missing []string
	}{
		{"none", nil, []string{"petstore", "store"}},
		{"nil client", engine.Clients{"petstore": nil, "store": newScriptClient()}, []string{"petstore"}},
		{"unrelated", engine.Clients{"other": newScriptClient(), "petstore": newScriptClient()}, []string{"store"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := w.Bind(tt.clients)
			var me *engine.MissingClientsError
			if !errors.As(err, &me) {
				t.Fatalf("err = %v, want *MissingClientsError", err)
			}
			var got []string
			for _, r := range me.Missing {
				got = append(got, r.Source)
			}
			if !reflect.DeepEqual(got, tt.missing) {
				t.Errorf("missing = %v, want %v", got, tt.missing)
			}
		})
	}
	if _, err := w.Bind(engine.Clients{"petstore": newScriptClient(), "store": newScriptClient()}); err != nil {
		t.Errorf("Bind with every client = %v", err)
	}
}

func TestRunContextCancelled(t *testing.T) {
	t.Parallel()
	client := newScriptClient(reply{block: true})
	client.started = make(chan engine.Call, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-client.started
		cancel()
	}()
	_, err := petExecutable(t, client).Run(ctx, petInputs)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	var we *engine.WorkflowError
	if errors.As(err, &we) {
		t.Errorf("cancellation reported as workflow failure: %v", err)
	}
	if ctxs := client.contexts(); len(ctxs) != 1 || ctxs[0].Err() == nil {
		t.Error("call context not cancelled when Run returned")
	}
}

func TestRunCallTimeout(t *testing.T) {
	t.Parallel()
	doc := inlineDoc(t, head11+`workflows:
  - workflowId: w
    steps:
      - {stepId: a, operationId: loginUser, timeout: 20}
`)
	e, err := compile(t, doc, "w").Bind(engine.Clients{"petstore": newScriptClient(reply{block: true})})
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		begin := time.Now()
		_, err := e.Run(context.Background(), nil)
		var we *engine.WorkflowError
		if !errors.As(err, &we) || we.Failure.Kind != engine.FailureCall ||
			!strings.Contains(we.Failure.Message, context.DeadlineExceeded.Error()) {
			t.Errorf("err = %v, want call failure on deadline", err)
		}
		if elapsed := time.Since(begin); elapsed != 20*time.Millisecond {
			t.Errorf("Run took %v, want the 20ms timeout", elapsed)
		}
	})
}

func TestRunLateResultAfterTimeout(t *testing.T) {
	t.Parallel()
	doc := inlineDoc(t, head11+`workflows:
  - workflowId: w
    steps:
      - {stepId: a, operationId: loginUser, timeout: 10}
`)
	client := newScriptClient(reply{res: jsonResult(200, `"tok"`), delay: 50 * time.Millisecond})
	e, err := compile(t, doc, "w").Bind(engine.Clients{"petstore": client})
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		_, err := e.Run(context.Background(), nil)
		var we *engine.WorkflowError
		if !errors.As(err, &we) || we.Failure.Kind != engine.FailureCall ||
			!strings.Contains(we.Failure.Message, context.DeadlineExceeded.Error()) {
			t.Errorf("err = %v, want call failure on deadline", err)
		}
	})
}

func TestRunCancelledStartsNothing(t *testing.T) {
	t.Parallel()
	client := newScriptClient()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := petExecutable(t, client).Run(ctx, petInputs)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if n := len(client.recorded()); n != 0 {
		t.Errorf("%d calls started after cancellation", n)
	}
}

func TestRunDeterminism(t *testing.T) {
	t.Parallel()
	run := func() string {
		client := newScriptClient(
			reply{res: jsonResult(200, `"tok"`)},
			reply{res: jsonResult(200, `[{"b": 1, "a": 2}]`)},
		)
		if _, err := petExecutable(t, client).Run(context.Background(), petInputs); err != nil {
			t.Fatal(err)
		}
		var effects []engine.Effect
		for _, c := range client.recorded() {
			effects = append(effects, c)
		}
		return effectsJSON(t, effects)
	}
	if a, b := run(), run(); a != b {
		t.Errorf("runs differ:\n%s\n%s", a, b)
	}
}

func TestWorkflowConcurrentUse(t *testing.T) {
	t.Parallel()
	w := compile(t, loadDoc(t, "pet-1.1.arazzo.yaml"), "loginUserAndBuyPet")
	errs := make(chan error, 8)
	for range 8 {
		go func() {
			client := newScriptClient(
				reply{res: jsonResult(200, `"tok"`)},
				reply{res: jsonResult(200, `[{"id": 7, "name": "rex", "status": "available"}]`)},
				reply{res: jsonResult(200, `{"id": 99}`)},
			)
			e, err := w.Bind(engine.Clients{"petstore": client})
			if err == nil {
				_, err = e.Run(context.Background(), petInputs)
			}
			errs <- err
		}()
	}
	for range 8 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

func retryExecutable(t *testing.T, retryAfter string, client engine.Client) *engine.Executable {
	t.Helper()
	doc := inlineDoc(t, head10+`workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        successCriteria:
          - condition: $statusCode == 200
        onFailure:
          - {name: again, type: retry, retryAfter: `+retryAfter+`}
`)
	e, err := compile(t, doc, "w").Bind(engine.Clients{"petstore": client})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestRunSleep(t *testing.T) {
	t.Parallel()
	client := newScriptClient(reply{res: jsonResult(503, `{}`)}, reply{res: jsonResult(200, `{}`)})
	e := retryExecutable(t, "0.02", client)
	synctest.Test(t, func(t *testing.T) {
		begin := time.Now()
		if _, err := e.Run(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(begin); elapsed != 20*time.Millisecond {
			t.Errorf("Run took %v, want the 20ms delay", elapsed)
		}
		calls := client.recorded()
		if len(calls) != 2 || calls[0].Attempt != 1 || calls[1].Attempt != 2 || calls[1].Seq != 3 {
			t.Errorf("calls = %+v", calls)
		}
	})
}

func TestRunCancelledDuringSleep(t *testing.T) {
	t.Parallel()
	client := newScriptClient(reply{res: jsonResult(503, `{}`)})
	e := retryExecutable(t, "30", client)
	synctest.Test(t, func(t *testing.T) {
		client.started = make(chan engine.Call, 1)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			<-client.started
			time.Sleep(20 * time.Millisecond)
			cancel()
		}()
		begin := time.Now()
		_, err := e.Run(ctx, nil)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
		if elapsed := time.Since(begin); elapsed != 20*time.Millisecond {
			t.Errorf("Run took %v, want the 20ms until cancellation", elapsed)
		}
		if n := len(client.recorded()); n != 1 {
			t.Errorf("%d calls, want 1", n)
		}
	})
}

// funcClient answers calls with do.
type funcClient func(ctx context.Context, call engine.Call) (engine.Result, error)

func (f funcClient) Do(ctx context.Context, call engine.Call) (engine.Result, error) {
	return f(ctx, call)
}

func asyncExecutable(t *testing.T, workflow string, clients engine.Clients) *engine.Executable {
	t.Helper()
	e, err := compile(t, loadDoc(t, "async.arazzo.yaml"), workflow).Bind(clients)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// TestRunConcurrentReceives: each receive answers only once both have started.
func TestRunConcurrentReceives(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var started sync.WaitGroup
	started.Add(2)
	both := make(chan struct{})
	go func() {
		started.Wait()
		close(both)
	}()
	orders := funcClient(func(ctx context.Context, call engine.Call) (engine.Result, error) {
		started.Done()
		select {
		case <-both:
		case <-ctx.Done():
			return engine.Result{}, ctx.Err()
		}
		if call.Step == "confirm" {
			return message(`{"status": "ok", "orderId": 7}`), nil
		}
		return message(`{"status": "ok", "shipmentId": 9}`), nil
	})
	out, err := asyncExecutable(t, "pair", engine.Clients{"orders": orders}).Run(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]any{
		"orderId":    json.Number("7"),
		"shipmentId": json.Number("9"),
	}; !reflect.DeepEqual(
		out,
		want,
	) {
		t.Errorf("outputs = %v, want %v", out, want)
	}
}

// TestRunCancelsLeftEffects: goto workflowId cancels the in-flight receive
// while the run goes on; the next call answers only once that happened.
func TestRunCancelsLeftEffects(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cancelled := make(chan error, 1)
	orders := funcClient(func(ctx context.Context, _ engine.Call) (engine.Result, error) {
		<-ctx.Done()
		cancelled <- ctx.Err()
		return engine.Result{}, ctx.Err()
	})
	petstore := funcClient(func(ctx context.Context, call engine.Call) (engine.Result, error) {
		if call.Step == "ping" {
			return jsonResult(200, `{"away": true}`), nil
		}
		select {
		case err := <-cancelled:
			if !errors.Is(err, context.Canceled) {
				return engine.Result{}, err
			}
			return jsonResult(200, `{}`), nil
		case <-ctx.Done():
			return engine.Result{}, errors.New("receive not cancelled")
		}
	})
	if _, err := asyncExecutable(
		t,
		"cancel",
		engine.Clients{"orders": orders, "petstore": petstore},
	).Run(ctx, nil); err != nil {
		t.Fatal(err)
	}
}
