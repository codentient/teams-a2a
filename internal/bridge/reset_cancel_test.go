package bridge

import (
	"context"
	"fmt"
	"iter"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/codentient/teams-a2a/internal/domain"
	"github.com/codentient/teams-a2a/internal/identity"
	"github.com/codentient/teams-a2a/internal/store/memory"
)

// Security review M3: with approvalPolicy requester, only the person who started a request may
// cancel it or discard it with /new.

var mallory = identity.User{ID: "mallory", Name: "Mallory"}

func TestOthersCannotDiscardSomeoneElsesPendingRequest(t *testing.T) {
	sink := &fakeSink{complete: true}
	b, _, alice := pausedBridge(t, sink)
	_ = b.Handle(context.Background(), domain.Turn{SessionKey: "s", User: mallory, Text: "/new"}, sink)
	if !strings.Contains(sink.lastNotice(), "Only Alice") {
		t.Fatalf("mallory should be told only Alice can do this: %q", sink.lastNotice())
	}
	sess, _ := b.o.Sessions.GetSession(context.Background(), "s")
	if sess == nil || sess.Pending == nil {
		t.Fatal("mallory's /new discarded Alice's pending request")
	}
	if len(sink.retired) != 0 {
		t.Fatal("Alice's card must not be retired")
	}
	_ = b.Handle(context.Background(), domain.Turn{SessionKey: "s", User: alice, Text: "/new"}, sink)
	if sess, _ := b.o.Sessions.GetSession(context.Background(), "s"); sess != nil {
		t.Fatal("Alice's own /new must start a new conversation")
	}
}

func TestOthersCannotCancelSomeoneElsesRunningTask(t *testing.T) {
	ag := &fakeAgent{}
	st := memory.NewMemory(time.Hour, 100)
	b := New(Options{Sessions: st, Locks: st, Agent: ag, TurnTimeout: time.Minute, ApprovalPolicy: "requester"})
	sink := &fakeSink{}
	_ = st.PutSession(context.Background(), "s", &domain.Session{RunningTaskID: "alice-task", RunningBy: "alice", RunningByName: "Alice"})
	_ = b.Handle(context.Background(), domain.Turn{SessionKey: "s", User: mallory, Text: "/cancel"}, sink)
	if len(ag.canceled) != 0 {
		t.Fatalf("mallory cancelled Alice's task: %v", ag.canceled)
	}
	if !strings.Contains(sink.lastNotice(), "Only Alice") {
		t.Errorf("unexpected notice %q", sink.lastNotice())
	}
	alice := identity.User{ID: "alice", Name: "Alice"}
	_ = b.Handle(context.Background(), domain.Turn{SessionKey: "s", User: alice, Text: "/cancel"}, sink)
	if len(ag.canceled) != 1 || ag.canceled[0] != "alice-task" {
		t.Fatalf("Alice must be able to cancel her own task: %v", ag.canceled)
	}
	if len(ag.cancelUsers) != 1 || ag.cancelUsers[0].ID != alice.ID || ag.cancelUsers[0].Name != alice.Name {
		t.Fatalf("cancel must receive the turn user explicitly: %+v", ag.cancelUsers)
	}
}

func TestAnyonePolicyLetsMembersResetAndCancel(t *testing.T) {
	sink := &fakeSink{complete: true}
	b, _, _ := pausedBridge(t, sink, func(o *Options) { o.ApprovalPolicy = "anyone" })
	_ = b.Handle(context.Background(), domain.Turn{SessionKey: "s", User: mallory, Text: "/new"}, sink)
	if sess, _ := b.o.Sessions.GetSession(context.Background(), "s"); sess != nil {
		t.Fatal("with approvalPolicy anyone, any member may start a new conversation")
	}
	ag := &fakeAgent{}
	st := memory.NewMemory(time.Hour, 100)
	b2 := New(Options{Sessions: st, Locks: st, Agent: ag, TurnTimeout: time.Minute, ApprovalPolicy: "anyone"})
	_ = st.PutSession(context.Background(), "s", &domain.Session{RunningTaskID: "alice-task", RunningBy: "alice"})
	_ = b2.Handle(context.Background(), domain.Turn{SessionKey: "s", User: mallory, Text: "/cancel"}, sink)
	if len(ag.canceled) != 1 {
		t.Fatal("with approvalPolicy anyone, any member may cancel")
	}
}

