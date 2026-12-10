package replay

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/bckground/go-arazzo/engine"
)

var errStale = errors.New("stale effect")

// fake is a scripted machine: pending is the current effect set; onAns
// updates it after each answer.
type fake struct {
	pending []engine.Effect
	order   []int
	out     map[string]any
	done    bool
	onAns   func(f *fake, seq int)
}

func (f *fake) Pending() []engine.Effect {
	if f.done {
		return nil
	}
	return append([]engine.Effect(nil), f.pending...)
}

func (f *fake) Outcome() (engine.Outcome, bool) {
	if !f.done {
		return engine.Outcome{}, false
	}
	return engine.Outcome{Outputs: f.out}, true
}

func (f *fake) answer(seq int) error {
	i := -1
	for j, e := range f.pending {
		if e.Sequence() == seq {
			i = j
		}
	}
	if i < 0 || f.done {
		return fmt.Errorf("seq %d: %w", seq, errStale)
	}
	f.pending = append(f.pending[:i:i], f.pending[i+1:]...)
	f.order = append(f.order, seq)
	f.onAns(f, seq)
	return nil
}

func (f *fake) Deliver(seq int, _ engine.Result) error { return f.answer(seq) }
func (f *fake) Wake(seq int) error                     { return f.answer(seq) }

func (f *fake) finish() {
	f.done = true
	f.out = map[string]any{"order": fmt.Sprint(f.order)}
}

func call(seq int) engine.Call { return engine.Call{Seq: seq, Step: fmt.Sprint("s", seq)} }

// linear: calls 1..n in sequence.
func linear(n int) func() (Machine, error) {
	return func() (Machine, error) {
		f := &fake{pending: []engine.Effect{call(1)}}
		f.onAns = func(f *fake, seq int) {
			if seq == n {
				f.finish()
				return
			}
			f.pending = append(f.pending, call(seq+1))
		}
		return f, nil
	}
}

// parallel: calls 1 and 2 together, then done.
func parallel() (Machine, error) {
	f := &fake{pending: []engine.Effect{call(1), call(2)}}
	f.onAns = func(f *fake, _ int) {
		if len(f.pending) == 0 {
			f.finish()
		}
	}
	return f, nil
}

// cancelling: calls 1 and 2 together; answering 1 cancels 2.
func cancelling() (Machine, error) {
	f := &fake{pending: []engine.Effect{call(1), call(2)}}
	f.onAns = func(f *fake, seq int) {
		if seq == 1 {
			f.pending = nil
			f.finish()
		}
	}
	return f, nil
}

func execOK(c engine.Call) engine.Result { return engine.Result{Status: 200 + c.Seq} }

func kinds(h []Event) []string {
	var s []string
	for _, e := range h {
		s = append(s, fmt.Sprint(e.Kind, e.Seq))
	}
	return s
}

func TestLinear(t *testing.T) {
	e := New(Options{Start: linear(3), Execute: execOK})
	out, err := e.Run()
	if err != nil {
		t.Fatal(err)
	}
	if out.Outputs["order"] != "[1 2 3]" {
		t.Fatalf("outputs %v", out.Outputs)
	}
	want := []string{"scheduled1", "completed1", "scheduled2", "completed2", "scheduled3", "completed3"}
	if got := kinds(e.History()); !reflect.DeepEqual(got, want) {
		t.Fatalf("history %v", got)
	}
	h := e.History()[1]
	if h.Result == nil || h.Result.Status != 201 {
		t.Fatalf("result %+v", h.Result)
	}
	var c engine.Call
	if err := json.Unmarshal(e.History()[0].Command, &c); err != nil || c.Seq != 1 {
		t.Fatalf("command %s %v", e.History()[0].Command, err)
	}
}

