package bridge

import (
	"context"
	"errors"
	"iter"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/codentient/teams-a2a/internal/domain"
	"github.com/codentient/teams-a2a/internal/identity"
	"github.com/codentient/teams-a2a/internal/store"
	"github.com/codentient/teams-a2a/internal/store/memory"
)

type runningNotificationRepository struct {
	*memory.Memory
	running chan struct{}
	once    sync.Once
}

func (r *runningNotificationRepository) PutSession(ctx context.Context, key string, sess *domain.Session) error {
	if err := r.Memory.PutSession(ctx, key, sess); err != nil {
		return err
	}
	if sess.RunningTaskID != "" {
		r.once.Do(func() { close(r.running) })
	}
	return nil
}

type activeAgent struct {
	fakeAgent
	cancelCh   chan struct{}
	cancelOnce sync.Once
}

func (a *activeAgent) Stream(ctx context.Context, _ identity.User, _ *domain.Message) iter.Seq2[domain.Event, error] {
	return func(yield func(domain.Event, error) bool) {
		if !yield(&domain.TaskStatusUpdateEvent{TaskID: "t1", ContextID: "c1",
			Status: domain.TaskStatus{State: domain.TaskStateWorking}}, nil) {
			return
		}
		select {
		case <-a.cancelCh:
			yield(&domain.TaskStatusUpdateEvent{TaskID: "t1", ContextID: "c1",
				Status: domain.TaskStatus{State: domain.TaskStateCanceled}}, nil)
		case <-ctx.Done():
		}
	}
}

func (a *activeAgent) Cancel(ctx context.Context, user identity.User, id string) error {
	a.cancelOnce.Do(func() { close(a.cancelCh) })
	return a.fakeAgent.Cancel(ctx, user, id)
}

func TestCancelDuringActiveTurn(t *testing.T) {
	base := memory.NewMemory(time.Hour, 10)
	repo := &runningNotificationRepository{Memory: base, running: make(chan struct{})}
	ag := &activeAgent{cancelCh: make(chan struct{})}
	defer ag.cancelOnce.Do(func() { close(ag.cancelCh) })
	b := New(Options{Sessions: repo, Locks: base, Agent: ag, TurnTimeout: time.Minute, ApprovalPolicy: "requester"})
	sink := &fakeSink{}
	turnDone := make(chan error, 1)
	go func() {
		turnDone <- b.Handle(context.Background(), domain.Turn{SessionKey: "s", User: identity.User{ID: "alice", Name: "Alice"}, Text: "go"}, sink)
	}()
	select {
	case <-repo.running:
	case <-time.After(2 * time.Second):
		t.Fatal("the agent turn did not persist its running task")
	}

	cancelDone := make(chan error, 1)
	go func() {
		cancelDone <- b.Handle(context.Background(), domain.Turn{SessionKey: "s", User: identity.User{ID: "alice", Name: "Alice"}, Text: "/cancel"}, sink)
	}()
	select {
	case err := <-cancelDone:
		if err != nil {
			t.Fatalf("cancel during active turn: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancel was blocked by the active turn")
	}
	if len(ag.canceled) != 1 || ag.canceled[0] != "t1" {
		t.Fatalf("active task was not canceled: %v", ag.canceled)
	}
	select {
	case err := <-turnDone:
		if err != nil {
			t.Fatalf("active turn after cancellation: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("active turn did not finish after cancellation")
	}
	for _, notice := range sink.notices {
		if strings.Contains(notice, "still working") {
			t.Fatalf("cancel was rejected because the execution lock was held: %q", notice)
		}
	}
}

type conflictRepository struct {
	*memory.Memory
	mu     sync.Mutex
	puts   int
	failAt int
}

func (r *conflictRepository) PutSession(ctx context.Context, key string, sess *domain.Session) error {
	r.mu.Lock()
	r.puts++
	fail := r.puts == r.failAt
	r.mu.Unlock()
	if fail {
		return store.ErrSessionConflict
	}
	return r.Memory.PutSession(ctx, key, sess)
}

func conflictEvents() []domain.Event {
	return []domain.Event{
		&domain.TaskStatusUpdateEvent{TaskID: "t1", ContextID: "c1", Status: domain.TaskStatus{State: domain.TaskStateWorking}},
		domain.NewMessage(domain.MessageRoleAgent, domain.NewTextPart("done")),
	}
}

func TestRunningSessionConflictIsReturnedAndCancelsAgent(t *testing.T) {
	base := memory.NewMemory(time.Hour, 10)
	repo := &conflictRepository{Memory: base, failAt: 1}
	ag := &fakeAgent{events: func(*domain.Message) []domain.Event { return conflictEvents() }}
	b := New(Options{Sessions: repo, Locks: base, Agent: ag, TurnTimeout: time.Minute})
	err := b.Handle(context.Background(), domain.Turn{SessionKey: "s", User: identity.User{ID: "alice"}, Text: "go"}, &fakeSink{})
	if !errors.Is(err, store.ErrSessionConflict) {
		t.Fatalf("running write conflict = %v, want ErrSessionConflict", err)
	}
	if len(ag.canceled) != 1 || ag.canceled[0] != "t1" {
		t.Fatalf("a conflicting running write must stop the agent task, canceled=%v", ag.canceled)
	}
}

func TestFinalSessionConflictDoesNotOverwriteNewerState(t *testing.T) {
	base := memory.NewMemory(time.Hour, 10)
	repo := &conflictRepository{Memory: base, failAt: 2}
	ag := &fakeAgent{events: func(*domain.Message) []domain.Event { return conflictEvents() }}
	b := New(Options{Sessions: repo, Locks: base, Agent: ag, TurnTimeout: time.Minute})
	err := b.Handle(context.Background(), domain.Turn{SessionKey: "s", User: identity.User{ID: "alice"}, Text: "go"}, &fakeSink{})
	if !errors.Is(err, store.ErrSessionConflict) {
		t.Fatalf("final write conflict = %v, want ErrSessionConflict", err)
	}
	sess, getErr := base.GetSession(context.Background(), "s")
	if getErr != nil {
		t.Fatal(getErr)
	}
	if sess == nil || sess.RunningTaskID != "t1" {
		t.Fatalf("conflicting final write overwrote the newer running state: %+v", sess)
	}
}
