package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/speakeasy-api/openapi/arazzo"
)

// snapshotVersion is the snapshot format version.
const snapshotVersion = 1

// snapshotHeader identifies what a snapshot can be restored into.
type snapshotHeader struct {
	Version     int    `json:"version"`
	Fingerprint string `json:"fingerprint"`
}

type snapshot struct {
	snapshotHeader
	machineState
}

// Snapshot serialises the machine's state as JSON. Equal states yield equal bytes.
func (m *Machine) Snapshot() ([]byte, error) {
	s := snapshot{snapshotHeader{snapshotVersion, m.wf.fp}, m.st}
	if s.Frames == nil {
		s.Frames = []frame{}
	}
	if s.Pending == nil {
		s.Pending = []effect{}
	}
	return json.Marshal(s)
}

// Restore rebuilds a machine from a Snapshot. A snapshot of another workflow,
// document, Config or format version fails with ErrSnapshotMismatch; an
// inconsistent one with ErrSnapshotInvalid. The host restarts the restored
// machine's pending effects.
func (w *Workflow) Restore(snap []byte) (*Machine, error) {
	var h snapshotHeader
	if err := json.Unmarshal(snap, &h); err != nil {
		return nil, fmt.Errorf("restore: %w", err)
	}
	if h.Version != snapshotVersion {
		return nil, fmt.Errorf("%w: format version %d, want %d", ErrSnapshotMismatch, h.Version, snapshotVersion)
	}
	if h.Fingerprint != w.fp {
		return nil, fmt.Errorf("%w: snapshot of another workflow or Config", ErrSnapshotMismatch)
	}
	var s snapshot
	if err := decodeNumbers(snap, &s); err != nil {
		return nil, fmt.Errorf("restore: %w", err)
	}
	if err := w.check(&s.machineState); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSnapshotInvalid, err)
	}
	return &Machine{wf: w, st: s.machineState}, nil
}

// check reports a state no machine of w can reach and that later calls could
// panic or hang on.
func (w *Workflow) check(st *machineState) error {
	if (st.Outcome != nil) == (len(st.Frames) > 0) {
		return errors.New("want exactly one of an outcome or frames")
	}
	if st.Outcome != nil && len(st.Pending) > 0 {
		return errors.New("pending effects after the outcome")
	}
	if st.Completed == nil {
		return errors.New("no completed workflows")
	}
	for _, id := range slices.Sorted(maps.Keys(st.Completed)) {
		if w.flows[id] == nil {
			return fmt.Errorf("completed workflow %q unknown", id)
		}
	}
	seqs := map[int]bool{}
	calls := map[int]bool{} // pending calls not yet claimed by an in-flight step
	sleeps := 0
	for _, e := range st.Pending {
		var seq int
		switch {
		case e.Call != nil && e.Sleep == nil:
			seq, calls[e.Call.Seq] = e.Call.Seq, true
		case e.Sleep != nil && e.Call == nil:
			seq = e.Sleep.Seq
			sleeps++
		default:
			return errors.New("pending effect is neither a call nor a sleep")
		}
		if seqs[seq] || seq >= st.NextSeq {
			return fmt.Errorf("pending seq %d repeated or not below next seq %d", seq, st.NextSeq)
		}
		seqs[seq] = true
	}
	if len(st.Frames) > 0 && len(st.Pending) == 0 {
		return errors.New("nothing pending")
	}
	for i := range st.Frames {
		f := &st.Frames[i]
		fl := w.flows[f.Workflow]
		if fl == nil {
			return fmt.Errorf("frame workflow %q unknown", f.Workflow)
		}
		for _, r := range f.Replaced {
			if w.flows[r.Workflow] == nil {
				return fmt.Errorf("replaced workflow %q unknown", r.Workflow)
			}
		}
		if f.Outputs == nil {
			return fmt.Errorf("workflow %q: no step outputs", f.Workflow)
		}
		if f.Deps < 0 || f.Deps > len(fl.deps) {
			return fmt.Errorf("workflow %q: dependency %d out of range", f.Workflow, f.Deps)
		}
		if err := w.checkActivation(fl, f.Step, f.Detour, f.Join); err != nil {
			return fmt.Errorf("workflow %q: %w", f.Workflow, err)
		}
		for _, inf := range f.InFlight {
			if inf.Step < 0 || inf.Step >= len(fl.steps) {
				return fmt.Errorf("workflow %q: in-flight step %d out of range", f.Workflow, inf.Step)
			}
			if inf.Settled == nil {
				if !calls[inf.Seq] {
					return fmt.Errorf("workflow %q: in-flight seq %d is not a pending call", f.Workflow, inf.Seq)
				}
				delete(calls, inf.Seq)
			}
		}
		if i > 0 && (f.Return == returnStep || f.Return == returnDetour) {
			if p := st.Frames[i-1]; p.Step >= len(w.flows[p.Workflow].steps) {
				return fmt.Errorf("workflow %q: caller %q is after its last step", f.Workflow, p.Workflow)
			}
		}
	}
	if len(calls)+sleeps > 1 {
		return errors.New("more than one blocking effect")
	}
	if len(calls) > 0 {
		top := &st.Frames[len(st.Frames)-1]
		if top.active() >= len(w.flows[top.Workflow].steps) {
			return fmt.Errorf("workflow %q awaits a call after its last step", top.Workflow)
		}
	}
	return nil
}