func TestCrashEveryEvent(t *testing.T) {
	highest := func(s []int) int { return s[len(s)-1] }
	cases := []struct {
		name  string
		start func() (Machine, error)
		next  func([]int) int
	}{
		{"linear", linear(4), nil},
		{"parallel", parallel, nil},
		{"parallel-highest", parallel, highest},
		{"cancelling", cancelling, nil},
	}
	for _, c := range cases {
		name, start := c.name, c.start
		base := New(Options{Start: start, Execute: execOK, Next: c.next})
		want, err := base.Run()
		if err != nil {
			t.Fatal(name, err)
		}
		total := len(base.History())
		for n := -1; n < total; n++ {
			for _, always := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%d/%t", name, n, always), func(t *testing.T) {
					crashes := 0
					e := New(Options{Start: start, Execute: execOK, Next: c.next, Crash: func(i int) bool {
						if always || i == n {
							crashes++
							return true
						}
						return false
					}})
					got, err := e.Run()
					if err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("got %v want %v", got, want)
					}
					if !reflect.DeepEqual(kinds(e.History()), kinds(base.History())) {
						t.Fatalf("history %v", kinds(e.History()))
					}
					for _, ev := range e.History() {
						if ev.Kind == Completed && e.Executions(ev.Seq) != 1 {
							t.Fatalf("seq %d executed %d times", ev.Seq, e.Executions(ev.Seq))
						}
					}
					if (always || n >= 0) && crashes == 0 {
						t.Fatal("no crash happened")
					}
				})
			}
		}
	}
}

func TestNonDeterminism(t *testing.T) {
	starts := 0
	start := func() (Machine, error) {
		starts++
		m, _ := linear(2)()
		f := m.(*fake)
		if starts > 1 {
			f.pending = []engine.Effect{engine.Call{Seq: 1, Step: "changed"}}
		}
		return f, nil
	}
	e := New(Options{Start: start, Execute: execOK, Crash: func(n int) bool { return n == 1 }})
	if _, err := e.Run(); !errors.Is(err, ErrNonDeterminism) {
		t.Fatalf("err %v", err)
	}
}

func TestConcurrentOrders(t *testing.T) {
	tests := []struct {
		name string
		next func([]int) int
		want string
	}{
		{"lowest", nil, "[1 2]"},
		{"highest", func(s []int) int { return s[len(s)-1] }, "[2 1]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, crash := range []bool{false, true} {
				e := New(
					Options{Start: parallel, Execute: execOK, Next: tt.next, Crash: func(int) bool { return crash }},
				)
				out, err := e.Run()
				if err != nil {
					t.Fatal(err)
				}
				if out.Outputs["order"] != tt.want {
					t.Fatalf("crash=%v order %v", crash, out.Outputs["order"])
				}
			}
		})
	}
}

func TestCancellationRecorded(t *testing.T) {
	e := New(Options{Start: cancelling, Execute: execOK})
	if _, err := e.Run(); err != nil {
		t.Fatal(err)
	}
	want := []string{"scheduled1", "scheduled2", "completed1", "cancelled2"}
	if got := kinds(e.History()); !reflect.DeepEqual(got, want) {
		t.Fatalf("history %v", got)
	}
	if e.Executions(2) != 0 {
		t.Fatal("cancelled effect executed")
	}
}

func TestRunPropagatesDeliverError(t *testing.T) {
	start := func() (Machine, error) {
		m, _ := parallel()
		f := m.(*fake)
		f.onAns = func(*fake, int) {}
		return &rejecting{f}, nil
	}
	e := New(Options{Start: start, Execute: execOK})
	if _, err := e.Run(); !errors.Is(err, errStale) {
		t.Fatalf("err %v", err)
	}
}

type rejecting struct{ *fake }

func (r *rejecting) Deliver(seq int, _ engine.Result) error {
	return fmt.Errorf("late %d: %w", seq, errStale)
}

func TestStartError(t *testing.T) {
	boom := errors.New("boom")
	e := New(Options{Start: func() (Machine, error) { return nil, boom }})
	if _, err := e.Run(); !errors.Is(err, boom) {
		t.Fatalf("err %v", err)
	}
}

