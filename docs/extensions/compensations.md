# Compensations

Arazzo cannot undo a step once a later one fails. go-arazzo reads a fork of Arazzo that can: a step, or a workflow,
names a _compensation_, a workflow that undoes it. When a workflow fails, the engine runs the compensations of its
steps that succeeded, newest first.

```mermaid
flowchart LR
    subgraph steps ["placeOrder"]
        direction LR
        hold["holdStock ✓"] --> charge["charge ✓"] --> confirm["confirm ✗"]
    end
    subgraph list ["its compensations, newest first"]
        direction LR
        refund["refund"] --> release["releaseStock"]
    end
    confirm -. "placeOrder fails" .-> refund
```

## The fork marker

A document that uses this extension says so in its `arazzo` field:

```yaml
arazzo: 1.1.0-bckground.1
```

- The form is `<Arazzo version>-bckground.<fork number>`. The Arazzo version is any the engine supports, 1.0.x or
  1.1.x; it selects the expression grammar and validation rules as usual.
- The fork number is `1`. It grows with every change to the fork. An engine that does not know a document's fork
  number does not compile it.
- The marker is per document. A fork document and a plain one may import each other.
- A plain document that uses a field of this extension does not compile.

> [!WARNING]
> Run a fork document only with a tool that knows the fork. Some tools reject the version. Others drop what follows
> the `-`, read the document as plain Arazzo, and ignore its compensations without a word.

## Fields

`x-*` fields are allowed where Arazzo allows them, and in the Compensation Object. In a fork document, any other field
Arazzo does not define on a Workflow Object or a Step Object is a compile error: a misspelt `compensation` would
otherwise disable undoing in silence.

### Step Object

