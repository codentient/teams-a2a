package bridge

import (
	"context"
	"fmt"
	"time"
)

const stateLockRetry = 10 * time.Millisecond

// stateLockKey is separate from the execution turn lock. A running turn holds the turn
// lock for its lifetime, but holds the state lock only while reading or writing session
// state. Cancellation takes the state lock and holds it through authorization and
// Agent.Cancel, giving those operations a single linearization point without waiting for
// the agent stream to finish.
func stateLockKey(sessionKey string) string { return "state:" + sessionKey }

func (b *Bridge) withStateLock(ctx context.Context, sessionKey, owner string, fn func() error) error {
	ttl := b.o.TurnTimeout + time.Minute
	if ttl <= 0 {
		ttl = time.Minute
	}
	ticker := b.tickerFor(stateLockRetry)
	defer ticker.Stop()
	for {
		ok, err := b.o.Locks.Acquire(ctx, stateLockKey(sessionKey), owner, ttl)
		if err != nil {
			return fmt.Errorf("acquire session state lock: %w", err)
		}
		if ok {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("acquire session state lock: %w", ctx.Err())
		case <-ticker.Chan():
		}
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = b.o.Locks.Release(rctx, stateLockKey(sessionKey), owner)
	}()
	return fn()
}
