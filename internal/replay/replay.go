// Package replay simulates a replay-based durable execution engine. Test use only.
package replay

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/bckground/go-arazzo/engine"
)

// Machine is the part of engine.Machine the driver uses.
type Machine interface {
	Pending() []engine.Effect
	Outcome() (engine.Outcome, bool)
	Deliver(seq int, r engine.Result) error
	Wake(seq int) error
}

// EventKind is the type of a history event.
type EventKind string

// Event kinds.
const (
	Scheduled EventKind = "scheduled"
	Completed EventKind = "completed"
	Cancelled EventKind = "cancelled"
)

// Event is one history entry.
type Event struct {
	Kind    EventKind
	Seq     int
	Command json.RawMessage // scheduled: the effect, as JSON
	Result  *engine.Result  // completed Call; History returns an independent copy
	res     json.RawMessage // completed Call, serialised; the stored form
}

// ErrNonDeterminism reports a replay that diverged from history.
var ErrNonDeterminism = errors.New("non-determinism")

// Options configures an Engine.
type Options struct {
	// Start builds a fresh machine: the top of the "workflow function".
	Start func() (Machine, error)
	// Execute performs a Call for real. Called once per scheduled Call.
	Execute func(engine.Call) engine.Result
	// Next picks which in-flight effect completes next, given their seqs in
	// ascending order. Nil: the lowest.
	Next func(inFlight []int) int
	// Crash reports whether to crash right after recording event number n
	// (0-based). Nil: never.
	Crash func(n int) bool
}

// Engine drives a Machine against an append-only history.
type Engine struct {
	o     Options
	hist  []Event
	execs map[int]int
	slept time.Duration
}

// New returns an Engine with empty history.
func New(o Options) *Engine {
	return &Engine{o: o, execs: map[int]int{}}
}

// History returns a copy of the recorded events.
func (e *Engine) History() []Event {
	h := slices.Clone(e.hist)
	for i := range h {
		if h[i].res != nil {
			h[i].Result = new(engine.Result)
			// res was marshalled by this package; decoding cannot fail.
			_ = json.Unmarshal(h[i].res, h[i].Result)
		}
	}
	return h
}

// Executions returns how many times Execute ran for seq.
func (e *Engine) Executions(seq int) int { return e.execs[seq] }

// Slept returns the virtual time spent in Sleeps.
func (e *Engine) Slept() time.Duration { return e.slept }

var errCrash = errors.New("crash")

// Run drives to completion, replaying from history after every crash.
func (e *Engine) Run() (engine.Outcome, error) {
	for {
		out, err := e.pass()
		if !errors.Is(err, errCrash) {
			return out, err
		}
	}
}

// pass runs the machine from scratch against history until it finishes, fails or crashes.
func (e *Engine) pass() (engine.Outcome, error) {
	m, err := e.o.Start()
	if err != nil {
		return engine.Outcome{}, err
	}
	pos := 0
	inFlight := map[int]engine.Effect{}
	seen := map[int]bool{}

	// record replays or appends an event. pos advances in both cases.
	record := func(ev Event) error {
		if pos < len(e.hist) {
			h := e.hist[pos]
			if h.Kind != ev.Kind || h.Seq != ev.Seq || !bytes.Equal(h.Command, ev.Command) {
				return fmt.Errorf("%w: event %d: history %s %d %s, got %s %d %s",
					ErrNonDeterminism, pos, h.Kind, h.Seq, h.Command, ev.Kind, ev.Seq, ev.Command)
			}
			pos++
			return nil
		}
		e.hist = append(e.hist, ev)
		pos++
		if e.o.Crash != nil && e.o.Crash(pos-1) {
			return errCrash
		}
		return nil
	}

	for {
		pending := slices.Clone(m.Pending())
		slices.SortFunc(pending, func(a, b engine.Effect) int { return a.Sequence() - b.Sequence() })
		isPending := map[int]bool{}
		for _, p := range pending {
			isPending[p.Sequence()] = true
		}
		for _, seq := range sortedKeys(inFlight) {
			if isPending[seq] {
				continue
			}
			delete(inFlight, seq)
			if err := record(Event{Kind: Cancelled, Seq: seq}); err != nil {
				return engine.Outcome{}, err
			}
		}
		if out, ok := m.Outcome(); ok {
			if pos < len(e.hist) {
				return out, fmt.Errorf("%w: finished with %d unreplayed events", ErrNonDeterminism, len(e.hist)-pos)
			}
			return out, nil
		}

		for _, p := range pending {
			seq := p.Sequence()
			if seen[seq] {
				continue
			}
			seen[seq] = true
			inFlight[seq] = p
			cmd, err := json.Marshal(p)
			if err != nil {
				return engine.Outcome{}, err
			}
			if err := record(Event{Kind: Scheduled, Seq: seq, Command: cmd}); err != nil {
				return engine.Outcome{}, err
			}
		}
		if len(inFlight) == 0 {
			return engine.Outcome{}, errors.New("replay: machine unfinished with nothing in flight")
		}

		var (
			seq int
			res json.RawMessage
		)
		if pos < len(e.hist) {
			h := e.hist[pos]
			if _, ok := inFlight[h.Seq]; h.Kind != Completed || !ok {
				return engine.Outcome{}, fmt.Errorf("%w: event %d: history %s %d, machine has nothing to complete",
					ErrNonDeterminism, pos, h.Kind, h.Seq)
			}
			seq, res = h.Seq, h.res
			pos++
		} else {
			seqs := sortedKeys(inFlight)
			seq = seqs[0]
			if e.o.Next != nil {
				if seq = e.o.Next(seqs); !slices.Contains(seqs, seq) {
					return engine.Outcome{}, fmt.Errorf("replay: Next picked %d, not in flight %v", seq, seqs)
				}
			}
			switch eff := inFlight[seq].(type) {
			case engine.Call:
				r := e.o.Execute(eff)
				e.execs[seq]++
				b, err := json.Marshal(r)
				if err != nil {
					return engine.Outcome{}, err
				}
				res = b
			case engine.Sleep:
				e.slept += eff.Duration
			default:
				return engine.Outcome{}, fmt.Errorf("replay: unknown effect %T", eff)
			}
			// Completion is recorded atomically with execution; a crash lands after it.
			e.hist = append(e.hist, Event{Kind: Completed, Seq: seq, res: res})
			pos++
			if e.o.Crash != nil && e.o.Crash(pos-1) {
				return engine.Outcome{}, errCrash
			}
		}

		eff := inFlight[seq]
		delete(inFlight, seq)
		var err error
		switch eff.(type) {
		case engine.Call:
			// The machine gets its own copy, never memory shared with history.
			var r engine.Result
			if err = json.Unmarshal(res, &r); err == nil {
				err = m.Deliver(seq, r)
			}
		case engine.Sleep:
			err = m.Wake(seq)
		default:
			err = fmt.Errorf("replay: unknown effect %T", eff)
		}
		if err != nil {
			return engine.Outcome{}, err
		}
	}
}

func sortedKeys(m map[int]engine.Effect) []int {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