func TestStalePendingRequestCanBeDiscardedByOthers(t *testing.T) {
	clk := &clock{now: time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)}
	sink := &fakeSink{complete: true}
	b, _, _ := pausedBridge(t, sink, func(o *Options) { o.ApprovalTTL = 30 * time.Minute; o.Now = clk.Now })
	clk.add(31 * time.Minute)
	_ = b.Handle(context.Background(), domain.Turn{SessionKey: "s", User: mallory, Text: "/new"}, sink)
	if sess, _ := b.o.Sessions.GetSession(context.Background(), "s"); sess != nil {
		t.Fatal("a request older than approvalTTL must not lock the chat for others")
	}
}

// observingAgent reads the stored session after its first event has been applied.
type observingAgent struct {
	fakeAgent
	st   *memory.Memory
	seen *domain.Session
}

func (a *observingAgent) Stream(ctx context.Context, _ identity.User, m *domain.Message) iter.Seq2[domain.Event, error] {
	return func(yield func(domain.Event, error) bool) {
		if !yield(&domain.TaskStatusUpdateEvent{TaskID: "t1", ContextID: "c1", Status: domain.TaskStatus{State: domain.TaskStateWorking}}, nil) {
			return
		}
		a.seen, _ = a.st.GetSession(ctx, "s")
		yield(domain.NewMessage(domain.MessageRoleAgent, domain.NewTextPart("done")), nil)
	}
}

func TestRunningTaskRecordsWhoStartedIt(t *testing.T) {
	st := memory.NewMemory(time.Hour, 100)
	ag := &observingAgent{st: st}
	b := New(Options{Sessions: st, Locks: st, Agent: ag, TurnTimeout: time.Minute, ApprovalPolicy: "requester"})
	alice := identity.User{ID: "alice", Name: "Alice"}
	_ = b.Handle(context.Background(), domain.Turn{SessionKey: "s", User: alice, Text: "restart web"}, &fakeSink{})
	if ag.seen == nil || ag.seen.RunningTaskID != "t1" || ag.seen.RunningBy != "alice" || ag.seen.RunningByName != "Alice" {
		t.Fatalf("running task must record who started it: %+v", ag.seen)
	}
	if after, _ := st.GetSession(context.Background(), "s"); after.RunningTaskID != "" || after.RunningBy != "" {
		t.Fatalf("finished task must clear the running fields: %+v", after)
	}
}

type recordingStore struct {
	*memory.Memory
	mu     sync.Mutex
	events []string
	held   bool
}

func (s *recordingStore) record(event string) {
	s.mu.Lock()
	s.events = append(s.events, event)
	s.mu.Unlock()
}

func (s *recordingStore) Acquire(ctx context.Context, key, owner string, ttl time.Duration) (bool, error) {
	s.record("acquire")
	ok, err := s.Memory.Acquire(ctx, key, owner, ttl)
	s.mu.Lock()
	s.held = ok
	s.mu.Unlock()
	return ok, err
}

func (s *recordingStore) Release(ctx context.Context, key, owner string) error {
	s.record("release")
	err := s.Memory.Release(ctx, key, owner)
	s.mu.Lock()
	s.held = false
	s.mu.Unlock()
	return err
}

func (s *recordingStore) GetSession(ctx context.Context, key string) (*domain.Session, error) {
	s.record("get")
	return s.Memory.GetSession(ctx, key)
}

type cancelCheckingAgent struct {
	fakeAgent
	store *recordingStore
}

func (a *cancelCheckingAgent) Cancel(ctx context.Context, user identity.User, id string) error {
	a.store.mu.Lock()
	held := a.store.held
	a.store.mu.Unlock()
	if !held {
		return fmt.Errorf("cancel called without turn lock")
	}
	a.store.record("cancel")
	return a.fakeAgent.Cancel(ctx, user, id)
}

func TestCancelLocksBeforeReadingAndHoldsThroughAgentCancel(t *testing.T) {
	base := memory.NewMemory(time.Hour, 100)
	if err := base.PutSession(context.Background(), "s", &domain.Session{RunningTaskID: "t1", RunningBy: "alice"}); err != nil {
		t.Fatal(err)
	}
	st := &recordingStore{Memory: base}
	ag := &cancelCheckingAgent{store: st}
	b := New(Options{Sessions: st, Locks: st, Agent: ag, TurnTimeout: time.Minute, ApprovalPolicy: "requester"})
	sink := &fakeSink{}
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "s", User: identity.User{ID: "alice"}, Text: "/cancel"}, sink); err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	got := append([]string(nil), st.events...)
	st.mu.Unlock()
	want := []string{"acquire", "get", "cancel", "release"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("cancel operation order = %v, want %v", got, want)
	}
}
