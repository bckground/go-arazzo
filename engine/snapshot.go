package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"strconv"

	"github.com/speakeasy-api/openapi/arazzo"
	"github.com/speakeasy-api/openapi/asyncapi"
	"github.com/speakeasy-api/openapi/openapi"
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
// Config, the Arazzo document and each source description's loaded document,
// in document order. Documents are hashed in the library's serialisation,
// which follows document order; locations are left out.
func fingerprint(ctx context.Context, doc Document, workflowID string, cfg Config) (string, error) {
	h := sha256.New()
	put(h, workflowID)
	put(h, strconv.FormatInt(int64(cfg.MaxRetryDelay), 10))
	var buf bytes.Buffer
	if err := arazzo.Marshal(ctx, doc.Arazzo, &buf); err != nil {
		return "", err
	}
	put(h, buf.String())
	for _, sd := range doc.Arazzo.SourceDescriptions {
		put(h, sd.Name)
		buf.Reset()
		var err error
		src := doc.Sources.Get(sd.Name)
		switch {
		case src == nil:
			put(h, "")
		case src.OpenAPI != nil:
			put(h, "openapi")
			err = openapi.Marshal(ctx, src.OpenAPI, &buf)
		case src.AsyncAPI != nil:
			put(h, "asyncapi")
			err = asyncapi.Marshal(ctx, src.AsyncAPI, &buf)
		case src.Arazzo != nil:
			put(h, "arazzo")
			err = arazzo.Marshal(ctx, src.Arazzo, &buf)
		default:
			put(h, "")
		}
		if err != nil {
			return "", err
		}
		put(h, buf.String())
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// put writes s length-prefixed, so field boundaries are unambiguous.
func put(h hash.Hash, s string) {
	_ = binary.Write(h, binary.BigEndian, uint64(len(s)))
	_, _ = h.Write([]byte(s))
}
