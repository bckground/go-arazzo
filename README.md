# go-arazzo

[![CI](https://github.com/bckground/go-arazzo/actions/workflows/ci-cd-main.yml/badge.svg)](https://github.com/bckground/go-arazzo/actions/workflows/ci-cd-main.yml)

Executes [Arazzo](https://spec.openapis.org/arazzo/latest.html) 1.0 and 1.1 workflows in Go.

- **Deterministic.** The engine is a state machine. It emits calls and sleeps, and consumes their results. It does no
  I/O and reads no clock.
- **Durable-execution friendly.** Replay recorded results and it emits the same effects. Or snapshot it and resume in
  another process. No dependency on any durable execution engine.
- **Injected clients.** Every outside call goes through a client you provide, one per source description. A workflow
  that may use a source description with no client fails before anything runs.
- **HTTP included.** `httpclient` calls OpenAPI source descriptions and applies their security schemes. Bring your own
  client for AsyncAPI source descriptions.

Parsing and validation come from [speakeasy-api/openapi](https://github.com/speakeasy-api/openapi).

Status: pre-release. The API may change.

## Install

```sh
go get github.com/bckground/go-arazzo
```

## Run a workflow

```go
const path = "checkout.arazzo.yaml"
f, err := os.Open(path)
if err != nil {
	return nil, err
}
defer f.Close()

// Parse and load with the speakeasy library.
doc, _, err := arazzo.Unmarshal(ctx, f)
if err != nil {
	return nil, err
}
sources, errs := arazzo.LoadSourceDescriptions(ctx, doc, arazzo.LoadSourcesOptions{DocumentLocation: path})
if len(errs) > 0 {
	return nil, errs[0]
}

// Copy and validate the document once; compile as many workflows as needed.
d, err := engine.NewDocument(ctx, doc, sources)
if err != nil {
	return nil, err
}

// Compile one workflow. MaxRetryDelay is required: it caps every retry wait.
wf, err := engine.Compile(ctx, d, "checkout",
	engine.Config{MaxRetryDelay: time.Minute})
if err != nil {
	return nil, err
}

// One client per source description, keyed by its name.
petstore, err := httpclient.New(sources.Get("petstore").OpenAPI,
	httpclient.ClientOptions.HTTPClient(&http.Client{Timeout: 10 * time.Second}),
	httpclient.ClientOptions.Secrets(func(_ context.Context, key string) (string, error) {
		return os.Getenv(key), nil // key is the security scheme name
	}),
)
if err != nil {
	return nil, err
}

// Bind fails if the workflow may use a source description with no client.
exec, err := wf.Bind(engine.Clients{"petstore": petstore})
if err != nil {
	return nil, err
}
return exec.Run(ctx, map[string]any{"petId": 42})
```

Numbers in outputs are `json.Number`. A response body that is not JSON, XML, `text/*` or form data is a base64 string.

## Under a durable execution engine

Skip `Run` and drive the machine yourself. Clients live where calls are made (for example an activity worker); the
workflow side never holds them.

```go
m, err := wf.Start(inputs)
if err != nil {
	return engine.Outcome{}, err
}
started := map[int]bool{}
for {
	if out, done := m.Outcome(); done {
		return out, nil
	}
	pending := map[int]bool{}
	for _, e := range m.Pending() {
		pending[e.Sequence()] = true
		if !started[e.Sequence()] {
			started[e.Sequence()] = true
			host.Start(e) // engine.Call: an activity calling clients.Do. engine.Sleep: a timer.
		}
	}
	for seq := range started {
		if !pending[seq] {
			delete(started, seq)
			host.Stop(seq) // cancelled by the workflow
		}
	}
	seq, result := host.WaitAny()
	delete(started, seq)
	if result == nil {
		err = m.Wake(seq)
	} else {
		err = m.Deliver(seq, *result)
	}
	if err != nil {
		return engine.Outcome{}, err
	}
}
```

`host` stands for your engine's primitives. Rules:

- Start pending effects in `Seq` order. Answer them in any order.
- The order of answers is the only thing, besides inputs, that the machine's behaviour depends on. Replay it as
  recorded.
- `ErrStaleEffect` means the answer was ignored and nothing changed. Safe under at-least-once delivery.
- Usually one effect is pending. Arazzo 1.1 `receive` steps do not block, so several can be.

For checkpointing hosts:

```go
data, err := m.Snapshot()   // between Deliver/Wake calls
m, err = wf.Restore(data)   // then re-start m.Pending()
```

A snapshot only restores into the workflow, documents and `Config` it came from.

## Secrets

Calls carry security scheme names and types, never secret values. `httpclient` looks secrets up by scheme name when
it makes the call, so nothing secret reaches machine state, snapshots or a host's history.

| Scheme | Secret returned by `ClientOptions.Secrets` |
|---|---|
| `apiKey` | the key |
| `http` `basic` | `user:password` |
| `http` `bearer`, `oauth2`, `openIdConnect` | the token |
| `mutualTLS` | PEM text: certificate chain and unencrypted private key |

- Return `httpclient.ErrSecretNotFound` when a key has no secret.
- `ClientOptions.Certificates` returns a `*tls.Certificate` instead of PEM, for keys that cannot leave an HSM or
  hardware token.
- Mutual-TLS certificates come only from these functions, never from the `*http.Client` or the system.
- No login flows: supply tokens, not credentials to obtain them.
- When a scheme was applied, a redirect to another origin is not followed; the redirect response is the result.

## Files

An `httpclient.File` request body streams from its `io.Reader`. Workflow values never hold one: a client wrapping
`httpclient` puts it in the `Call`'s body payload. Its `Body` is read once, so give each call a fresh `File`.

- Whole body: `Size` sets `Content-Length`; -1 sends it chunked. The `Content-Type` is the step's, or the `File`'s
  when the step's is empty or a range such as `*/*`.
- `multipart/form-data`: the payload is an object, one part per member in key order. A `File` is a file part;
  strings, numbers and booleans are text parts; objects are JSON parts; an array is one part per item; null is
  skipped.
- A `File` anywhere else is an error.

`ClientOptions.ResponseBody` reads response bodies instead of `httpclient`: for example, to stream a download to
storage and give the workflow a reference to it.

## Imported workflows

Workflows in other Arazzo documents need one `engine.Document` per `arazzo`-type source description, in
`Document.Imports`. Their names are prefixed with the import path: workflow `billing/charge`, client key
`billing/ledger`.

## Compensations

Arazzo has no way to undo a step once a later one fails. This engine reads a fork of Arazzo that does. A fork
document says so in its version:

```yaml
arazzo: 1.1.0-bckground.1
```

A step, or a workflow, may then name a compensation: a workflow that undoes it.

```yaml
workflows:
  - workflowId: placeOrder
    steps:
      - stepId: charge
        operationId: charge
        compensation:
          workflowId: refund
          parameters:
            - {name: chargeId, value: $response.body#/id}
      - stepId: confirm
        operationId: confirm
        outputs: {orderId: $response.body#/id}
    compensation:
      workflowId: cancelOrder
      parameters:
        - {name: orderId, value: $steps.confirm.outputs.orderId}
```

- When a workflow fails, the compensations of its steps that succeeded run, newest first. Then the failure proceeds
  as usual: a caller's retry starts clean.
- `parameters` are read when the step succeeds. They become the compensation workflow's inputs.
- A step that fails notes nothing, even if its call, or the workflow it ran, took effect. Handle that in the step's
  `onFailure`.
- Once a workflow completes, its steps' compensations are gone. If its caller fails later, what runs is the
  compensation of the calling step, else the workflow's own, else nothing.
- If a compensation fails, the run fails and no further compensation runs. A workflow with
  `onCompensationFailure: continue` runs its remaining ones anyway.
- `Outcome.Compensations` and `WorkflowError.Compensations` list every compensation that failed or did not run, with
  its inputs.
- Nothing is compensated inside a compensation. Give a compensation its own `onFailure` retries instead.
- A completed `dependsOn` workflow is not compensated. One that fails part-way compensates its own steps first.

A plain document that uses these fields does not compile. A fork document does not compile with any other field
Arazzo does not define on a workflow or step, `x-*` extensions aside.

## Limits

- No XPath; no payload replacements on XML bodies.
- JSONPath is RFC 9535 only.
- AsyncAPI 3.x only, and no bundled AsyncAPI client.
- Only `receive` steps run concurrently.
- Syntax errors in conditions fail compilation.
- A workflow that loops 10,000 times without making a call or sleeping fails with kind `loop`.
- `Compile` calls run one at a time, process-wide.
- A snapshot taken before compensations existed (format version 1) cannot be restored.

## Development

Tools are pinned in `mise.toml`.

```sh
mise install
mise run test       # go test -race ./...
mise run lint
mise run generate   # go-options, after editing httpclient/opts.go
```
