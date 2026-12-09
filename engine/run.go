package engine

import (
	"context"
	"sync"
)

// Executable is a Workflow bound to clients.
type Executable struct {
	wf      *Workflow
	clients Clients
}

type callDone struct {
	seq int
	res Result
	err error
}

// Run executes the workflow and returns its outputs. A workflow failure is a
// *WorkflowError. If ctx is done, Run returns ctx.Err().
func (e *Executable) Run(ctx context.Context, inputs map[string]any) (map[string]any, error) {
	m, err := e.wf.Start(inputs)
	if err != nil {
		return nil, err
	}
	done := make(chan callDone)
	stop := make(chan struct{})
	running := map[int]context.CancelFunc{}
	var wg sync.WaitGroup
	defer func() {
		for _, cancel := range running {
			cancel()
		}
		close(stop)
		wg.Wait()
	}()
	for {
		if out, ok := m.Outcome(); ok {
			if out.Failure != nil {
				return nil, &WorkflowError{Failure: *out.Failure}
			}
			return out.Outputs, nil
		}
		pending := m.Pending()
		cancelLeft(running, pending)
		for _, eff := range pending {
			call, ok := eff.(Call)
			if !ok || running[call.Seq] != nil {
				continue
			}
			cctx, cancel := context.WithCancel(ctx)
			if call.Timeout > 0 {
				cancel()
				cctx, cancel = context.WithTimeout(ctx, call.Timeout)
			}
			running[call.Seq] = cancel
			wg.Go(func() {
				res, err := e.clients.Do(cctx, call)
				select {
				case done <- callDone{seq: call.Seq, res: res, err: err}:
				case <-stop:
				}
			})
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case d := <-done:
			cancel, ok := running[d.seq]
			if !ok {
				continue // cancelled earlier
			}
			cancel()
			delete(running, d.seq)
			if d.err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				d.res = Result{Err: d.err.Error()}
			}
			if err := m.Deliver(d.seq, d.res); err != nil {
				return nil, err
			}
		}
	}
}

// cancelLeft cancels running effects that are no longer pending.
func cancelLeft(running map[int]context.CancelFunc, pending []Effect) {
	still := map[int]bool{}
	for _, p := range pending {
		still[p.Sequence()] = true
	}
	for seq, cancel := range running {
		if !still[seq] {
			cancel()
			delete(running, seq)
		}
	}
}