func TestVirtualSleep(t *testing.T) {
	start := func() (Machine, error) {
		f := &fake{pending: []engine.Effect{engine.Sleep{Seq: 1, Duration: 48 * time.Hour}}}
		f.onAns = func(f *fake, _ int) { f.finish() }
		return f, nil
	}
	e := New(Options{Start: start, Crash: func(int) bool { return true }})
	if _, err := e.Run(); err != nil {
		t.Fatal(err)
	}
	if e.Slept() != 48*time.Hour {
		t.Fatalf("slept %v", e.Slept())
	}
	if e.History()[1].Result != nil {
		t.Fatal("sleep completion carries result")
	}
}

func TestDeliverToCancelledEffect(t *testing.T) {
	var m Machine
	start := func() (Machine, error) {
		var err error
		m, err = cancelling()
		return m, err
	}
	e := New(Options{Start: start, Execute: execOK})
	if _, err := e.Run(); err != nil {
		t.Fatal(err)
	}
	if err := m.Deliver(2, engine.Result{}); !errors.Is(err, errStale) {
		t.Fatalf("err %v", err)
	}
	if e.Executions(2) != 0 {
		t.Fatalf("executions %d", e.Executions(2))
	}
}

// mutating scribbles on every delivered result in place.
type mutating struct{ *fake }

func (m *mutating) Deliver(seq int, r engine.Result) error {
	for k := range r.Headers {
		r.Headers[k][0] = "mutated"
		r.Headers["extra"] = []string{"x"}
	}
	for i := range r.Body {
		r.Body[i] = 'X'
	}
	return m.fake.Deliver(seq, r)
}

func TestMachineCannotCorruptHistory(t *testing.T) {
	start := func() (Machine, error) {
		m, _ := linear(3)()
		return &mutating{m.(*fake)}, nil
	}
	exec := func(engine.Call) engine.Result {
		return engine.Result{Status: 200, Headers: map[string][]string{"A": {"a"}}, Body: []byte("body")}
	}
	e := New(Options{Start: start, Execute: exec, Crash: func(n int) bool { return n%2 == 1 }})
	if _, err := e.Run(); err != nil {
		t.Fatal(err)
	}
	want := engine.Result{Status: 200, Headers: map[string][]string{"A": {"a"}}, Body: []byte("body")}
	for _, ev := range e.History() {
		if ev.Kind == Completed && !reflect.DeepEqual(*ev.Result, want) {
			t.Fatalf("history corrupted: %+v", *ev.Result)
		}
	}
	// Returned history is a copy too.
	e.History()[1].Result.Body[0] = 'Z'
	if string(e.History()[1].Result.Body) != "body" {
		t.Fatal("History shares memory")
	}
}

func TestNonDeterminismBranches(t *testing.T) {
	sched := func(seq int) Event {
		b, _ := json.Marshal(call(seq))
		return Event{Kind: Scheduled, Seq: seq, Command: b}
	}
	done := func(seq int) Event {
		return Event{Kind: Completed, Seq: seq, res: json.RawMessage(`{}`)}
	}
	tests := []struct {
		name  string
		start func() (Machine, error)
		hist  []Event
	}{
		{"leftover events at outcome", linear(1), []Event{sched(1), done(1), sched(2)}},
		{"completion with nothing in flight", linear(2), []Event{sched(1), done(7)}},
		{"mismatched cancelled", cancelling, []Event{sched(1), sched(2), done(1), {Kind: Cancelled, Seq: 9}}},
		{"history not completed", linear(1), []Event{sched(1), {Kind: Cancelled, Seq: 1}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := New(Options{Start: tt.start, Execute: execOK})
			e.hist = tt.hist
			if _, err := e.Run(); !errors.Is(err, ErrNonDeterminism) {
				t.Fatalf("err %v", err)
			}
		})
	}
}
