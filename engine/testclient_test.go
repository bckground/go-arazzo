package engine_test

import (
	"context"
	"sync"
	"time"

	"github.com/bckground/go-arazzo/engine"
)

// reply is one scripted answer.
type reply struct {
	res   engine.Result
	err   error
	block bool          // wait until the call's context is done, then return its error
	delay time.Duration // wait this long, ignoring the context, before answering
}

// scriptClient records calls and answers each with the next queued reply.
type scriptClient struct {
	mu      sync.Mutex
	calls   []engine.Call
	replies []reply
	started chan engine.Call // optional; receives each call as it starts
	ctxs    []context.Context
}

func newScriptClient(replies ...reply) *scriptClient {
	return &scriptClient{replies: replies}
}

func (c *scriptClient) Do(ctx context.Context, call engine.Call) (engine.Result, error) {
	c.mu.Lock()
	c.calls = append(c.calls, call)
	c.ctxs = append(c.ctxs, ctx)
	r := reply{res: engine.Result{Err: "no scripted reply"}}
	if len(c.replies) > 0 {
		r = c.replies[0]
		c.replies = c.replies[1:]
	}
	c.mu.Unlock()
	if c.started != nil {
		c.started <- call
	}
	time.Sleep(r.delay)
	if r.block {
		<-ctx.Done()
		return engine.Result{}, ctx.Err()
	}
	return r.res, r.err
}

func (c *scriptClient) contexts() []context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]context.Context(nil), c.ctxs...)
}

func (c *scriptClient) recorded() []engine.Call {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]engine.Call(nil), c.calls...)
}

// jsonResult is a response with a JSON body.
func jsonResult(status int, body string) engine.Result {
	return engine.Result{Status: status, ContentType: "application/json", Body: []byte(body)}
}
