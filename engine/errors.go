package engine

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Sentinel errors.
var (
	ErrUnsupported = errors.New("unsupported")
	ErrStaleEffect = errors.New("stale effect")
	// ErrSnapshotMismatch: the snapshot is of another workflow, document, Config or format version.
	ErrSnapshotMismatch = errors.New("snapshot mismatch")
	// ErrSnapshotInvalid: the snapshot's state is inconsistent.
	ErrSnapshotInvalid = errors.New("snapshot invalid")
)

// ConfigError reports an invalid Config field.
type ConfigError struct{ Field, Message string }

func (e *ConfigError) Error() string {
	return fmt.Sprintf("invalid config %s: %s", e.Field, e.Message)
}

// Finding is one compile problem. Err is an optional cause, e.g. ErrUnsupported.
type Finding struct {
	Workflow, Step, Field, Message string
	Err                            error
}

func (f Finding) String() string {
	var loc []string
	for _, p := range []string{f.Workflow, f.Step, f.Field} {
		if p != "" {
			loc = append(loc, p)
		}
	}
	if len(loc) == 0 {
		return f.Message
	}
	return strings.Join(loc, "/") + ": " + f.Message
}

// CompileError lists every finding.
type CompileError struct{ Findings []Finding }

func (e *CompileError) Error() string {
	parts := make([]string, len(e.Findings))
	for i, f := range e.Findings {
		parts[i] = f.String()
	}
	return fmt.Sprintf("%d compile finding(s): %s", len(parts), strings.Join(parts, "; "))
}

// Unwrap returns the non-nil Finding.Err values.
func (e *CompileError) Unwrap() []error {
	var errs []error
	for _, f := range e.Findings {
		if f.Err != nil {
			errs = append(errs, f.Err)
		}
	}
	return errs
}

// MissingClientsError lists source descriptions without a client.
type MissingClientsError struct{ Missing []Requirement }

func (e *MissingClientsError) Error() string {
	names := make([]string, len(e.Missing))
	for i, r := range e.Missing {
		names[i] = r.Source
	}
	slices.Sort(names)
	return "missing clients for source descriptions: " + strings.Join(names, ", ")
}

// InputError reports invalid workflow inputs.
type InputError struct{ Workflow, Message string }

func (e *InputError) Error() string {
	return fmt.Sprintf("invalid inputs for workflow %q: %s", e.Workflow, e.Message)
}

// WorkflowError reports a failed workflow.
type WorkflowError struct {
	Failure       Failure
	Compensations []Compensation // as in Outcome
}

func (e *WorkflowError) Error() string {
	f := e.Failure
	msg := fmt.Sprintf("workflow %q step %q failed (%s): %s", f.Workflow, f.Step, f.Kind, f.Message)
	if n := len(e.Compensations); n > 0 {
		msg += fmt.Sprintf("; %d compensation(s) not completed", n)
	}
	return msg
}
