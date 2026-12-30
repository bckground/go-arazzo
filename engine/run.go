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

// done is a finished effect: a call's result, or a sleep that elapsed.
type done struct {
	seq   int
	res   Result
	err   error
	woken bool
}

// Run executes the workflow and returns its outputs. A workflow failure is a
// *WorkflowError. Its Compensations lists the compensations that failed or did
// not run. If ctx is done, Run returns ctx.Err(). Run waits for
// in-flight client calls to return, so a client that ignores its context
// delays Run's return.
func (e *Executable) Run(ctx context.Context, inputs map[string]any) (map[string]any, error) {
	m, err := e.wf.Start(inputs)
	if err != nil {
		return nil, err
	}
	finished := make(chan done)
	stop := make(chan struct{})
	running := map[int]context.CancelFunc{}
	var wg sync.WaitGroup
	report := func(d done) {
		select {
		case finished <- d:
		case <-stop:
		}
	}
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
				return nil, &WorkflowError{Failure: *out.Failure, Compensations: out.Compensations}
			}
			return out.Outputs, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pending := m.Pending()
		cancelLeft(running, pending)
		for _, eff := range pending {
			if running[eff.Sequence()] != nil {
				continue
			}
			switch eff := eff.(type) {
			case Call:
				cctx, cancel := callContext(ctx, eff.Timeout)
				running[eff.Seq] = cancel
				wg.Go(func() {
					res, err := e.clients.Do(cctx, eff)
					if err == nil && errors.Is(cctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
						err = context.DeadlineExceeded // expired calls fail even if the client answered
					}
					report(done{seq: eff.Seq, res: res, err: err})
				})
			case Sleep:
				sctx, cancel := context.WithCancel(ctx)
				running[eff.Seq] = cancel
				wg.Go(func() {
					t := time.NewTimer(eff.Duration)
					defer t.Stop()
					select {
					case <-t.C:
						report(done{seq: eff.Seq, woken: true})
					case <-sctx.Done():
					}
				})
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case d := <-finished:
			cancel, ok := running[d.seq]
			if !ok {
				continue // cancelled earlier
			}
			cancel()
			delete(running, d.seq)
			if d.woken {
				if err := m.Wake(d.seq); err != nil {
					return nil, err
				}
				continue
			}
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
