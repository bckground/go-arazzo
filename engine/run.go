package engine

import (
	"context"
	"errors"
	"sync"
	"time"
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
// *WorkflowError. If ctx is done, Run returns ctx.Err(). Run waits for
// in-flight client calls to return, so a client that ignores its context
// delays Run's return.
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
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pending := m.Pending()
		cancelLeft(running, pending)
		for _, eff := range pending {
			call, ok := eff.(Call)
			if !ok || running[call.Seq] != nil {
				continue
			}
			cctx, cancel := callContext(ctx, call.Timeout)
			running[call.Seq] = cancel
			wg.Go(func() {
				res, err := e.clients.Do(cctx, call)
				if err == nil && errors.Is(cctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
					err = context.DeadlineExceeded // expired calls fail even if the client answered
				}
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

// callContext bounds a call by its timeout, if any.
func callContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout > 0 {
		return context.WithTimeout(ctx, timeout)
	}
	return context.WithCancel(ctx)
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
