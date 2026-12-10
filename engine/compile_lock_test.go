package engine

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestCompileWaitHonoursContext: while another Compile holds the slot, a
// waiting Compile returns its context's error.
func TestCompileWaitHonoursContext(t *testing.T) {
	compileSlot <- struct{}{}
	defer func() { <-compileSlot }()
	cfg := Config{MaxRetryDelay: time.Minute}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	soon, cancelSoon := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelSoon()
	for _, ctx := range []context.Context{cancelled, soon} {
		done := make(chan error, 1)
		go func() {
			_, err := Compile(ctx, Document{}, "w", cfg)
			done <- err
		}()
		select {
		case err := <-done:
			if !errors.Is(err, ctx.Err()) {
				t.Errorf("Compile = %v, want %v", err, ctx.Err())
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Compile waited past its context")
		}
	}
}
