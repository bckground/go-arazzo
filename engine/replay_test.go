package engine_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/bckground/go-arazzo/engine"
	"github.com/bckground/go-arazzo/internal/replay"
)

// scenario is one run of the replay suite: a workflow, its inputs and the
// result of each call, in execution order. trace, slept and fails describe the
// run, so a scenario cannot silently stop covering what it names.
type scenario struct {
	name     string
	fixture  string // file in testdata; empty: src
	src      string // inline document
	workflow string
	inputs   map[string]any
	results  []engine.Result
	trace    []string           // effects, as rendered by trace
	slept    time.Duration      // virtual time spent in sleeps
	fails    engine.FailureKind // empty: success
}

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

// scenarios covers every engine fixture and every behaviour of the machine.
// Add new fixtures here; TestReplay applies every assertion to each.
var scenarios = []scenario{
	{
		name: "pet 1.0: linear", fixture: "pet-1.0.arazzo.yaml", workflow: "loginUserAndRetrievePet", inputs: petInputs,
		results: []engine.Result{
			{Status: 200, ContentType: "application/json", Body: []byte(`"tok"`), Headers: map[string][]string{"X-Expires-After": {"2027-01-01"}}},
			jsonResult(200, `[{"id": 1, "name": "rex"}]`),
		},
		trace: []string{"loginUserAndRetrievePet/loginStep#1", "loginUserAndRetrievePet/getPetStep#1"},
	},
	{
		name: "pet 1.0: criteria failure", fixture: "pet-1.0.arazzo.yaml", workflow: "loginUserAndRetrievePet", inputs: petInputs,
		results: []engine.Result{jsonResult(401, `{}`)},
		trace:   []string{"loginUserAndRetrievePet/loginStep#1"}, fails: engine.FailureCriteria,
	},
	{
		name: "pet 1.0: call error", fixture: "pet-1.0.arazzo.yaml", workflow: "loginUserAndRetrievePet", inputs: petInputs,
		results: []engine.Result{{Err: "connection refused"}},
		trace:   []string{"loginUserAndRetrievePet/loginStep#1"}, fails: engine.FailureCall,
	},
	{
		name: "pet 1.1: linear, numbers beyond 2^53", fixture: "pet-1.1.arazzo.yaml", workflow: "loginUserAndBuyPet", inputs: petInputs,
		results: []engine.Result{
			jsonResult(200, `"tok"`),
			jsonResult(200, `[{"id": 9007199254740993, "name": "rex", "status": "available", "a": 1, "b": 2, "c": 3}]`),
			jsonResult(200, `{"id": 99}`),
		},
		trace: []string{"loginUserAndBuyPet/loginStep#1", "loginUserAndBuyPet/getPetStep#1", "loginUserAndBuyPet/addPetStep#1"},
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
		name: "retry: exhausted, then next action", fixture: "retry.arazzo.yaml", workflow: "retry",
		results: []engine.Result{jsonResult(503, `{}`), jsonResult(503, `{}`), jsonResult(503, `{}`), jsonResult(200, `{}`)},
		trace:   []string{"retry/a#1", "sleep 2s", "retry/a#2", "sleep 2s", "retry/a#3", "retry/fallback#1"},
		slept:   4 * time.Second,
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
		name: "retry: counters per action", fixture: "retry.arazzo.yaml", workflow: "retry",
		results: []engine.Result{jsonResult(503, `{}`), jsonResult(500, `{}`), jsonResult(503, `{}`), jsonResult(200, `{}`)},
		trace:   []string{"retry/a#1", "sleep 2s", "retry/a#2", "retry/a#3", "sleep 2s", "retry/a#4"},
		slept:   4 * time.Second,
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
		name: "actions: parameters of goto and retry targets", fixture: "action-parameters.arazzo.yaml", workflow: "flow",
		results: []engine.Result{
			jsonResult(500, `{"reason": "busy"}`), jsonResult(200, `{}`), jsonResult(200, `{"token": "t1"}`), jsonResult(200, `{}`),
		},
		trace: []string{"flow/a#1", "sleep 1s", "recover/r#1", "flow/a#2", "next/n#1"}, slept: time.Second,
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
		name: "step dependsOn: order and goto", fixture: "step-depends.arazzo.yaml", workflow: "ordered",
		results: []engine.Result{
			jsonResult(200, `"tok"`), jsonResult(200, `[{"name": "rex"}]`), jsonResult(202, `{}`),
			jsonResult(200, `[{"name": "max"}]`), jsonResult(200, `{}`),
		},
		trace: []string{"ordered/login#1", "ordered/fetch#1", "ordered/report#1", "ordered/fetch#1", "ordered/report#1"},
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
		name: "step dependsOn: step of a workflow that has not run", fixture: "step-depends.arazzo.yaml", workflow: "orphan",
		fails: engine.FailureDependency,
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
			{Status: 200, ContentType: "text/plain", Body: []byte("a\xffb"), Headers: map[string][]string{"X-Bad": {"c\xffd"}}},
			jsonResult(200, `{}`),
		},
		trace: []string{"w/a#1", "w/b#1"},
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
}

