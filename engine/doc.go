// Package engine executes Arazzo workflows as a deterministic state machine.
//
// Compile analyses a workflow of a Document into an immutable Workflow.
// Workflow.Start returns a Machine that emits effects (Call, Sleep) and
// consumes their results. Executable.Run drives a Machine with Clients; a
// durable-execution host drives it itself.
//
// # Effect protocol
//
// Until Machine.Outcome reports the result, a host:
//
//   - starts every effect in Machine.Pending it has not started, in Seq order;
//   - answers each as it completes, in any order: Deliver for a Call, Wake for
//     a Sleep;
//   - stops any effect that left Pending unanswered: it was cancelled.
//
// ErrStaleEffect from Deliver or Wake means the answer was ignored and nothing
// changed. A Snapshot may be taken between Deliver and Wake calls; after
// Workflow.Restore, the host re-starts the pending effects.
//
// # Determinism
//
// A Machine's effects and outcome depend only on its Workflow, its inputs and
// the ordered deliveries. A host that replays recorded deliveries in order gets
// the same effects.
//
// # Values
//
// Values follow the JSON data model: nil, bool, json.Number, string, []any and
// map[string]any. Numbers are always json.Number, including in Run's outputs.
//
// # Documents
//
// NewDocument copies a parsed document, validates the copy and marshals it.
// Compile only reads a Document, so calls may run concurrently; a compiled
// Workflow is safe for concurrent use.
package engine