| Field Name | Type | Description |
|---|---|---|
| compensation | [Compensation Object](#compensation-object) | Undoes this step once it has succeeded. |

### Workflow Object

| Field Name | Type | Description |
|---|---|---|
| compensation | [Compensation Object](#compensation-object) | Undoes this workflow once it has completed. It is not a default for the workflow's steps. |
| onCompensationFailure | `string` | What happens when a compensation of this workflow fails: `stop` (the default) or `continue`. See [When a compensation fails](#when-a-compensation-fails). |

### Compensation Object

| Field Name | Type | Description |
|---|---|---|
| workflowId | `string` | **REQUIRED**. The workflow to run. Any workflow qualifies: one of this document, or of an imported one as `$sourceDescriptions.<name>.<workflowId>`. |
| parameters | [{`name`, `value`}] | The workflow's inputs. Each `name` is unique. A `value` is a literal, an expression, or a string with embedded expressions. There is no `in`, and no Reusable Object. |

## Example

```yaml
arazzo: 1.1.0-bckground.1
info:
  title: Orders
  version: 1.0.0
sourceDescriptions:
  - name: shop
    url: ./shop.openapi.yaml
    type: openapi
workflows:
  - workflowId: checkout
    steps:
      - stepId: order
        workflowId: placeOrder
      - stepId: notify
        operationId: notify
        successCriteria:
          - condition: $statusCode == 202

  - workflowId: placeOrder
    steps:
      - stepId: holdStock
        operationId: holdStock
        successCriteria:
          - condition: $statusCode == 201
        outputs:
          holdId: $response.body#/id
        compensation:
          workflowId: releaseStock
          parameters:
            - {name: holdId, value: $steps.holdStock.outputs.holdId}
      - stepId: charge
        operationId: charge
        successCriteria:
          - condition: $statusCode == 201
        compensation:
          workflowId: refund
          parameters:
            - {name: chargeId, value: $response.body#/id}
      - stepId: confirm
        operationId: confirmOrder
        successCriteria:
          - condition: $statusCode == 201
        outputs:
          orderId: $response.body#/id
    compensation:
      workflowId: cancelOrder
      parameters:
        - {name: orderId, value: $steps.confirm.outputs.orderId}

  - workflowId: releaseStock
    inputs:
      type: object
      required: [holdId]
      properties:
        holdId: {type: string}
    steps:
      - stepId: release
        operationId: releaseStock
        parameters:
          - {name: id, in: path, value: $inputs.holdId}
        successCriteria:
          - condition: $statusCode == 204
        onFailure:
          - {name: again, type: retry, retryAfter: 2, retryLimit: 3}

  - workflowId: refund
    inputs:
      type: object
      required: [chargeId]
      properties:
        chargeId: {type: string}
    steps:
      - stepId: refund
        operationId: refund
        parameters:
          - {name: id, in: path, value: $inputs.chargeId}
        successCriteria:
          - condition: $statusCode == 204

  - workflowId: cancelOrder
    inputs:
      type: object
      required: [orderId]
      properties:
        orderId: {type: string}
    steps:
      - stepId: cancel
        operationId: cancelOrder
        parameters:
          - {name: id, in: path, value: $inputs.orderId}
        successCriteria:
          - condition: $statusCode == 204
```

`placeOrder` fails part-way. Its steps that succeeded are undone, newest first:

```text
placeOrder/holdStock   201   noted: releaseStock(holdId=h-7)
placeOrder/charge      201   noted: refund(chargeId=c-3)
placeOrder/confirm     500   placeOrder fails
refund/refund          204   chargeId=c-3
releaseStock/release   204   holdId=h-7
outcome: failure at placeOrder/confirm (criteria)
```

`checkout` runs `placeOrder`, which completes; then `checkout` fails. Only the compensation of the whole runs:

```text
placeOrder/holdStock   201   noted on placeOrder
placeOrder/charge      201   noted on placeOrder
placeOrder/confirm     201   placeOrder completes: its list is dropped
                             noted on checkout: cancelOrder(orderId=o-9)
checkout/notify        500   checkout fails
cancelOrder/cancel     204   orderId=o-9
outcome: failure at checkout/notify (criteria)
```

## How compensations run

```mermaid
flowchart TD
    step["A step succeeds"] --> note["Its compensation is noted on its workflow's list"]
    note --> ends{"How does the workflow end?"}
    ends -- "it fails" --> run["The list runs, newest first"]
    run --> fail["The failure proceeds, as in Arazzo"]
    ends -- "it completes" --> drop["The list is dropped"]
    drop --> ran{"Did a step run this workflow?"}
    ran -- "no" --> none["Nothing is noted"]
    ran -- "yes" --> offer["That step notes one compensation:<br/>its own, else the workflow's own"]
```

### A step succeeds

Its compensation is _noted_: appended to the list of the workflow the step belongs to.

- `parameters` are evaluated then, and the values are kept. A step's are evaluated where its `outputs` are, after
  them: `$response`, `$statusCode`, `$steps.<stepId>.outputs`, `$inputs`, and, for a step that runs a workflow,
  `$outputs`. A value that evaluates to null is left out.
- A step that succeeds again, in a loop, notes again. Each entry keeps its own values.
- A step that fails notes nothing, whatever its call did. Handle a step that can fail after taking effect in its
  `onFailure`.

### A workflow fails

After its failure actions have given up, its list runs, newest first, one compensation at a time. Each runs its
workflow with the kept values as inputs, like any workflow: its `dependsOn`, its steps, their criteria and actions.
Then the failure proceeds as in Arazzo.

A workflow run by a step compensates before that step fails, so a `retry` of the step starts clean.

### A workflow completes

Its list is dropped. From then on, one compensation undoes the workflow as a whole. If a step ran it, that step notes,
on its own workflow's list:

1. the step's `compensation`, if it has one;
2. else the workflow's own `compensation`, its `parameters` evaluated as the workflow completed, where its `outputs`
   are, after them;
3. else nothing.

A workflow's last step may be a point of no return: once an order is confirmed, releasing the stock and refunding the
charge is wrong, and cancelling the order is right. So a completed workflow is never undone step by step.

In the [example](#example), `checkout` runs `placeOrder`, then fails:

```mermaid
sequenceDiagram
    participant checkout
    participant placeOrder
    participant cancelOrder
    checkout->>placeOrder: step order runs it
    Note over placeOrder: holdStock and charge succeed, each noted here
    Note over placeOrder: confirm succeeds
    placeOrder-->>checkout: completes, its list is dropped
    Note over checkout: cancelOrder is noted (orderId o-9)
    Note over checkout: notify fails
    checkout->>cancelOrder: runs as the compensation
    cancelOrder-->>checkout: completes
    Note over checkout: checkout fails
```

A workflow that completes without a compensation, on it or on the step that ran it, is not undone.

### Other ways into a workflow

| How the workflow runs | Its compensations |
|---|---|
| A `goto` action with `workflowId` | The list follows the transfer: the chain is one run. If it completes, the last workflow's own `compensation` is the one offered. |
| A `retry` action with `workflowId` | When that workflow completes, its own `compensation` is noted for the step being retried. |
| Workflow `dependsOn` | A dependency that completes is never compensated: it runs once and the whole run shares it. One that fails part-way compensates its own steps first. |
| As a compensation | Nothing is noted, at any depth. See [Writing a compensation workflow](#writing-a-compensation-workflow). |

A `receive` step that waits in the background notes its compensation when it is joined. Cancelled, or never joined, it
notes nothing.

## When a compensation fails

A compensation fails when its workflow fails, or when its inputs do not satisfy that workflow's `inputs`.

From then on the run cannot succeed. No failure action of an enclosing workflow is consulted again: each fails in
turn. `onCompensationFailure` of the workflow being compensated decides what else runs:

| Value | Effect |
|---|---|
| `stop` | No further compensation runs, in any workflow. An older compensation may be unsafe once a newer one has failed. |
| `continue` | The rest of this workflow's list runs. Each enclosing workflow then compensates as it fails, under its own setting. |

The run reports the failure that started it, and every compensation that failed or did not run.

In the [example](#example), with the default `stop`, a refund that fails leaves the stock held, and says so:

```text
placeOrder/holdStock   201   noted: releaseStock(holdId=h-7)
placeOrder/charge      201   noted: refund(chargeId=c-3)
placeOrder/confirm     500   placeOrder fails
refund/refund          500   the compensation fails: no further one runs
outcome: failure at placeOrder/confirm (criteria)
         refund(chargeId=c-3) for placeOrder/charge: failed
         releaseStock(holdId=h-7) for placeOrder/holdStock: not run
```

## Writing a compensation workflow

A compensation is an ordinary workflow. It can also run on its own.

- **It sees only its inputs.** `parameters` are read when the step succeeds; everything inside the workflow is read
  when it runs, which may be much later. Pass every value it needs.
- **Declare its inputs.** They are checked against the workflow's `inputs` when the compensation starts. An
  expression may only read an input the workflow declares.
- **State when it worked.** A step without `successCriteria` succeeds on any response. A refund answered with a 500
  would count as done.
- **Let it retry.** Nothing is compensated inside a compensation, its own steps included, and a compensation that
  completes is never undone. Give its steps `onFailure` retries instead. They apply even after another compensation
  has failed.
- **Make it safe to repeat.** A retry, or a host that delivers a call twice, runs it again.
- **Mind what it keeps.** Parameter values are part of the run's state: they are in its snapshots, and in the reported
  compensations.

## In Go

`Outcome.Compensations` and `WorkflowError.Compensations` list, newest first, the compensations that failed or did
not run. An empty list on a failed run means every compensation that was due completed.

```go
_, err := exec.Run(ctx, inputs)
var failed *engine.WorkflowError
if errors.As(err, &failed) {
	for _, c := range failed.Compensations {
		if c.Failure == nil {
			log.Printf("not run: %s for %s/%s with %v", c.Target, c.Workflow, c.Step, c.Inputs)
			continue
		}
		log.Printf("failed: %s for %s/%s: %s", c.Target, c.Workflow, c.Step, c.Failure.Message)
	}
}
```

| Field | Meaning |
|---|---|
| `Workflow`, `Step` | The step the compensation undoes. |
| `Target` | The compensation workflow. |
| `Inputs` | The values kept for it. |
| `Failure` | Why it failed. Nil: it did not run. |

- A compensation's calls are ordinary calls. Their `Call.Workflow` is the compensation workflow's ID.
- `Workflow.Requirements` covers compensation workflows: they need clients like any other.
- The run's state holds every noted compensation, so compensations survive `Snapshot` and `Restore`. Snapshots taken
  before this extension, format version 1, are rejected.
- If the loop guard ends a run, no compensation runs and each is reported as not run. If it trips inside a
  compensation, that compensation fails and no further one runs.

## Compile errors

| Document | Error |
|---|---|
| Any | A fork number the engine does not know (`ErrUnsupported`). |
| Plain | A field of this extension on a workflow or step. |
| Fork | A field on a workflow or step that neither Arazzo nor the fork defines. |
| Fork | A field of this extension written twice, or merged in with a YAML merge key (`<<`). |
| Fork | A `compensation` that is not an object, has an unknown or repeated field, lacks `workflowId`, or names a workflow that does not exist. |
| Fork | `parameters` that is not a list; a parameter with an unknown or repeated field, without `name` or `value`, or with a name already used; a value whose expression does not parse. |
| Fork | A compensation parameter that reads an input, a step or a step output its workflow does not declare. |
| Fork | A compensation parameter that reads the outputs of a later step, in an Arazzo 1.1 workflow whose steps do not use `dependsOn`. |
| Fork | `onCompensationFailure` other than `stop` or `continue`. |

## Not supported

- A compensation that is a single operation call. Wrap the call in a workflow.
- A compensation for a `dependsOn` workflow that completed, or for the workflow the host started.
- Compensating a run the host abandons: the engine cannot know.
- Undoing a completed workflow by its steps' compensations.
