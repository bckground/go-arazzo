package engine_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/bckground/go-arazzo/engine"
	"github.com/bckground/go-arazzo/internal/replay"
)

// scenario is one run of the replay suite: a workflow, its inputs and the
// result of each call, in execution order, or by call. trace, slept, fails and
// cancelled describe the run, so a scenario cannot silently stop covering what
// it names. Scenarios whose effects can be pending together run in every
// completion order.
type scenario struct {
	name          string
	fixture       string // file in testdata; empty: src
	src           string // inline document
	workflow      string
	inputs        map[string]any
	results       []engine.Result
	replies       map[string][]engine.Result // by call, as rendered by trace, in turn; replaces results
	trace         []string                   // effects, as rendered by trace
	slept         time.Duration              // virtual time spent in sleeps
	fails         engine.FailureKind         // empty: success
	cancelled     map[string][]string        // effects cancelled, sorted, by completion order as printed by fmt; absent: none
	compensations []string                   // Outcome.Compensations, as rendered by compensations
}

// targetPair are two compensation workflows, for splicing after a workflows list.
const targetPair = `  - workflowId: undoA
    steps:
      - {stepId: u, operationId: updatePet}
  - workflowId: undoB
    steps:
      - {stepId: u, operationId: updatePet}
`

// effectFreeLoop fails its step without a call, then retries it with goto.
const effectFreeLoop = `
      - stepId: a
        operationId: addPet
        requestBody:
          payload: {name: x}
          replacements:
            - {target: /missing/deep, value: y}
        onFailure:
          - {name: again, type: goto, stepId: a}
`

var (
	good = jsonResult(200, `{}`)
	down = engine.Result{Err: "down"}
)

// headForkAsync is headFork with an AsyncAPI source description.
const headForkAsync = `arazzo: 1.1.0-bckground.1
info: {title: t, version: "1"}
sourceDescriptions:
  - {name: petstore, url: ./petstore.openapi.yaml, type: openapi}
  - {name: orders, url: ./orders.asyncapi.yaml, type: asyncapi}
`