func TestReplay(t *testing.T) {
	for _, s := range scenarios {
		t.Run(s.name, func(t *testing.T) {
			w := s.compile(t)
			e := s.newEngine(w, nil, nil)
			began := time.Now()
			want, err := e.Run()
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			if elapsed := time.Since(began); s.slept > 0 && elapsed >= s.slept {
				t.Errorf("run took %v, sleeping %v: sleeps must use virtual time", elapsed, s.slept)
			}
			hist := e.History()
			effects := scheduled(t, hist)
			if got := trace(effects); !slices.Equal(got, s.trace) {
				t.Errorf("effects = %v, want %v", got, s.trace)
			}
			if kind := failureKind(want); kind != s.fails {
				t.Errorf("outcome = %+v, want failure kind %q", want, s.fails)
			}
			if e.Slept() != s.slept {
				t.Errorf("slept %v, want %v", e.Slept(), s.slept)
			}
			s.checkExecutions(t, e, effects)

			t.Run("fresh runs emit identical effects", func(t *testing.T) {
				first := commandsJSON(t, hist)
				for i := range 10 {
					again := s.newEngine(s.compile(t), nil, nil)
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
				e := s.newEngine(w, func(int) bool { crashes++; return true }, nil)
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
				s.checkExecutions(t, e, effects)
			})

			t.Run("snapshot and restore at every event", func(t *testing.T) {
				into := s.compile(t) // as if restoring in another process
				answers := 0
				for _, ev := range hist {
					if ev.Kind == replay.Completed {
						answers++
					}
				}
				for at := 0; at <= answers; at++ {
					c := &checkpointer{w: into, at: at}
					e := s.newEngine(w, nil, c.wrap)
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
		})
	}
}

func (s scenario) compile(t *testing.T) *engine.Workflow {
	t.Helper()
	if s.fixture != "" {
		return compile(t, loadDoc(t, s.fixture), s.workflow)
	}
	return compile(t, inlineDoc(t, s.src), s.workflow)
}

// newEngine returns a replay engine that starts w with the scenario's inputs and
// answers calls with its results, in execution order. wrap, if set, wraps each
// started machine.
func (s scenario) newEngine(w *engine.Workflow, crash func(int) bool, wrap func(*engine.Machine) (replay.Machine, error)) *replay.Engine {
	next := 0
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
		Execute: func(engine.Call) engine.Result {
			if next == len(s.results) {
				return engine.Result{Err: "no scripted result"}
			}
			next++
			return s.results[next-1]
		},
		Crash: crash,
	})
}

// checkExecutions asserts each scheduled call executed exactly once, and every result was used.
func (s scenario) checkExecutions(t *testing.T, e *replay.Engine, effects []engine.Effect) {
	t.Helper()
	calls := 0
	for _, eff := range effects {
		if _, ok := eff.(engine.Call); !ok {
			continue
		}
		calls++
		if n := e.Executions(eff.Sequence()); n != 1 {
			t.Errorf("call %d executed %d times, want 1", eff.Sequence(), n)
		}
	}
	if calls != len(s.results) {
		t.Errorf("%d calls executed, want %d", calls, len(s.results))
	}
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

func failureKind(o engine.Outcome) engine.FailureKind {
	if o.Failure == nil {
		return ""
	}
	return o.Failure.Kind
}
