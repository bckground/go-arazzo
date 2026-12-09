package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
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
// document, Config or format version fails with ErrSnapshotMismatch. The host
// restarts the restored machine's pending effects.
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
	return &Machine{wf: w, st: s.machineState}, nil
}

// fingerprint hashes what a compilation depends on: the workflow ID, the
// Config, the Arazzo document and, per reachable workflow and step, the call
// target compilation resolved from the source descriptions. Targets are hashed
// as resolved, since the library's serialisation of a source document keeps
// external references unresolved.
func fingerprint(ctx context.Context, a *arazzo.Arazzo, workflowID string, cfg Config, flows map[string]*flow) (string, error) {
	var doc bytes.Buffer
	if err := arazzo.Marshal(ctx, a, &doc); err != nil {
		return "", err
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
			t := target{Workflow: id, Step: s.id, Source: s.source, Kind: KindHTTP, Operation: s.op,
				Timeout: s.timeout, Security: s.security}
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
	for _, b := range [][]byte{[]byte(workflowID), config, doc.Bytes(), resolved} {
		_ = binary.Write(h, binary.BigEndian, uint64(len(b)))
		_, _ = h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
