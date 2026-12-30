# AGENTS.md

This file provides guidance to coding agents when working with code in this repository.

## Commands

Run Go through mise, which pins the toolchain: `mise exec -- go …`. Tasks are in `mise.toml`.

```sh
mise run test                                             # go test -race ./...  (engine takes ~3 s)
mise exec -- go test -race -run 'TestReplay/<scenario name>' ./engine   # one replay scenario
mise exec -- go test -race -run TestRetryDelay ./engine   # one test
mise run lint
mise run generate                                         # after editing httpclient/opts.go
```

Iterate with `-run`; run the full suite once before finishing. In a scenario name, spaces become underscores:
`'TestReplay/pet_1.0:_linear'`.

## Architecture

A library that executes Arazzo 1.0/1.1 workflows as a deterministic state machine.

```
speakeasy arazzo/openapi/asyncapi types
  └─ engine.Compile (compile*.go) ─> Workflow: immutable, holds no library types or YAML nodes
       └─ Workflow.Start ─> Machine (machine*.go): emits Call/Sleep effects, consumes results
            ├─ Executable.Run (run.go): drives a Machine with injected Clients
            └─ or a durable-execution host drives it (Pending / Deliver / Wake / Snapshot / Restore)
httpclient      implements engine.Client for OpenAPI source descriptions
internal/expr   expressions, criteria, selectors, templates; takes plain specs, never imports engine
internal/replay test-only simulator of a replay-based durable engine (history, crash, replay)
```

- `Machine.advance` is the single loop that moves a machine; everything else reacts to one delivery.
- Frames (`machine_frame.go`) model workflow nesting: sub-workflow steps, `dependsOn` runs, retry detours, tail calls.
- `receive` steps are promises (`machine_async.go`): started, settled on delivery, joined later. They are the only
  reason more than one effect can be pending. `prepare` is the one gate every step start passes through.
- A fork document (`arazzo: <base>-bckground.1`) may declare compensations. The library does not know fork fields:
  `compile_fork.go` reads them from the YAML nodes it keeps. Each frame keeps the compensations its steps noted; a
  failing frame stays on the stack while `compensate` (`machine_compensation.go`) runs them, newest first.
- Names from imported documents are path-qualified: workflow `billing/charge`, client key `billing/ledger`.

The design spec is `.local/specs/2026-12-09-arazzo-engine-design.md` (git-ignored, so absent from a fresh clone). Its
decisions table is the rule wherever the Arazzo text is silent; read it before changing behaviour, and record new
rulings there.

## Invariants

- **Determinism.** The machine and `internal/expr` use no I/O, clock, randomness, goroutines or global state, and sort
  keys wherever map order could reach output. Behaviour depends only on the workflow, the inputs and the ordered
  deliveries. Goroutines and timers live in `run.go` alone.
- **All machine state is in `machineState`**, as plain JSON-tagged data. State added anywhere else is lost on
  `Snapshot`/`Restore`. New state also needs a consistency check in `Restore` (`snapshot.go`).
- **The snapshot fingerprint lists resolved step fields by hand** (`target` in `snapshot.go`). Anything compilation
  extracts from a source description into a step belongs in that struct.
- **Values** are `nil`, `bool`, `json.Number`, `string`, `[]any`, `map[string]any`. Convert at the boundary with
  `expr.Normalize`; strings entering state are made valid UTF-8 so state equals its serialised form.
- **Secrets stay in `httpclient`.** `Call` carries security scheme names and types; values are looked up per call and
  redacted from `Result.URL` and error text.
- **Problems found statically are compile findings.** Unsupported features carry `ErrUnsupported`. A run-time
  failure is a `Failure` with a `FailureKind`.
- **YAML values convert through the compiler** (`c.value`), which enforces the shared node budget and alias checks.
- **`Compile` only reads.** The speakeasy library's validation and serialisation write to the document they work
  on, so they run once, in `NewDocument`, on a private copy. Code that calls either belongs there.
- **Dependencies** are `speakeasy-api/openapi`, `speakeasy-api/jsonpath`, `santhosh-tekuri/jsonschema/v6`. Tests use
  the standard library. Generated options use `-cmp=false` to keep `go-cmp` out.
- **Fork fields are listed by hand** (`workflowForkFields`, `stepForkFields` in `compile_fork.go`). A fork document
  rejects any other field the library does not know on a workflow or step. A new fork field, or a change to what an
  existing one means, raises the fork number.
- **Nothing is noted in a compensation run**, and a failed compensation fails the run: from then on no enclosing
  workflow's failure actions are consulted. A compensation's own failure actions still apply.

## Testing

- Engine behaviour is proven by the `scenarios` table in `engine/replay_test.go`. Each row runs through
  `internal/replay` with a crash after every event, snapshot/restore at every answer, ten fresh runs of a separately
  compiled copy, every completion order of concurrent effects, and stale-delivery checks. A new engine behaviour is a
  new row (fixture in `engine/testdata/`, or inline `src`).
- Shared helpers: `loadDoc`, `inlineDoc`, `compile`, `drive`, `trace` (`engine/helpers_test.go`) and
  `newScriptClient`, `jsonResult` (`engine/testclient_test.go`).
- `e2e_test.go` wires real files, the compiler and `httpclient` against an `httptest.Server`.
- Every `engine` test calls `t.Parallel()` first, so tests share no mutable state. Exception:
  `TestCompileNodeBudget` measures the process's allocations and must not run in parallel.
- A test that waits on a timer runs inside `synctest.Test` and asserts exact elapsed time. HTTP servers come from
  `httptest.NewTestServer`, whose in-memory network works there.
- `TestLibraryKeepsForkFields` pins the library behaviour fork documents rely on; a library upgrade that fails it
  needs a decision, not a test edit.

## Conventions

- Use the Arazzo text's vocabulary in names and prose: "source description", "workflow", "step".
- `httpclient` options are generated by `go-options` from `httpclient/opts.go`; `zz_generated.*` files are output.