// checkActivation checks a step activation of fl and the activations it suspended.
func (w *Workflow) checkActivation(fl *flow, step int, d *detour, join *activation) error {
	if step < 0 || step > len(fl.steps) {
		return fmt.Errorf("step %d out of range", step)
	}
	if d != nil {
		switch {
		case step == len(fl.steps):
			return errors.New("detour after the last step")
		case d.Workflow != "" && w.flows[d.Workflow] == nil:
			return fmt.Errorf("detour workflow %q unknown", d.Workflow)
		case d.Workflow == "" && (d.Step < 0 || d.Step >= len(fl.steps)):
			return fmt.Errorf("detour step %d out of range", d.Step)
		}
	}
	if join != nil {
		return w.checkActivation(fl, join.Step, join.Detour, join.Join)
	}
	return nil
}

// fingerprint hashes what a compilation depends on: the workflow ID, the
// Config, the root Arazzo document, each reachable imported one with its path
// and, per reachable workflow and step, the call target compilation resolved
// from the source descriptions. Targets are hashed as resolved, since the
// library's serialisation of a source document keeps external references
// unresolved.
func fingerprint(
	ctx context.Context,
	units map[string]*unit,
	workflowID string,
	cfg Config,
	flows map[string]*flow,
) (string, error) {
	docs := make([][]byte, 0, 2*len(units))
	for _, path := range slices.Sorted(maps.Keys(units)) {
		var doc bytes.Buffer
		if err := arazzo.Marshal(ctx, units[path].doc.Arazzo, &doc); err != nil {
			return "", err
		}
		if path != "" {
			docs = append(docs, []byte(path))
		}
		docs = append(docs, doc.Bytes())
	}
	config, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	type target struct {
		Workflow    string                `json:"workflow"`
		Step        string                `json:"step"`
		Source      string                `json:"source"`
		Kind        CallKind              `json:"kind"`
		Operation   Operation             `json:"operation"`
		ContentType string                `json:"contentType"`
		Timeout     time.Duration         `json:"timeout"`
		Security    []SecurityRequirement `json:"security"`
	}
	var targets []target
	for _, id := range slices.Sorted(maps.Keys(flows)) {
		for _, s := range flows[id].steps {
			if s.workflow != "" {
				continue
			}
			t := target{
				Workflow: id, Step: s.id, Source: s.source, Kind: s.kind, Operation: s.op,
				Timeout: s.timeout, Security: s.security,
			}
			if s.body != nil {
				t.ContentType = s.body.contentType
			}
			targets = append(targets, t)
		}
	}
	resolved, err := json.Marshal(targets)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, b := range slices.Concat([][]byte{[]byte(workflowID), config, docs[0], resolved}, docs[1:]) {
		_ = binary.Write(h, binary.BigEndian, uint64(len(b)))
		_, _ = h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