// scenarios covers every engine fixture and every behaviour of the machine.
// Add new fixtures here; TestReplay applies every assertion to each.
var scenarios = []scenario{
	{
		name: "pet 1.0: linear", fixture: "pet-1.0.arazzo.yaml", workflow: "loginUserAndRetrievePet", inputs: petInputs,
		results: []engine.Result{
			{
				Status:      200,
				ContentType: "application/json",
				Body:        []byte(`"tok"`),
				Headers:     map[string][]string{"X-Expires-After": {"2027-01-01"}},
			},
			jsonResult(200, `[{"id": 1, "name": "rex"}]`),
		},
		trace: []string{"loginUserAndRetrievePet/loginStep#1", "loginUserAndRetrievePet/getPetStep#1"},
	},
	{
		name:     "pet 1.0: criteria failure",
		fixture:  "pet-1.0.arazzo.yaml",
		workflow: "loginUserAndRetrievePet",
		inputs:   petInputs,
		results:  []engine.Result{jsonResult(401, `{}`)},
		trace:    []string{"loginUserAndRetrievePet/loginStep#1"},
		fails:    engine.FailureCriteria,
	},
	{
		name:     "pet 1.0: call error",
		fixture:  "pet-1.0.arazzo.yaml",
		workflow: "loginUserAndRetrievePet",
		inputs:   petInputs,
		results:  []engine.Result{{Err: "connection refused"}},
		trace:    []string{"loginUserAndRetrievePet/loginStep#1"},
		fails:    engine.FailureCall,
	},
	{
		name:     "pet 1.1: linear, numbers beyond 2^53",
		fixture:  "pet-1.1.arazzo.yaml",
		workflow: "loginUserAndBuyPet",
		inputs:   petInputs,
		results: []engine.Result{
			jsonResult(200, `"tok"`),
			jsonResult(200, `[{"id": 9007199254740993, "name": "rex", "status": "available", "a": 1, "b": 2, "c": 3}]`),
			jsonResult(200, `{"id": 99}`),
		},
		trace: []string{
			"loginUserAndBuyPet/loginStep#1",
			"loginUserAndBuyPet/getPetStep#1",
			"loginUserAndBuyPet/addPetStep#1",
		},
	},
	{
		name: "actions: success goto step", fixture: "actions.arazzo.yaml", workflow: "flow",
		results: []engine.Result{jsonResult(200, `{"skip": true, "n": 1}`), jsonResult(200, `{"n": 3}`)},
		trace:   []string{"flow/a#1", "flow/c#1"},
	},
	{
		name: "actions: success end", fixture: "actions.arazzo.yaml", workflow: "flow",
		results: []engine.Result{jsonResult(204, `{"n": 1}`)},
		trace:   []string{"flow/a#1"},
	},
	{
		name: "actions: failure goto step", fixture: "actions.arazzo.yaml", workflow: "flow",
		results: []engine.Result{jsonResult(503, `{}`), jsonResult(200, `{"n": 9}`)},
		trace:   []string{"flow/a#1", "flow/fallback#1"},
	},
	{
		name: "actions: failure end", fixture: "actions.arazzo.yaml", workflow: "flow",
		results: []engine.Result{jsonResult(400, `{}`)},
		trace:   []string{"flow/a#1"}, fails: engine.FailureCriteria,
	},
	{
		name: "actions: tail call", fixture: "actions.arazzo.yaml", workflow: "flow",
		results: []engine.Result{jsonResult(502, `{}`), jsonResult(200, `{"n": 7}`)},
		trace:   []string{"flow/a#1", "rescue/r#1"},
	},
	{
		name: "goto loop", workflow: "w", src: head10 + `workflows:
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
`,
		results: []engine.Result{
			jsonResult(500, `{}`), jsonResult(500, `{}`), jsonResult(200, `{"back": true}`),
			jsonResult(500, `{}`), jsonResult(200, `{}`), jsonResult(200, `{}`),
		},
		trace: []string{"w/a#1", "w/a#2", "w/b#1", "w/a#1", "w/a#2", "w/b#1"},
	},
	{
		name: "retry: delay then success", fixture: "retry.arazzo.yaml", workflow: "retry",
		results: []engine.Result{jsonResult(503, `{}`), jsonResult(200, `{}`)},
		trace:   []string{"retry/a#1", "sleep 2s", "retry/a#2"}, slept: 2 * time.Second,
	},
	{
		name:     "retry: exhausted, then next action",
		fixture:  "retry.arazzo.yaml",
		workflow: "retry",
		results: []engine.Result{
			jsonResult(503, `{}`),
			jsonResult(503, `{}`),
			jsonResult(503, `{}`),
			jsonResult(200, `{}`),
		},
		trace: []string{"retry/a#1", "sleep 2s", "retry/a#2", "sleep 2s", "retry/a#3", "retry/fallback#1"},
		slept: 4 * time.Second,
	},
	{
		name: "retry: Retry-After clamped", fixture: "retry.arazzo.yaml", workflow: "retry",
		results: []engine.Result{
			{Status: 503, Headers: map[string][]string{"Retry-After": {"3600"}}},
			jsonResult(200, `{}`),
		},
		trace: []string{"retry/a#1", "sleep 1m0s", "retry/a#2"}, slept: time.Minute,
	},
	{
		name:     "retry: counters per action",
		fixture:  "retry.arazzo.yaml",
		workflow: "retry",
		results: []engine.Result{
			jsonResult(503, `{}`),
			jsonResult(500, `{}`),
			jsonResult(503, `{}`),
			jsonResult(200, `{}`),
		},
		trace: []string{"retry/a#1", "sleep 2s", "retry/a#2", "retry/a#3", "sleep 2s", "retry/a#4"},
		slept: 4 * time.Second,
	},
	{
		name: "retry: step detour", fixture: "retry.arazzo.yaml", workflow: "retry",
		results: []engine.Result{jsonResult(401, `{}`), jsonResult(200, `{"token": "t2"}`), jsonResult(200, `{}`)},
		trace:   []string{"retry/a#1", "sleep 1s", "retry/login#1", "retry/a#2"}, slept: time.Second,
	},
	{
		name: "retry: step detour failure", fixture: "retry.arazzo.yaml", workflow: "retry",
		results: []engine.Result{jsonResult(401, `{}`), jsonResult(500, `{}`)},
		trace:   []string{"retry/a#1", "sleep 1s", "retry/login#1"}, slept: time.Second, fails: engine.FailureDetour,
	},
	{
		name: "retry: workflow detours", fixture: "retry.arazzo.yaml", workflow: "retry",
		results: []engine.Result{
			jsonResult(401, `{}`), jsonResult(200, `{"token": "t2"}`),
			jsonResult(403, `{}`), jsonResult(200, `{"token": "t3"}`),
			jsonResult(200, `{}`),
		},
		trace: []string{"retry/a#1", "sleep 1s", "retry/login#1", "retry/a#2", "auth/x#1", "retry/a#3"},
		slept: time.Second,
	},
	{
		name: "retry: workflow detour failure", fixture: "retry.arazzo.yaml", workflow: "retry",
		results: []engine.Result{jsonResult(403, `{}`), jsonResult(500, `{}`)},
		trace:   []string{"retry/a#1", "auth/x#1"}, fails: engine.FailureDetour,
	},
	{
		name:     "actions: parameters of goto and retry targets",
		fixture:  "action-parameters.arazzo.yaml",
		workflow: "flow",
		results: []engine.Result{
			jsonResult(
				500,
				`{"reason": "busy"}`,
			),
			jsonResult(200, `{}`),
			jsonResult(200, `{"token": "t1"}`),
			jsonResult(200, `{}`),
		},
		trace: []string{"flow/a#1", "sleep 1s", "recover/r#1", "flow/a#2", "next/n#1"},
		slept: time.Second,
	},
	{
		name: "sub-workflows: three deep", fixture: "subworkflow.arazzo.yaml", workflow: "top",
		inputs:  map[string]any{"name": "ada"},
		results: []engine.Result{jsonResult(200, `"hello ada"`)},
		trace:   []string{"bottom/greet#1"},
	},
	{
		name: "sub-workflows: failure retried by the caller", fixture: "subworkflow.arazzo.yaml", workflow: "top",
		inputs:  map[string]any{"name": "ada"},
		results: []engine.Result{jsonResult(500, `{}`), jsonResult(200, `"hi"`)},
		trace:   []string{"bottom/greet#1", "bottom/greet#1"},
	},
	{
		name: "sub-workflows: failure fails the caller", fixture: "subworkflow.arazzo.yaml", workflow: "top",
		inputs:  map[string]any{"name": "ada"},
		results: []engine.Result{jsonResult(500, `{}`), jsonResult(500, `{}`)},
		trace:   []string{"bottom/greet#1", "bottom/greet#1"}, fails: engine.FailureSubworkflow,
	},
	{
		name: "sub-workflows: invalid inputs", fixture: "subworkflow.arazzo.yaml", workflow: "top",
		inputs: map[string]any{"name": 5}, fails: engine.FailureInput,
	},
	{
		name: "dependencies: in order, once each", fixture: "depends.arazzo.yaml", workflow: "main",
		inputs:  map[string]any{"user": "ada", "tenant": "acme"},
		results: []engine.Result{jsonResult(200, `"tok"`), jsonResult(200, `{}`), jsonResult(200, `{}`)},
		trace:   []string{"setup/s#1", "prepare/p#1", "main/m#1"},
	},
	{
		name: "dependencies: of a sub-workflow", fixture: "depends.arazzo.yaml", workflow: "outer",
		inputs:  map[string]any{"user": "ada", "tenant": "acme"},
		results: []engine.Result{jsonResult(200, `"tok"`), jsonResult(200, `{}`), jsonResult(200, `{}`)},
		trace:   []string{"setup/s#1", "prepare/p#1", "main/m#1"},
	},
	{
		name: "dependencies: failure", fixture: "depends.arazzo.yaml", workflow: "main",
		inputs:  map[string]any{"user": "ada", "tenant": "acme"},
		results: []engine.Result{jsonResult(500, `{}`)},
		trace:   []string{"setup/s#1"}, fails: engine.FailureDependency,
	},
	{
		name:     "step dependsOn: order and goto",
		fixture:  "step-depends.arazzo.yaml",
		workflow: "ordered",
		results: []engine.Result{
			jsonResult(200, `"tok"`), jsonResult(200, `[{"name": "rex"}]`), jsonResult(202, `{}`),
			jsonResult(200, `[{"name": "max"}]`), jsonResult(200, `{}`),
		},
		trace: []string{
			"ordered/login#1",
			"ordered/fetch#1",
			"ordered/report#1",
			"ordered/fetch#1",
			"ordered/report#1",
		},
	},
	{
		name: "step dependsOn: missing dependency recovered", fixture: "step-depends.arazzo.yaml", workflow: "skipped",
		results: []engine.Result{jsonResult(204, `{}`), jsonResult(200, `{}`), jsonResult(200, `{}`)},
		trace:   []string{"skipped/a#1", "skipped/b#1", "skipped/c#1"},
	},
	{
		name: "step dependsOn: step of a completed workflow", fixture: "step-depends.arazzo.yaml", workflow: "main",
		results: []engine.Result{jsonResult(200, `{}`), jsonResult(200, `{}`)},
		trace:   []string{"setup/s#1", "main/m#1"},
	},
	{
		name:     "step dependsOn: step of a workflow that has not run",
		fixture:  "step-depends.arazzo.yaml",
		workflow: "orphan",
		fails:    engine.FailureDependency,
	},
	{
		name: "workflows: completed runs", fixture: "workflows.arazzo.yaml", workflow: "twice",
		results: []engine.Result{jsonResult(200, `{}`), jsonResult(200, `{}`), jsonResult(200, `{}`)},
		trace:   []string{"echo/e#1", "twice/check#1", "echo/e#1"},
	},
	{
		name: "workflows: tail call chain", fixture: "workflows.arazzo.yaml", workflow: "tail",
		results: []engine.Result{jsonResult(200, `"c"`), jsonResult(200, `"e"`), jsonResult(200, `{}`)},
		trace:   []string{"chain/c#1", "echo/e#1", "needsChain/n#1"},
	},
	{
		name: "criteria: regex and jsonpath pass", fixture: "criteria.arazzo.yaml", workflow: "match",
		inputs: map[string]any{"name": "rex"},
		results: []engine.Result{{
			Status: 200, ContentType: "application/json", Body: []byte(`{"items": [{"ok": true}]}`),
			Headers: map[string][]string{"X-Id": {"ok-42"}},
		}},
		trace: []string{"match/add#1"},
	},
	{
		name: "criteria: regex fails", fixture: "criteria.arazzo.yaml", workflow: "match",
		inputs: map[string]any{"name": "rex"},
		results: []engine.Result{{
			Status: 200, ContentType: "application/json", Body: []byte(`{"items": [{"ok": true}]}`),
			Headers: map[string][]string{"X-Id": {"nope-42"}},
		}},
		trace: []string{"match/add#1"}, fails: engine.FailureCriteria,
	},
	{
		name: "criteria: replacement failure", fixture: "criteria.arazzo.yaml", workflow: "broken",
		fails: engine.FailureCall,
	},
	{
		name: "criteria: replacement failure recovered", fixture: "criteria.arazzo.yaml", workflow: "broken",
		inputs:  map[string]any{"recover": true},
		results: []engine.Result{jsonResult(200, `{}`)},
		trace:   []string{"broken/login#1"},
	},
	{
		name: "selectors: parameters, payloads, replacements", fixture: "selectors.arazzo.yaml", workflow: "select",
		inputs:  selectorInputs,
		results: []engine.Result{jsonResult(200, `[{"name": "max", "owner": "ada"}]`), jsonResult(200, `{}`)},
		trace:   []string{"select/find#1", "select/add#1"},
	},
	{
		name: "requirements: dependency, step, sub-workflow", fixture: "requirements.arazzo.yaml", workflow: "root",
		results: []engine.Result{jsonResult(200, `[]`), jsonResult(200, `{}`), jsonResult(200, `{}`)},
		trace:   []string{"dep/find#1", "root/login#1", "child/order#1"},
	},
	{
		name: "remote", fixture: "remote.arazzo.yaml", workflow: "remote",
		results: []engine.Result{jsonResult(200, `{}`)},
		trace:   []string{"remote/r#1"},
	},
	{
		name:     "imports: two levels, dependencies, step dependency",
		fixture:  "imports.arazzo.yaml",
		workflow: "checkout",
		results: append(
			slices.Clone(importResults),
			jsonResult(200, `[{"rate": "r7"}]`),
			jsonResult(200, `{"id": "o9"}`),
		),
		trace: []string{
			"setup/s#1", "billing/setup/s#1", "checkout/login#1", "billing/tax/compute/c#1", "billing/charge/order#1",
		},
	},
	{
		name: "imports: retry detour to an imported workflow", fixture: "imports.arazzo.yaml", workflow: "checkout",
		results: []engine.Result{
			jsonResult(
				200,
				`{}`,
			),
			jsonResult(200, `{}`),
			jsonResult(401, `{}`),
			jsonResult(200, `{}`),
			jsonResult(200, `{}`),
			jsonResult(200, `[{"rate": "r7"}]`),
			jsonResult(200, `{"id": "o9"}`),
		},
		trace: []string{
			"setup/s#1", "billing/setup/s#1", "checkout/login#1", "billing/setup/s#1", "checkout/login#2",
			"billing/tax/compute/c#1", "billing/charge/order#1",
		},
	},
	{
		name:     "imports: goto an imported workflow",
		fixture:  "imports.arazzo.yaml",
		workflow: "checkout",
		results: append(
			slices.Clone(importResults),
			jsonResult(200, `[{"rate": "r7"}]`),
			jsonResult(500, `{}`),
			jsonResult(200, `{}`),
		),
		trace: []string{
			"setup/s#1", "billing/setup/s#1", "checkout/login#1", "billing/tax/compute/c#1", "billing/charge/order#1",
			"billing/refund/r#1",
		},
	},
	{
		name: "imports: failure in an imported workflow", fixture: "imports.arazzo.yaml", workflow: "checkout",
		results: append(slices.Clone(importResults), engine.Result{Err: "down"}, jsonResult(500, `{}`)),
		trace: []string{
			"setup/s#1", "billing/setup/s#1", "checkout/login#1", "billing/tax/compute/c#1", "billing/refund/r#1",
		},
		fails: engine.FailureCriteria,
	},
	{
		name:     "imports: bare references resolve within the imported document",
		fixture:  "imports.arazzo.yaml",
		workflow: "local",
		results: []engine.Result{
			jsonResult(200, `{}`),
			jsonResult(200, `{}`),
			jsonResult(200, `{}`),
			jsonResult(200, `{}`),
		},
		trace: []string{
			"billing/tax/setup/t#1",
			"billing/tax/entry/e#1",
			"billing/tax/helper/h#1",
			"billing/tax/finish/f#1",
		},
	},
	{
		name:     "imports: step dependency on an imported workflow that has not run",
		fixture:  "imports.arazzo.yaml",
		workflow: "orphan",
		results:  []engine.Result{jsonResult(200, `{}`)},
		trace:    []string{"setup/s#1"},
		fails:    engine.FailureDependency,
	},
	{
		name: "invalid UTF-8 in results", workflow: "w", src: head10 + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        outputs: {body: $response.body, header: $response.header.X-Bad}
      - {stepId: b, operationId: loginUser}
    outputs:
      body: $steps.a.outputs.body
      header: $steps.a.outputs.header
`,
		results: []engine.Result{
			{
				Status:      200,
				ContentType: "text/plain",
				Body:        []byte("a\xffb"),
				Headers:     map[string][]string{"X-Bad": {"c\xffd"}},
			},
			jsonResult(200, `{}`),
		},
		trace: []string{"w/a#1", "w/b#1"},
	},
	{
		name:     "async: the specification's example",
		fixture:  "async.arazzo.yaml",
		workflow: "example",
		inputs: map[string]any{
			"correlationId":  "c1",
			"productDetails": map[string]any{"productId": "p1", "quantity": 2},
		},
		results: []engine.Result{{}, message(`{"orderId": "o1"}`)},
		trace:   []string{"example/placeOrder#1", "example/confirmOrder#1"},
	},
	{
		name: "async: receive before send, joined by dependsOn", fixture: "async.arazzo.yaml", workflow: "early",
		replies: map[string][]engine.Result{
			"early/confirm#1": {
				message(`{"status": "ok", "orderId": 7}`),
			},
			"early/place#1": {{}},
			"early/check#1": {jsonResult(200, `{}`)},
		},
		trace: []string{"early/confirm#1", "early/place#1", "early/check#1"},
	},
	{
		name: "async: failure surfaces at the join", fixture: "async.arazzo.yaml", workflow: "early",
		replies: map[string][]engine.Result{"early/confirm#1": {message(`{"status": "bad"}`)}, "early/place#1": {{}}},
		trace:   []string{"early/confirm#1", "early/place#1"}, fails: engine.FailureCriteria,
	},
	{
		name: "async: output reference join", fixture: "async.arazzo.yaml", workflow: "refjoin",
		replies: map[string][]engine.Result{
			"refjoin/confirm#1": {
				message(`{"orderId": 7}`),
			},
			"refjoin/ping#1":   {jsonResult(200, `{}`)},
			"refjoin/lookup#1": {jsonResult(200, `{}`)},
		},
		trace: []string{"refjoin/confirm#1", "refjoin/ping#1", "refjoin/lookup#1"},
	},
	{
		name: "async: two receives", fixture: "async.arazzo.yaml", workflow: "pair",
		replies: map[string][]engine.Result{
			"pair/confirm#1": {
				message(`{"status": "ok", "orderId": 7}`),
			},
			"pair/ship#1": {message(`{"status": "ok", "shipmentId": 9}`)},
		},
		trace: []string{"pair/confirm#1", "pair/ship#1"},
	},
	{
		name:     "async: end join failure cancels the other receive",
		fixture:  "async.arazzo.yaml",
		workflow: "pair",
		replies: map[string][]engine.Result{
			"pair/confirm#1": {message(`{"status": "bad"}`)},
			"pair/ship#1":    {message(`{"status": "bad"}`)},
		},
		trace:     []string{"pair/confirm#1", "pair/ship#1"},
		fails:     engine.FailureCriteria,
		cancelled: map[string][]string{"[0]": {"pair/ship#1"}},
	},
	{
		name: "async: join, success goto", fixture: "async.arazzo.yaml", workflow: "actions",
		replies: map[string][]engine.Result{
			"actions/confirm#1": {
				message(`{"status": "ok", "next": "alt"}`),
			},
			"actions/ping#1": {jsonResult(200, `{}`)},
			"actions/alt#1":  {jsonResult(200, `{}`)},
		},
		trace: []string{"actions/confirm#1", "actions/ping#1", "actions/alt#1"},
	},
	{
		name: "async: join, success end", fixture: "async.arazzo.yaml", workflow: "actions",
		replies: map[string][]engine.Result{
			"actions/confirm#1": {
				message(`{"status": "ok", "next": "end"}`),
			},
			"actions/ping#1": {jsonResult(200, `{}`)},
		},
		trace: []string{"actions/confirm#1", "actions/ping#1"},
	},
	{
		name: "async: join, failure retry", fixture: "async.arazzo.yaml", workflow: "actions",
		replies: map[string][]engine.Result{
			"actions/confirm#1": {message(`{"status": "retry"}`)}, "actions/ping#1": {jsonResult(200, `{}`)},
			"actions/confirm#2": {message(`{"status": "ok", "orderId": 7}`)}, "actions/use#1": {jsonResult(200, `{}`)},
			"actions/alt#1": {jsonResult(200, `{}`)},
		},
		trace: []string{"actions/confirm#1", "actions/ping#1", "actions/confirm#2", "actions/use#1", "actions/alt#1"},
	},
	{
		name:     "async: join, failure end",
		fixture:  "async.arazzo.yaml",
		workflow: "actions",
		replies: map[string][]engine.Result{
			"actions/confirm#1": {message(`{"status": "stop"}`)},
			"actions/ping#1":    {jsonResult(200, `{}`)},
		},
		trace: []string{"actions/confirm#1", "actions/ping#1"},
		fails: engine.FailureCriteria,
	},
	{
		name:     "async: workflow failure cancels",
		fixture:  "async.arazzo.yaml",
		workflow: "cancel",
		replies: map[string][]engine.Result{
			"cancel/confirm#1": {message(`{}`)},
			"cancel/ping#1":    {jsonResult(500, `{}`)},
		},
		trace:     []string{"cancel/confirm#1", "cancel/ping#1"},
		fails:     engine.FailureCriteria,
		cancelled: map[string][]string{"[1]": {"cancel/confirm#1"}},
	},
	{
		name: "async: goto workflowId cancels", fixture: "async.arazzo.yaml", workflow: "cancel",
		replies: map[string][]engine.Result{
			"cancel/confirm#1": {
				message(`{}`),
			},
			"cancel/ping#1": {jsonResult(200, `{"away": true}`)},
			"elsewhere/e#1": {jsonResult(200, `{}`)},
		},
		trace:     []string{"cancel/confirm#1", "cancel/ping#1", "elsewhere/e#1"},
		cancelled: map[string][]string{"[1 0]": {"cancel/confirm#1"}},
	},
	{
		name: "async: sub-workflow", fixture: "async.arazzo.yaml", workflow: "outer",
		replies: map[string][]engine.Result{
			"outer/confirm#1": {message(`{"orderId": 7}`)}, "inner/ship#1": {message(`{"shipmentId": 3}`)},
			"inner/ping#1": {jsonResult(200, `{}`)},
		},
		trace: []string{"outer/confirm#1", "inner/ship#1", "inner/ping#1"},
	},
	{
		name: "async: starting a receive again joins it", fixture: "async.arazzo.yaml", workflow: "again",
		replies: map[string][]engine.Result{
			"again/confirm#1": {message(`{"orderId": 1}`), message(`{"orderId": 2}`)},
			"again/ping#1":    {jsonResult(200, `{"again": true}`), jsonResult(200, `{}`)},
		},
		trace: []string{"again/confirm#1", "again/ping#1", "again/confirm#1", "again/ping#1"},
	},
	{
		name:     "async: inherited parameters join",
		fixture:  "async.arazzo.yaml",
		workflow: "inherited",
		replies: map[string][]engine.Result{
			"inherited/confirm#1": {message(`{"orderId": 5}`)},
			"inherited/use#1":     {jsonResult(200, `{}`)},
		},
		trace: []string{"inherited/confirm#1", "inherited/use#1"},
	},
	{
		name:     "async: retry at the end join, with Sleep and detour",
		fixture:  "async.arazzo.yaml",
		workflow: "endretry",
		replies: map[string][]engine.Result{
			"endretry/confirm#1": {message(`{"status": "bad"}`)},
			"endretry/ping#1":    {jsonResult(200, `{}`)},
			"endretry/refresh#1": {
				jsonResult(200, `{}`),
			},
			"endretry/confirm#2": {message(`{"status": "ok", "orderId": 7}`)},
		},
		trace: []string{
			"endretry/confirm#1",
			"endretry/ping#1",
			"sleep 1s",
			"endretry/refresh#1",
			"endretry/confirm#2",
		},
		slept: time.Second,
	},
	{
		name: "async: sub-workflow fails, caller recovers", fixture: "async.arazzo.yaml", workflow: "outerfail",
		inputs: map[string]any{"recover": true},
		replies: map[string][]engine.Result{
			"outerfail/confirm#1": {message(`{"orderId": 7}`)}, "innerfail/ship#1": {message(`{}`)},
			"innerfail/x#1": {jsonResult(500, `{}`)}, "outerfail/tail#1": {jsonResult(200, `{}`)},
		},
		trace: []string{"outerfail/confirm#1", "innerfail/ship#1", "innerfail/x#1", "outerfail/tail#1"},
		cancelled: map[string][]string{
			"[0 1 0]": {"innerfail/ship#1"}, "[2 0 0]": {"innerfail/ship#1"}, "[2 1 0]": {"innerfail/ship#1"},
		},
	},
	{
		name: "async: sub-workflow fails, caller fails", fixture: "async.arazzo.yaml", workflow: "outerfail",
		replies: map[string][]engine.Result{
			"outerfail/confirm#1": {
				message(`{}`),
			},
			"innerfail/ship#1": {message(`{}`)},
			"innerfail/x#1":    {jsonResult(500, `{}`)},
		},
		trace: []string{"outerfail/confirm#1", "innerfail/ship#1", "innerfail/x#1"}, fails: engine.FailureSubworkflow,
		cancelled: map[string][]string{
			"[0 1]": {"innerfail/ship#1"}, "[1 1]": {"outerfail/confirm#1"},
			"[2]": {"innerfail/ship#1", "outerfail/confirm#1"},
		},
	},
	{
		name: "async: goto leaves a receive in flight for the end join", fixture: "async.arazzo.yaml", workflow: "skip",
		replies: map[string][]engine.Result{
			"skip/confirm#1": {
				message(`{"orderId": 7}`),
			},
			"skip/ping#1": {jsonResult(200, `{}`)},
			"skip/last#1": {jsonResult(200, `{}`)},
		},
		trace: []string{"skip/confirm#1", "skip/ping#1", "skip/last#1"},
	},
	{
		name: "async: detour adopts the in-flight receive", fixture: "async.arazzo.yaml", workflow: "adopt",
		replies: map[string][]engine.Result{
			"adopt/confirm#1": {message(`{"status": "ok", "loop": true, "orderId": 7}`)},
			"adopt/a#1":       {jsonResult(500, `{}`)}, "adopt/a#2": {jsonResult(200, `{}`)},
		},
		trace: []string{"adopt/confirm#1", "adopt/a#1", "adopt/a#2"},
	},
	{
		name: "compensation: an adopted receive step notes at its adoption", workflow: "adopt",
		src: headForkAsync + `workflows:
  - workflowId: adopt
    steps:
      - stepId: confirm
        operationId: $sourceDescriptions.orders.confirmOrder
        action: receive
        successCriteria:
          - condition: $message.payload#/status == 'ok'
        onSuccess:
          - {name: loop, type: goto, stepId: confirm, criteria: [{condition: $message.payload#/loop == true}]}
        outputs:
          orderId: $message.payload#/orderId
        compensation:
          workflowId: undo
          parameters: [{name: id, value: $message.payload#/orderId}]
      - stepId: a
        operationId: $sourceDescriptions.petstore.loginUser
        successCriteria:
          - condition: $statusCode == 200
        onFailure:
          - {name: again, type: retry, stepId: confirm}
      - stepId: last
        operationId: $sourceDescriptions.petstore.placeOrder
    outputs:
      orderId: $steps.confirm.outputs.orderId
  - workflowId: undo
    inputs: {type: object, required: [id], properties: {id: {type: integer}}}
    steps:
      - {stepId: u, operationId: $sourceDescriptions.petstore.updatePet}
`,
		replies: map[string][]engine.Result{
			"adopt/confirm#1": {message(`{"status": "ok", "loop": true, "orderId": 7}`)},
			"adopt/a#1":       {jsonResult(500, `{}`)}, "adopt/a#2": {jsonResult(200, `{}`)},
			"adopt/last#1": {down}, "undo/u#1": {good},
		},
		trace: []string{"adopt/confirm#1", "adopt/a#1", "adopt/a#2", "adopt/last#1", "undo/u#1"},
		fails: engine.FailureCall,
	},
	{
		name:     "async: adopted receive fails the detour",
		fixture:  "async.arazzo.yaml",
		workflow: "adopt",
		replies: map[string][]engine.Result{
			"adopt/confirm#1": {message(`{"status": "bad"}`)},
			"adopt/a#1":       {jsonResult(500, `{}`)},
		},
		trace: []string{"adopt/confirm#1", "adopt/a#1"},
		fails: engine.FailureDetour,
	},
	{
		name: "async: detour target joins its dependency", fixture: "async.arazzo.yaml", workflow: "detourjoin",
		replies: map[string][]engine.Result{
			"detourjoin/confirm#1": {message(`{"orderId": 7}`)}, "detourjoin/a#1": {jsonResult(500, `{}`)},
			"detourjoin/use#1": {jsonResult(200, `{}`)}, "detourjoin/a#2": {jsonResult(200, `{}`)},
		},
		trace: []string{"detourjoin/confirm#1", "detourjoin/a#1", "detourjoin/use#1", "detourjoin/a#2"},
	},
	{
		name: "async: detour target with a missing dependency", fixture: "async.arazzo.yaml", workflow: "detourmissing",
		replies: map[string][]engine.Result{"detourmissing/a#1": {jsonResult(500, `{}`)}},
		trace:   []string{"detourmissing/a#1"}, fails: engine.FailureDetour,
	},
	{
		name: "async: a receive re-running for its join joins first", fixture: "async.arazzo.yaml", workflow: "rerun",
		replies: map[string][]engine.Result{
			"rerun/first#1": {message(`{"status": "bad"}`)}, "rerun/second#1": {message(`{"ok": true}`)},
			"rerun/first#2": {message(`{"status": "ok"}`)},
		},
		trace: []string{"rerun/first#1", "rerun/second#1", "rerun/first#2"},
	},
	{
		name:     "async: a join for a detour target retries, then the detour resumes",
		fixture:  "async.arazzo.yaml",
		workflow: "detourrejoin",
		replies: map[string][]engine.Result{
			"detourrejoin/confirm#1": {message(`{"status": "bad"}`)}, "detourrejoin/a#1": {jsonResult(500, `{}`)},
			"detourrejoin/confirm#2": {message(`{"status": "ok"}`)}, "detourrejoin/use#1": {jsonResult(200, `{}`)},
			"detourrejoin/a#2": {jsonResult(200, `{}`)},
		},
		trace: []string{
			"detourrejoin/confirm#1",
			"detourrejoin/a#1",
			"detourrejoin/confirm#2",
			"detourrejoin/use#1",
			"detourrejoin/a#2",
		},
	},
	{
		name: "loop guard: no effect", workflow: "w", src: head10 + `workflows:
  - workflowId: w
    steps:` + effectFreeLoop,
		fails: engine.FailureLoop,
	},
	{
		name: "loop guard: after a call", workflow: "w", src: head10 + `workflows:
  - workflowId: w
    steps:
      - {stepId: login, operationId: loginUser}` + effectFreeLoop,
		results: []engine.Result{jsonResult(200, `{}`)},
		trace:   []string{"w/login#1"}, fails: engine.FailureLoop,
	},
	{
		name: "compensation: newest first", fixture: "compensation.arazzo.yaml", workflow: "linear",
		results: []engine.Result{good, good, down, good, good},
		trace:   []string{"linear/a#1", "linear/b#1", "linear/c#1", "undoB/u#1", "undoA/u#1"},
		fails:   engine.FailureCall,
	},
	{
		name: "compensation: none on success", fixture: "compensation.arazzo.yaml", workflow: "linear",
		results: []engine.Result{good, good, good},
		trace:   []string{"linear/a#1", "linear/b#1", "linear/c#1"},
	},
	{
		name: "compensation: one per success of a step", fixture: "compensation.arazzo.yaml", workflow: "twice",
		results: []engine.Result{good, jsonResult(503, `{}`), good, jsonResult(500, `{}`), good, good},
		trace:   []string{"twice/a#1", "twice/b#1", "twice/a#1", "twice/b#1", "undoA/u#1", "undoA/u#1"},
		fails:   engine.FailureCriteria,
	},
	{
		name:    "compensation: a sub-workflow compensates before its caller retries",
		fixture: "compensation.arazzo.yaml", workflow: "outerRetry",
		results: []engine.Result{good, good, down, good, good, good, good, good},
		trace: []string{
			"linear/a#1", "linear/b#1", "linear/c#1", "undoB/u#1", "undoA/u#1",
			"linear/a#1", "linear/b#1", "linear/c#1",
		},
	},
	{
		name:    "compensation: a completed workflow offers its own",
		fixture: "compensation.arazzo.yaml", workflow: "callerOfWhole",
		results: []engine.Result{good, down, good},
		trace:   []string{"whole/a#1", "callerOfWhole/z#1", "undoWhole/u#1"},
		fails:   engine.FailureCall,
	},
	{
		name:    "compensation: the calling step's wins",
		fixture: "compensation.arazzo.yaml", workflow: "callerOverrides",
		results: []engine.Result{good, down, good},
		trace:   []string{"whole/a#1", "callerOverrides/z#1", "undoB/u#1"},
		fails:   engine.FailureCall,
	},
	{
		name:    "compensation: a completed workflow's steps are not compensated",
		fixture: "compensation.arazzo.yaml", workflow: "callerOfStepsOnly",
		results: []engine.Result{good, down},
		trace:   []string{"stepsOnly/a#1", "callerOfStepsOnly/z#1"},
		fails:   engine.FailureCall,
	},
	{
		name:    "compensation: a failed workflow step notes nothing",
		fixture: "compensation.arazzo.yaml", workflow: "callerRejects",
		results: []engine.Result{good},
		trace:   []string{"whole/a#1"},
		fails:   engine.FailureCriteria,
	},
	{
		name: "compensation: a failure stops the rest", fixture: "compensation.arazzo.yaml", workflow: "linear",
		results:       []engine.Result{good, good, down, down},
		trace:         []string{"linear/a#1", "linear/b#1", "linear/c#1", "undoB/u#1"},
		fails:         engine.FailureCall,
		compensations: []string{"linear/b>undoB call", "linear/a>undoA not run"},
	},
	{
		name:    "compensation: continue runs the rest",
		fixture: "compensation.arazzo.yaml", workflow: "linearContinue",
		results: []engine.Result{good, good, down, down, good},
		trace: []string{
			"linearContinue/a#1", "linearContinue/b#1", "linearContinue/c#1", "undoB/u#1", "undoA/u#1",
		},
		fails:         engine.FailureCall,
		compensations: []string{"linearContinue/b>undoB call"},
	},
	{
		name:    "compensation: failure actions still apply in a later compensation run",
		fixture: "compensation.arazzo.yaml", workflow: "continueRetry",
		results: []engine.Result{good, good, down, down, jsonResult(500, `{}`), good},
		trace: []string{
			"continueRetry/a#1", "continueRetry/b#1", "continueRetry/c#1", "undoB/u#1", "undoRetry/u#1",
			"undoRetry/u#2",
		},
		fails:         engine.FailureCall,
		compensations: []string{"continueRetry/b>undoB call"},
	},
	{
		name:    "compensation: a stop reaches the caller, whose failure actions no longer apply",
		fixture: "compensation.arazzo.yaml", workflow: "outerStop",
		results: []engine.Result{good, good, good, down, down},
		trace:   []string{"outerStop/first#1", "linear/a#1", "linear/b#1", "linear/c#1", "undoB/u#1"},
		fails:   engine.FailureSubworkflow,
		compensations: []string{
			"linear/b>undoB call", "linear/a>undoA not run", "outerStop/first>undoA not run",
		},
	},
	{
		name:    "compensation: after continue the caller fails and compensates too",
		fixture: "compensation.arazzo.yaml", workflow: "outerContinue",
		results: []engine.Result{good, good, good, down, down, good, good},
		trace: []string{
			"outerContinue/first#1", "linearContinue/a#1", "linearContinue/b#1", "linearContinue/c#1",
			"undoB/u#1", "undoA/u#1", "undoA/u#1",
		},
		fails:         engine.FailureSubworkflow,
		compensations: []string{"linearContinue/b>undoB call"},
	},
	{
		name:    "compensation: a caller that stops, under a workflow that continued",
		fixture: "compensation.arazzo.yaml", workflow: "outerTwo",
		results: []engine.Result{good, good, good, good, down, down, good, down},
		trace: []string{
			"outerTwo/first#1", "outerTwo/second#1", "linearContinue/a#1", "linearContinue/b#1",
			"linearContinue/c#1", "undoB/u#1", "undoA/u#1", "undoB/u#1",
		},
		fails: engine.FailureSubworkflow,
		compensations: []string{
			"linearContinue/b>undoB call", "outerTwo/second>undoB call", "outerTwo/first>undoA not run",
		},
	},
	{
		name:    "compensation: one that fails part-way is not compensated",
		fixture: "compensation.arazzo.yaml", workflow: "partWay",
		results:       []engine.Result{good, down, good, down},
		trace:         []string{"partWay/a#1", "partWay/z#1", "undoTwo/u1#1", "undoTwo/u2#1"},
		fails:         engine.FailureCall,
		compensations: []string{"partWay/a>undoTwo call"},
	},
	{
		name:    "compensation: one that completes is not compensated",
		fixture: "compensation.arazzo.yaml", workflow: "partWay",
		results: []engine.Result{good, down, good, good},
		trace:   []string{"partWay/a#1", "partWay/z#1", "undoTwo/u1#1", "undoTwo/u2#1"},
		fails:   engine.FailureCall,
	},
	{
		name:    "compensation: invalid inputs fail it",
		fixture: "compensation.arazzo.yaml", workflow: "badInputs",
		results:       []engine.Result{good, down},
		trace:         []string{"badInputs/a#1", "badInputs/z#1"},
		fails:         engine.FailureCall,
		compensations: []string{"badInputs/a>undoStrict input"},
	},
	{
		name:    "compensation: goto workflowId keeps the list",
		fixture: "compensation.arazzo.yaml", workflow: "handOver",
		results: []engine.Result{good, down, good},
		trace:   []string{"handOver/a#1", "handedTo/z#1", "undoA/u#1"},
		fails:   engine.FailureCall,
	},
	{
		name:    "compensation: a completed chain offers its last workflow's",
		fixture: "compensation.arazzo.yaml", workflow: "callerOfChain",
		results: []engine.Result{good, good, down, good},
		trace:   []string{"handOverWhole/a#1", "handedToWhole/y#1", "callerOfChain/z#1", "undoWhole/u#1"},
		fails:   engine.FailureCall,
	},
	{
		name:    "compensation: a retry's workflow offers its own",
		fixture: "compensation.arazzo.yaml", workflow: "retryRuns",
		results: []engine.Result{jsonResult(500, `{}`), good, good, down, good},
		trace:   []string{"retryRuns/a#1", "whole/a#1", "retryRuns/a#2", "retryRuns/z#1", "undoWhole/u#1"},
		fails:   engine.FailureCall,
	},
	{
		name:    "compensation: a dependency is not compensated",
		fixture: "compensation.arazzo.yaml", workflow: "dependent",
		results: []engine.Result{good, down},
		trace:   []string{"whole/a#1", "dependent/z#1"},
		fails:   engine.FailureCall,
	},
	{
		name:    "compensation: a dependency that fails part-way compensates its steps",
		fixture: "compensation.arazzo.yaml", workflow: "dependsOnLinear",
		results: []engine.Result{good, good, down, good, good},
		trace:   []string{"linear/a#1", "linear/b#1", "linear/c#1", "undoB/u#1", "undoA/u#1"},
		fails:   engine.FailureDependency,
	},
	{
		name: "compensation: an imported workflow", workflow: "w", src: `arazzo: 1.1.0-bckground.1
info: {title: t, version: "1"}
sourceDescriptions:
  - {name: petstore, url: ./petstore.openapi.yaml, type: openapi}
  - {name: billing, url: ./billing.arazzo.yaml, type: arazzo}
workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: loginUser
        compensation: {workflowId: $sourceDescriptions.billing.refund}
      - {stepId: z, operationId: placeOrder}
`,
		results: []engine.Result{good, down, good},
		trace:   []string{"w/a#1", "w/z#1", "billing/refund/r#1"},
		fails:   engine.FailureCall,
	},
	{
		name: "compensation: a receive step notes at its join", workflow: "w", src: headForkAsync + `workflows:
  - workflowId: w
    steps:
      - stepId: confirm
        operationId: $sourceDescriptions.orders.confirmOrder
        action: receive
        outputs: {orderId: $message.payload#/orderId}
        compensation:
          workflowId: undo
          parameters: [{name: id, value: $message.payload#/orderId}]
      - stepId: ping
        operationId: $sourceDescriptions.petstore.loginUser
      - stepId: lookup
        operationId: $sourceDescriptions.petstore.getPetById
        parameters:
          - {name: petId, in: path, value: $steps.confirm.outputs.orderId}
        successCriteria:
          - condition: $statusCode == 200
  - workflowId: undo
    inputs: {type: object, required: [id], properties: {id: {type: integer}}}
    steps:
      - {stepId: u, operationId: $sourceDescriptions.petstore.updatePet}
`,
		replies: map[string][]engine.Result{
			"w/confirm#1": {message(`{"orderId": 7}`)},
			"w/ping#1":    {good},
			"w/lookup#1":  {jsonResult(500, `{}`)},
			"undo/u#1":    {good},
		},
		trace: []string{"w/confirm#1", "w/ping#1", "w/lookup#1", "undo/u#1"},
		fails: engine.FailureCriteria,
	},
	{
		name: "compensation: a receive step never joined notes nothing", workflow: "w", src: headForkAsync + `workflows:
  - workflowId: w
    steps:
      - stepId: confirm
        operationId: $sourceDescriptions.orders.confirmOrder
        action: receive
        compensation: {workflowId: undo}
      - stepId: ping
        operationId: $sourceDescriptions.petstore.loginUser
      - stepId: last
        operationId: $sourceDescriptions.petstore.placeOrder
  - workflowId: undo
    steps:
      - {stepId: u, operationId: $sourceDescriptions.petstore.updatePet}
`,
		replies: map[string][]engine.Result{
			"w/confirm#1": {message(`{}`)},
			"w/ping#1":    {good},
			"w/last#1":    {down},
		},
		trace:     []string{"w/confirm#1", "w/ping#1", "w/last#1"},
		fails:     engine.FailureCall,
		cancelled: map[string][]string{"[1 1]": {"w/confirm#1"}},
	},
	{
		name: "compensation: the loop guard reports the list as not run", workflow: "w", src: headFork + `workflows:
  - workflowId: w
    steps:
      - stepId: first
        operationId: loginUser
        compensation: {workflowId: undoFirst}` + effectFreeLoop + `  - workflowId: undoFirst
    steps:
      - {stepId: u, operationId: updatePet}
`,
		results:       []engine.Result{good},
		trace:         []string{"w/first#1"},
		fails:         engine.FailureLoop,
		compensations: []string{"w/first>undoFirst not run"},
	},
	{
		name: "compensation: the loop guard in a compensation run", workflow: "w", src: headFork + `workflows:
  - workflowId: w
    steps:
      - stepId: first
        operationId: loginUser
        compensation: {workflowId: undoFirst}
      - stepId: second
        operationId: loginUser
        compensation: {workflowId: spin}
      - {stepId: z, operationId: placeOrder}
  - workflowId: undoFirst
    steps:
      - {stepId: u, operationId: updatePet}
  - workflowId: spin
    steps:` + effectFreeLoop,
		results:       []engine.Result{good, good, down},
		trace:         []string{"w/first#1", "w/second#1", "w/z#1"},
		fails:         engine.FailureCall,
		compensations: []string{"w/second>spin loop", "w/first>undoFirst not run"},
	},
	{
		name: "compensation: the loop guard stops a workflow that continues", workflow: "w", src: headFork + `workflows:
  - workflowId: w
    onCompensationFailure: continue
    steps:
      - stepId: first
        operationId: loginUser
        compensation: {workflowId: undoFirst}
      - stepId: second
        operationId: loginUser
        compensation: {workflowId: spin}
      - {stepId: z, operationId: placeOrder}
  - workflowId: undoFirst
    steps:
      - {stepId: u, operationId: updatePet}
  - workflowId: spin
    steps:` + effectFreeLoop,
		results:       []engine.Result{good, good, down},
		trace:         []string{"w/first#1", "w/second#1", "w/z#1"},
		fails:         engine.FailureCall,
		compensations: []string{"w/second>spin loop", "w/first>undoFirst not run"},
	},
	{
		name: "compensation: detour workflow fails with noted compensations", workflow: "w", src: headFork + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: addPet
        compensation: {workflowId: undoA}
      - stepId: b
        operationId: placeOrder
        successCriteria:
          - condition: $statusCode == 200
        onFailure:
          - {name: fix, type: retry, workflowId: fixer, retryLimit: 1}
  - workflowId: fixer
    steps:
      - stepId: f1
        operationId: addPet
        compensation: {workflowId: undoB}
      - {stepId: f2, operationId: placeOrder}
` + targetPair,
		results: []engine.Result{good, jsonResult(500, `{}`), good, down, good, good},
		trace:   []string{"w/a#1", "w/b#1", "fixer/f1#1", "fixer/f2#1", "undoB/u#1", "undoA/u#1"},
		fails:   engine.FailureDetour,
	},
	{
		name:     "compensation: join failure at the end with noted compensations",
		workflow: "w",
		src: headForkAsync + `workflows:
  - workflowId: w
    steps:
      - stepId: confirm
        operationId: $sourceDescriptions.orders.confirmOrder
        action: receive
        successCriteria:
          - condition: $message.payload#/status == 'ok'
      - stepId: ping
        operationId: $sourceDescriptions.petstore.loginUser
        compensation: {workflowId: undo}
  - workflowId: undo
    steps:
      - {stepId: u, operationId: $sourceDescriptions.petstore.updatePet}
`,
		replies: map[string][]engine.Result{
			"w/confirm#1": {message(`{"status": "bad"}`)},
			"w/ping#1":    {good},
			"undo/u#1":    {good},
		},
		trace: []string{"w/confirm#1", "w/ping#1", "undo/u#1"},
		fails: engine.FailureCriteria,
	},
	{
		name:     "compensation: after goto workflowId the failed workflow decides (continue)",
		workflow: "from",
		src: headFork + `workflows:
  - workflowId: from
    steps:
      - stepId: a
        operationId: addPet
        compensation: {workflowId: undoA}
      - stepId: b
        operationId: addPet
        compensation: {workflowId: undoB}
        onSuccess:
          - {name: on, type: goto, workflowId: to}
  - workflowId: to
    onCompensationFailure: continue
    steps:
      - {stepId: z, operationId: placeOrder}
` + targetPair,
		results:       []engine.Result{good, good, down, down, good},
		trace:         []string{"from/a#1", "from/b#1", "to/z#1", "undoB/u#1", "undoA/u#1"},
		fails:         engine.FailureCall,
		compensations: []string{"from/b>undoB call"},
	},
	{
		name:     "compensation: after goto workflowId the failed workflow decides (stop)",
		workflow: "from",
		src: headFork + `workflows:
  - workflowId: from
    onCompensationFailure: continue
    steps:
      - stepId: a
        operationId: addPet
        compensation: {workflowId: undoA}
      - stepId: b
        operationId: addPet
        compensation: {workflowId: undoB}
        onSuccess:
          - {name: on, type: goto, workflowId: to}
  - workflowId: to
    steps:
      - {stepId: z, operationId: placeOrder}
` + targetPair,
		results:       []engine.Result{good, good, down, down},
		trace:         []string{"from/a#1", "from/b#1", "to/z#1", "undoB/u#1"},
		fails:         engine.FailureCall,
		compensations: []string{"from/b>undoB call", "from/a>undoA not run"},
	},
	{
		name: "compensation: nothing noted at depth, inner fails", workflow: "w", src: headFork + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: addPet
        compensation: {workflowId: deep}
      - {stepId: z, operationId: placeOrder}
  - workflowId: deep
    steps:
      - {stepId: call, workflowId: inner}
      - {stepId: last, operationId: placeOrder}
  - workflowId: inner
    steps:
      - stepId: i
        operationId: addPet
        compensation: {workflowId: undoA}
      - {stepId: j, operationId: placeOrder}
    compensation: {workflowId: undoB}
` + targetPair,
		results:       []engine.Result{good, down, good, down},
		trace:         []string{"w/a#1", "w/z#1", "inner/i#1", "inner/j#1"},
		fails:         engine.FailureCall,
		compensations: []string{"w/a>deep subworkflow"},
	},
	{
		name: "compensation: nothing noted at depth, inner completes", workflow: "w", src: headFork + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: addPet
        compensation: {workflowId: deep}
      - {stepId: z, operationId: placeOrder}
  - workflowId: deep
    steps:
      - {stepId: call, workflowId: inner}
      - {stepId: last, operationId: placeOrder}
  - workflowId: inner
    steps:
      - stepId: i
        operationId: addPet
        compensation: {workflowId: undoA}
      - {stepId: j, operationId: placeOrder}
    compensation: {workflowId: undoB}
` + targetPair,
		results:       []engine.Result{good, down, good, good, down},
		trace:         []string{"w/a#1", "w/z#1", "inner/i#1", "inner/j#1", "deep/last#1"},
		fails:         engine.FailureCall,
		compensations: []string{"w/a>deep call"},
	},
	{
		name: "compensation: compensation target with a dependency", workflow: "w", src: headFork + `workflows:
  - workflowId: w
    steps:
      - stepId: a
        operationId: addPet
        compensation: {workflowId: undoDep}
      - {stepId: z, operationId: placeOrder}
  - workflowId: undoDep
    dependsOn: [prep]
    steps:
      - {stepId: u, operationId: updatePet}
  - workflowId: prep
    steps:
      - stepId: p
        operationId: addPet
        compensation: {workflowId: undoA}
` + targetPair,
		results:       []engine.Result{good, down, good, down},
		trace:         []string{"w/a#1", "w/z#1", "prep/p#1", "undoDep/u#1"},
		fails:         engine.FailureCall,
		compensations: []string{"w/a>undoDep call"},
	},
	{
		name: "compensation: plain root imports a fork document", workflow: "w", src: `arazzo: 1.1.0
info: {title: t, version: "1"}
sourceDescriptions:
  - {name: petstore, url: ./petstore.openapi.yaml, type: openapi}
  - {name: forked, url: ./forked.arazzo.yaml, type: arazzo}
workflows:
  - workflowId: w
    nonsense: 1
    steps:
      - {stepId: call, workflowId: $sourceDescriptions.forked.pay}
`,
		results: []engine.Result{good, down, good},
		trace:   []string{"forked/pay/a#1", "forked/pay/z#1", "forked/undo/u#1"},
		fails:   engine.FailureSubworkflow,
	},
}

func TestReplay(t *testing.T) {
	t.Parallel()
	for _, s := range scenarios {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			orders := s.completionOrders(t)
			ran := map[string]bool{}
			for _, order := range orders {
				key := fmt.Sprint(order)
				ran[key] = true
				check := func(t *testing.T) {
					got := s.replayOrder(t, order)
					slices.Sort(got)
					if want := s.cancelled[key]; !slices.Equal(got, want) {
						t.Errorf("cancelled = %v, want %v", got, want)
					}
				}
				if len(orders) == 1 {
					check(t)
					continue
				}
				t.Run("order "+key, func(t *testing.T) {
					t.Parallel()
					check(t)
				})
			}
			for key := range s.cancelled {
				if !ran[key] {
					t.Errorf("cancellations expected for order %s, which does not occur", key)
				}
			}
		})
	}
}

// completionOrders lists every completion order: for each completion, the
// index of the effect that completes among those in flight, by Seq.
func (s scenario) completionOrders(t *testing.T) [][]int {
	t.Helper()
	w := s.compiled(t, 0)
	var orders [][]int
	todo := [][]int{nil}
	for len(todo) > 0 {
		prefix := todo[0]
		todo = todo[1:]
		var choices, widths []int
		next := func(inFlight []int) int {
			c := 0
			if i := len(choices); i < len(prefix) {
				c = prefix[i]
			}
			choices, widths = append(choices, c), append(widths, len(inFlight))
			return inFlight[c]
		}
		e, _ := s.newEngine(w, nil, nil, next)
		if _, err := e.Run(); err != nil {
			t.Fatalf("order %v: %v", prefix, err)
		}
		orders = append(orders, choices)
		for i := len(prefix); i < len(choices); i++ {
			for c := 1; c < widths[i]; c++ {
				todo = append(todo, append(slices.Clone(choices[:i]), c))
			}
		}
	}
	return orders
}

// pick completes effects in order.
func pick(order []int) func([]int) int {
	n := 0
	return func(inFlight []int) int {
		n++
		return inFlight[order[n-1]]
	}
}

// replayOrder applies every assertion to the scenario run in one completion
// order. It returns the effects cancelled, as rendered by trace.
func (s scenario) replayOrder(t *testing.T, order []int) []string {
	w := s.compiled(t, 0)
	checker := &staleChecker{}
	e, answered := s.newEngine(w, nil, checker.wrap, pick(order))
	began := time.Now()
	want, err := e.Run()
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if elapsed := time.Since(began); s.slept > 0 && elapsed >= s.slept {
		t.Errorf("run took %v, sleeping %v: sleeps must use virtual time", elapsed, s.slept)
	}
	if checker.err != nil {
		t.Error(checker.err)
	}
	hist := e.History()
	effects := scheduled(t, hist)
	if got := trace(effects); !slices.Equal(got, s.trace) {
		t.Errorf("effects = %v, want %v", got, s.trace)
	}
	if kind := failureKind(want); kind != s.fails {
		t.Errorf("outcome = %+v, want failure kind %q", want, s.fails)
	}
	if got := compensations(want); !slices.Equal(got, s.compensations) {
		t.Errorf("compensations = %v, want %v", got, s.compensations)
	}
	if e.Slept() != s.slept {
		t.Errorf("slept %v, want %v", e.Slept(), s.slept)
	}
	s.checkExecutions(t, e, hist)
	cancelled := cancelledEffects(t, hist)
	if !slices.Equal(checker.stale, cancelled) {
		t.Errorf("late results rejected as stale for %v, want %v", checker.stale, cancelled)
	}

	t.Run("fresh runs emit identical effects", func(t *testing.T) {
		first := commandsJSON(t, hist)
		for i := range 10 {
			again, _ := s.newEngine(s.compiled(t, 1), nil, nil, pick(order))
			if _, err := again.Run(); err != nil {
				t.Fatalf("run %d: %v", i, err)
			}
			if got := commandsJSON(t, again.History()); got != first {
				t.Fatalf("run %d: effects differ:\n%s\n%s", i, got, first)
			}
		}
	})

	t.Run("crash after every event", func(t *testing.T) {
		crashes := 0
		e, _ := s.newEngine(w, func(int) bool { crashes++; return true }, nil, pick(order))
		got, err := e.Run()
		if errors.Is(err, replay.ErrNonDeterminism) {
			t.Fatalf("replay diverged: %v", err)
		}
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if crashes != len(hist) {
			t.Errorf("crashed %d times, want %d", crashes, len(hist))
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("outcome = %+v, want %+v", got, want)
		}
		if h := e.History(); !reflect.DeepEqual(h, hist) {
			t.Errorf("history:\n%+v\nwant\n%+v", h, hist)
		}
		s.checkExecutions(t, e, hist)
	})

	t.Run("snapshot and restore at every event", func(t *testing.T) {
		into := s.compiled(t, 1) // as if restoring in another process
		answers := 0
		for _, ev := range hist {
			if ev.Kind == replay.Completed {
				answers++
			}
		}
		for at := 0; at <= answers; at++ {
			c := &checkpointer{w: into, at: at}
			e, _ := s.newEngine(w, nil, c.wrap, pick(order))
			got, err := e.Run()
			if err != nil {
				t.Fatalf("restored after %d answers: %v", at, err)
			}
			if !c.restored {
				t.Fatalf("not restored after %d answers", at)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("restored after %d answers: outcome = %+v, want %+v", at, got, want)
			}
			if h := e.History(); !reflect.DeepEqual(h, hist) {
				t.Errorf("restored after %d answers: history:\n%+v\nwant\n%+v", at, h, hist)
			}
		}
	})

	var labels []string
	for _, eff := range effects {
		if slices.Contains(cancelled, eff.Sequence()) {
			labels = append(labels, trace([]engine.Effect{eff})[0])
		}
	}
	for label, rs := range s.replies {
		if used := answered[label] + count(labels, label); used != len(rs) {
			t.Errorf("%s: %d of %d replies used or cancelled", label, used, len(rs))
		}
	}
	return labels
}

func count(labels []string, label string) int {
	n := 0
	for _, l := range labels {
		if l == label {
			n++
		}
	}
	return n
}

// copies holds two separately compiled copies of a workflow, so fresh runs
// and restores use a workflow compiled apart from the one that ran.
type copies struct {
	once [2]sync.Once
	w    [2]*engine.Workflow
}

// workflows holds the scenarios' workflows, by document and workflow ID.
var (
	workflowsMu sync.Mutex
	workflows   = map[string]*copies{}
)

// compiled returns copy i, 0 or 1, of the scenario's workflow. Each copy is
// loaded and compiled on its own, once: scenarios and completion orders share
// them, since loading and compiling dominate the suite's run time.
func (s scenario) compiled(t *testing.T, i int) *engine.Workflow {
	t.Helper()
	key := s.fixture + "\x00" + s.src + "\x00" + s.workflow
	workflowsMu.Lock()
	c := workflows[key]
	if c == nil {
		c = &copies{}
		workflows[key] = c
	}
	workflowsMu.Unlock()
	c.once[i].Do(func() { c.w[i] = s.compile(t) })
	if c.w[i] == nil {
		t.Fatalf("copy %d of %s did not compile", i, s.workflow)
	}
	return c.w[i]
}

func (s scenario) compile(t *testing.T) *engine.Workflow {
	t.Helper()
	if s.fixture != "" {
		return compile(t, loadDoc(t, s.fixture), s.workflow)
	}
	return compile(t, inlineDoc(t, s.src), s.workflow)
}

// newEngine returns a replay engine that starts w with the scenario's inputs and
// answers calls with its replies, or its results in execution order. wrap, if
// set, wraps each started machine; next picks which in-flight effect completes.
// It also returns how many replies each call has used.
func (s scenario) newEngine(
	w *engine.Workflow,
	crash func(int) bool,
	wrap func(*engine.Machine) (replay.Machine, error),
	next func([]int) int,
) (*replay.Engine, map[string]int) {
	n, answered := 0, map[string]int{}
	return replay.New(replay.Options{
		Start: func() (replay.Machine, error) {
			m, err := w.Start(s.inputs)
			if err != nil {
				return nil, err
			}
			if wrap != nil {
				return wrap(m)
			}
			return m, nil
		},
		Execute: func(c engine.Call) engine.Result {
			if s.replies != nil {
				label := trace([]engine.Effect{c})[0]
				rs := s.replies[label]
				if answered[label] == len(rs) {
					return engine.Result{Err: "no scripted result"}
				}
				answered[label]++
				return rs[answered[label]-1]
			}
			if n == len(s.results) {
				return engine.Result{Err: "no scripted result"}
			}
			n++
			return s.results[n-1]
		},
		Next:  next,
		Crash: crash,
	}), answered
}

// checkExecutions asserts each scheduled effect ended once, completed or
// cancelled; each completed call executed exactly once, a cancelled one never;
// and every result was used.
func (s scenario) checkExecutions(t *testing.T, e *replay.Engine, hist []replay.Event) {
	t.Helper()
	ends := map[int][]replay.EventKind{}
	calls := map[int]bool{}
	for _, ev := range hist {
		switch ev.Kind {
		case replay.Scheduled:
			var c engine.Call
			if err := json.Unmarshal(ev.Command, &c); err != nil {
				t.Fatal(err)
			}
			calls[ev.Seq] = c.Kind != ""
			ends[ev.Seq] = nil
		default:
			ends[ev.Seq] = append(ends[ev.Seq], ev.Kind)
		}
	}
	completed := 0
	for _, seq := range slices.Sorted(maps.Keys(ends)) {
		if len(ends[seq]) != 1 {
			t.Errorf("effect %d ended by %v, want one completed or cancelled event", seq, ends[seq])
			continue
		}
		want := 0
		if ends[seq][0] == replay.Completed && calls[seq] {
			want = 1
			completed++
		}
		if n := e.Executions(seq); calls[seq] && n != want {
			t.Errorf("call %d (%s) executed %d times, want %d", seq, ends[seq][0], n, want)
		}
	}
	if s.replies == nil && completed != len(s.results) {
		t.Errorf("%d calls executed, want %d", completed, len(s.results))
	}
}

// cancelledEffects lists the seqs of cancelled events, in order.
func cancelledEffects(t *testing.T, hist []replay.Event) []int {
	t.Helper()
	var out []int
	for _, ev := range hist {
		if ev.Kind == replay.Cancelled {
			out = append(out, ev.Seq)
		}
	}
	return out
}

// staleChecker delivers a late result for every effect that leaves Pending
// unanswered, as a host whose cancelled call completes anyway would. Each must
// be rejected as stale and change nothing.
type staleChecker struct {
	m        *engine.Machine
	pending  []int
	answered int
	stale    []int // effects checked, in order
	err      error
}

func (c *staleChecker) wrap(m *engine.Machine) (replay.Machine, error) {
	*c = staleChecker{m: m, err: c.err}
	return c, nil
}

func (c *staleChecker) Pending() []engine.Effect {
	p := c.m.Pending()
	var now []int
	for _, e := range p {
		now = append(now, e.Sequence())
	}
	for _, seq := range c.pending {
		if slices.Contains(now, seq) || seq == c.answered || c.err != nil {
			continue
		}
		before, err := c.m.Snapshot()
		if err != nil {
			c.err = err
			continue
		}
		if err := c.m.Deliver(seq, engine.Result{}); !errors.Is(err, engine.ErrStaleEffect) {
			c.err = fmt.Errorf("late result for %d: %w, want ErrStaleEffect", seq, err)
		}
		if after, _ := c.m.Snapshot(); !bytes.Equal(after, before) {
			c.err = fmt.Errorf("late result for %d changed state:\n%s\n%s", seq, after, before)
		}
		c.stale = append(c.stale, seq)
	}
	c.pending = now
	return p
}

func (c *staleChecker) Outcome() (engine.Outcome, bool) { return c.m.Outcome() }

func (c *staleChecker) Deliver(seq int, r engine.Result) error {
	c.answered = seq
	return c.m.Deliver(seq, r)
}

func (c *staleChecker) Wake(seq int) error {
	c.answered = seq
	return c.m.Wake(seq)
}

// checkpointer is a checkpoint-style host. After at answers it snapshots the
// machine, restores the snapshot into w, and continues on the restored machine.
type checkpointer struct {
	w        *engine.Workflow
	at, n    int
	m        *engine.Machine
	restored bool
}

func (c *checkpointer) wrap(m *engine.Machine) (replay.Machine, error) {
	c.m = m
	return c, c.checkpoint()
}

func (c *checkpointer) checkpoint() error {
	if c.n != c.at {
		return nil
	}
	snap, err := c.m.Snapshot()
	if err != nil {
		return err
	}
	again, err := c.m.Snapshot()
	if err != nil {
		return err
	}
	if !bytes.Equal(again, snap) {
		return fmt.Errorf("second snapshot differs:\n%s\n%s", again, snap)
	}
	r, err := c.w.Restore(snap)
	if err != nil {
		return err
	}
	if got, want := r.Pending(), c.m.Pending(); !reflect.DeepEqual(got, want) {
		return fmt.Errorf("restored pending = %+v, want %+v", got, want)
	}
	gotOut, gotDone := r.Outcome()
	wantOut, wantDone := c.m.Outcome()
	if gotDone != wantDone || !reflect.DeepEqual(gotOut, wantOut) {
		return fmt.Errorf("restored outcome = %+v, %v; want %+v, %v", gotOut, gotDone, wantOut, wantDone)
	}
	if again, err = r.Snapshot(); err != nil {
		return err
	}
	if !bytes.Equal(again, snap) {
		return fmt.Errorf("snapshot of the restored machine differs:\n%s\n%s", again, snap)
	}
	c.m, c.restored = r, true
	return nil
}

func (c *checkpointer) Pending() []engine.Effect        { return c.m.Pending() }
func (c *checkpointer) Outcome() (engine.Outcome, bool) { return c.m.Outcome() }

func (c *checkpointer) Deliver(seq int, r engine.Result) error {
	if err := c.m.Deliver(seq, r); err != nil {
		return err
	}
	c.n++
	return c.checkpoint()
}

func (c *checkpointer) Wake(seq int) error {
	if err := c.m.Wake(seq); err != nil {
		return err
	}
	c.n++
	return c.checkpoint()
}

// scheduled decodes the effects scheduled in history, in order.
func scheduled(t *testing.T, hist []replay.Event) []engine.Effect {
	t.Helper()
	var out []engine.Effect
	for _, ev := range hist {
		if ev.Kind != replay.Scheduled {
			continue
		}
		var c engine.Call
		if err := json.Unmarshal(ev.Command, &c); err != nil {
			t.Fatal(err)
		}
		if c.Kind != "" {
			out = append(out, c)
			continue
		}
		var s engine.Sleep
		if err := json.Unmarshal(ev.Command, &s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// commandsJSON renders the effects scheduled in history as one JSON array.
func commandsJSON(t *testing.T, hist []replay.Event) string {
	t.Helper()
	var cmds []json.RawMessage
	for _, ev := range hist {
		if ev.Kind == replay.Scheduled {
			cmds = append(cmds, ev.Command)
		}
	}
	b, err := json.Marshal(cmds)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// compensations renders the compensations an outcome reports as
// "workflow/step>target kind", kind being "not run" for one that did not run.
func compensations(o engine.Outcome) []string {
	var out []string
	for _, c := range o.Compensations {
		kind := "not run"
		if c.Failure != nil {
			kind = string(c.Failure.Kind)
		}
		out = append(out, fmt.Sprintf("%s/%s>%s %s", c.Workflow, c.Step, c.Target, kind))
	}
	return out
}

func failureKind(o engine.Outcome) engine.FailureKind {
	if o.Failure == nil {
		return ""
	}
	return o.Failure.Kind
}
