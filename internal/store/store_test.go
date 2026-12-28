package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/codentient/teams-a2a/internal/domain"
	"github.com/codentient/teams-a2a/internal/store"
	"github.com/codentient/teams-a2a/internal/store/memory"
	redisadapter "github.com/codentient/teams-a2a/internal/store/redis"
	goredis "github.com/redis/go-redis/v9"
)

type adapter interface {
	store.SessionRepository
	store.TurnLock
	store.DeliveryDedupe
	store.HealthChecker
	store.Closer
}

func stores(t *testing.T) map[string]adapter {
	mr := miniredis.RunT(t)
	return map[string]adapter{
		"memory": memory.NewMemory(time.Hour, 2),
		"redis":  redisadapter.NewRedisFromClient(goredis.NewClient(&goredis.Options{Addr: mr.Addr()}), "t:", time.Hour),
	}
}

func TestStoreContract(t *testing.T) {
	for name, s := range stores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			defer s.Close()

			if got, err := s.GetSession(ctx, "k"); err != nil || got != nil {
				t.Fatalf("missing session: %v %v", got, err)
			}
			in := &domain.Session{ContextID: "ctx-1", Pending: &domain.Pending{Kind: domain.PendingAskUser, Nonce: "n", Questions: []domain.Question{{Text: "q?"}}}}
			if err := s.PutSession(ctx, "k", in); err != nil {
				t.Fatal(err)
			}
			got, err := s.GetSession(ctx, "k")
			if err != nil || got.ContextID != "ctx-1" || got.Pending.Questions[0].Text != "q?" {
				t.Fatalf("round trip: %+v %v", got, err)
			}
			got.ContextID = "mutated"
			again, _ := s.GetSession(ctx, "k")
			if again.ContextID != "ctx-1" {
				t.Fatal("stored sessions must not alias returned values")
			}
			_ = s.DeleteSession(ctx, "k")
			if got, _ := s.GetSession(ctx, "k"); got != nil {
				t.Fatal("delete failed")
			}

			if first, _ := s.FirstDelivery(ctx, "a1", time.Minute); !first {
				t.Fatal("first delivery should be new")
			}
			if first, _ := s.FirstDelivery(ctx, "a1", time.Minute); first {
				t.Fatal("redelivery must be detected")
			}

			if ok, _ := s.Acquire(ctx, "l", "owner-1", time.Minute); !ok {
				t.Fatal("free lock should be acquired")
			}
			if ok, _ := s.Acquire(ctx, "l", "owner-2", time.Minute); ok {
				t.Fatal("held lock must not be acquired by another owner")
			}
			_ = s.Release(ctx, "l", "owner-2") // not the holder: no effect
			if ok, _ := s.Acquire(ctx, "l", "owner-2", time.Minute); ok {
				t.Fatal("release by a non-holder must not free the lock")
			}
			_ = s.Release(ctx, "l", "owner-1")
			if ok, _ := s.Acquire(ctx, "l", "owner-2", time.Minute); !ok {
				t.Fatal("released lock should be acquirable")
			}
		})
	}
}

func TestSessionRevisionConflict(t *testing.T) {
	for name, s := range stores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			defer s.Close()

			initial := &domain.Session{ContextID: "initial"}
			if err := s.PutSession(ctx, "revision", initial); err != nil {
				t.Fatal(err)
			}
			current, err := s.GetSession(ctx, "revision")
			if err != nil {
				t.Fatal(err)
			}
			if current.Revision != 1 {
				t.Fatalf("new session revision = %d, want 1", current.Revision)
			}

			newer := &domain.Session{ContextID: "newer", Revision: current.Revision}
			if err := s.PutSession(ctx, "revision", newer); err != nil {
				t.Fatal(err)
			}

			stale := &domain.Session{ContextID: "stale", Revision: current.Revision}
			if err := s.PutSession(ctx, "revision", stale); !errors.Is(err, store.ErrSessionConflict) {
				t.Fatalf("stale write error = %v, want ErrSessionConflict", err)
			}
			got, err := s.GetSession(ctx, "revision")
			if err != nil {
				t.Fatal(err)
			}
			if got.ContextID != "newer" || got.Revision != current.Revision+1 {
				t.Fatalf("stale write changed stored session: %+v", got)
			}
		})
	}
}

func TestPendingFormSessionRoundTrip(t *testing.T) {
	for name, s := range stores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			defer s.Close()
			expires := time.Date(2026, 12, 27, 21, 0, 0, 0, time.UTC)
			in := &domain.Session{ContextID: "ctx-form", Pending: &domain.Pending{Kind: domain.PendingFormInput, TaskID: "task-1", ContextID: "ctx-form", RequesterID: "alice", CreatedAt: expires.Add(-time.Minute), Form: &domain.PendingForm{
				Token: "secret-token", TaskID: "task-1", ContextID: "ctx-form", RequesterID: "alice", ExpiresAt: expires,
				Collection: domain.InputCollectionNative, MaxTextBytes: domain.MaxInputFormTextBytes, CardRef: "card-1", Claimed: true,
				Request: domain.InputFormRequest{ID: "request-1", Title: "Details", Fields: []domain.InputFormField{{ID: "environment", Label: "Environment", Type: domain.InputControlSingleChoice, Choices: []domain.InputFormChoice{{ID: "prod", Label: "Production"}}}}},
			}}}
			if err := s.PutSession(ctx, "form", in); err != nil {
				t.Fatal(err)
			}
			got, err := s.GetSession(ctx, "form")
			if err != nil {
				t.Fatal(err)
			}
			if got.Pending == nil || got.Pending.Form == nil || got.Pending.Form.Token != "secret-token" || got.Pending.Form.Request.Fields[0].Choices[0].ID != "prod" || !got.Pending.Form.Claimed || got.Pending.Form.MaxTextBytes != domain.MaxInputFormTextBytes {
				t.Fatalf("pending form did not round trip: %+v", got)
			}
			legacy := &domain.Session{ContextID: "legacy", Pending: &domain.Pending{Kind: domain.PendingInput, TaskID: "old", Nonce: "n"}}
			if err := s.PutSession(ctx, "legacy", legacy); err != nil {
				t.Fatal(err)
			}
			got, err = s.GetSession(ctx, "legacy")
			if err != nil || got.Pending.Form != nil || got.Pending.Nonce != "n" {
				t.Fatalf("legacy session changed during round trip: %+v %v", got, err)
			}
		})
	}
}

func TestMemoryBoundsSessions(t *testing.T) {
	m := memory.NewMemory(time.Hour, 2)
	defer m.Close()
	ctx := context.Background()
	for _, k := range []string{"a", "b", "c"} {
		_ = m.PutSession(ctx, k, &domain.Session{ContextID: k})
		time.Sleep(time.Millisecond)
	}
	if got, _ := m.GetSession(ctx, "a"); got != nil {
		t.Error("oldest session should have been evicted")
	}
	if got, _ := m.GetSession(ctx, "c"); got == nil {
		t.Error("newest session must be kept")
	}
}
