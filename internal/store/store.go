// Package store defines persistence ports. Implementations live in separate adapters.
package store

import (
	"context"
	"errors"
	"time"

	"github.com/codentient/teams-a2a/internal/domain"
)

// ErrSessionConflict indicates that a session was modified by another writer.
var ErrSessionConflict = errors.New("session conflict")

// SessionRepository persists conversation state. PutSession is a compare-and-swap:
// the supplied Revision must match the stored revision; a successful write increments it.
type SessionRepository interface {
	GetSession(ctx context.Context, key string) (*domain.Session, error)
	PutSession(ctx context.Context, key string, session *domain.Session) error
	DeleteSession(ctx context.Context, key string) error
}

// TurnLock provides owner-checked mutual exclusion for one conversation scope.
type TurnLock interface {
	Acquire(ctx context.Context, key, owner string, ttl time.Duration) (bool, error)
	Release(ctx context.Context, key, owner string) error
}

// DeliveryDedupe records an inbound activity ID exactly once within its TTL.
type DeliveryDedupe interface {
	FirstDelivery(ctx context.Context, id string, ttl time.Duration) (bool, error)
}

// HealthChecker reports whether the backing store is available.
type HealthChecker interface {
	Ping(ctx context.Context) error
}

// Closer releases adapter resources during shutdown.
type Closer interface {
	Close() error
}
