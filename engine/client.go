// Package engine executes Arazzo workflows as a deterministic state machine.
package engine

import (
	"context"
	"fmt"
)

// Client performs a Call.
type Client interface {
	Do(ctx context.Context, call Call) (Result, error)
}

// Clients routes a Call to the Client registered for its source description.
type Clients map[string]Client

// Do dispatches call to the client for call.Source.
func (c Clients) Do(ctx context.Context, call Call) (Result, error) {
	cl := c[call.Source]
	if cl == nil {
		return Result{}, fmt.Errorf("no client for source %q", call.Source)
	}
	return cl.Do(ctx, call)
}
