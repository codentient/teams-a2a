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

type fakeAgent struct {
	mu          sync.Mutex
	sent        []*domain.Message
	canceled    []string
	cancelUsers []identity.User
	events      func(msg *domain.Message) []domain.Event
}

func (f *fakeAgent) GetTask(context.Context, identity.User, string) (*domain.Task, error) {
	return nil, fmt.Errorf("not implemented")
}
func (f *fakeAgent) Cancel(_ context.Context, user identity.User, id string) error {
	f.mu.Lock()
	f.canceled = append(f.canceled, id)
	f.cancelUsers = append(f.cancelUsers, user)
	f.mu.Unlock()
	return nil
}
func (f *fakeAgent) Stream(_ context.Context, _ identity.User, m *domain.Message) iter.Seq2[domain.Event, error] {
	f.mu.Lock()
	f.sent = append(f.sent, m)
	f.mu.Unlock()
	return func(yield func(domain.Event, error) bool) {
		for _, e := range f.events(m) {
			if !yield(e, nil) {
				return
			}
		}
	}
}

type fakeSink struct {
	mu       sync.Mutex
	complete bool
	failSend bool
	prompts  []domain.Prompt
	finals   []domain.Reply
	notices  []string
	retired  []string
}

func (s *fakeSink) Progress(string) {}
func (s *fakeSink) Partial(string)  {}
func (s *fakeSink) Final(_ context.Context, r domain.Reply) error {
	s.mu.Lock()
	s.finals = append(s.finals, r)
	s.mu.Unlock()
	return nil
}
func (s *fakeSink) Notice(_ context.Context, t string) error {
	s.mu.Lock()
	s.notices = append(s.notices, t)
	s.mu.Unlock()
	return nil
}
func (s *fakeSink) Prompt(_ context.Context, p domain.Prompt) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prompts = append(s.prompts, p)
	if s.failSend {
		return "", s.complete, fmt.Errorf("send failed")
	}
	return "card-1", s.complete, nil
}
func (s *fakeSink) Retire(_ context.Context, _ string, summary string) error {
	s.mu.Lock()
	s.retired = append(s.retired, summary)
	s.mu.Unlock()
	return nil
}
func (s *fakeSink) lastNotice() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.notices) == 0 {
		return ""
	}
	return s.notices[len(s.notices)-1]
}

func approvalPause(tools ...domain.HITLTool) []domain.Event {
	status := domain.NewMessage(domain.MessageRoleAgent, domain.NewTextPart("approval needed"))
	status.HITL = &domain.HITL{Type: domain.HITLToolApprovalRequest, Tools: tools}
	return []domain.Event{&domain.TaskStatusUpdateEvent{TaskID: "t1", ContextID: "c1",
		Status: domain.TaskStatus{State: domain.TaskStateInputRequired, Message: status}}}
}

// pausedBridge runs one turn that ends in a tool approval request and returns the pieces.
func pausedBridge(t *testing.T, sink *fakeSink, opts ...func(*Options)) (*Bridge, *fakeAgent, identity.User) {
	t.Helper()
	ag := &fakeAgent{}
	first := true
	ag.events = func(*domain.Message) []domain.Event {
		if first {
			first = false
			return approvalPause(domain.HITLTool{ID: "call-1", Name: "delete_namespace", Args: map[string]any{"name": "prod"}})
		}
		return []domain.Event{domain.NewMessage(domain.MessageRoleAgent, domain.NewTextPart("done"))}
	}
	st := memory.NewMemory(time.Hour, 100)
	o := Options{Sessions: st, Locks: st, Agent: ag, TurnTimeout: time.Minute, ApprovalPolicy: "requester"}
	for _, f := range opts {
		f(&o)
	}
	b := New(o)
	alice := identity.User{ID: "alice", Name: "Alice"}
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "s", User: alice, Text: "clean up"}, sink); err != nil {
		t.Fatal(err)
	}
	if len(sink.prompts) != 1 {
		t.Fatalf("expected one prompt, got %d", len(sink.prompts))
	}
	return b, ag, alice
}

func submission(nonce, action string) map[string]any {
	return map[string]any{SubmitKey: map[string]any{"nonce": nonce, "owner": "alice", "action": action}}
}

func hitlResponse(t *testing.T, m *domain.Message) string {
	t.Helper()
	if m.HITL == nil {
		return ""
	}
	var out strings.Builder
	for _, approval := range m.HITL.Approvals {
		fmt.Fprintf(&out, "approved:%t ", approval.Approved)
		out.WriteString(approval.RejectionReason)
	}
	return out.String()
}

func TestApprovalAllowedWhenRequestShownInFull(t *testing.T) {
	sink := &fakeSink{complete: true}
	b, ag, alice := pausedBridge(t, sink)
	_ = b.Handle(context.Background(), domain.Turn{SessionKey: "s", User: alice, Submission: submission(sink.prompts[0].Nonce, "approve")}, sink)
	if len(ag.sent) != 2 || !strings.Contains(hitlResponse(t, ag.sent[1]), "approved:true") {
		t.Fatalf("expected the approval to reach the agent, sent=%d", len(ag.sent))
	}
	if ag.sent[1].HITL.Type != domain.HITLToolApprovalResponse {
		t.Fatalf("expected a decoded approval response, got %+v", ag.sent[1].HITL)
	}
}

func TestIncompleteRequestCannotBeApproved(t *testing.T) {
	for _, tc := range []struct {
		name string
		sink *fakeSink
	}{
		{"card too large", &fakeSink{complete: false}},
		{"card failed to send", &fakeSink{complete: true, failSend: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, ag, alice := pausedBridge(t, tc.sink)
			nonce := tc.sink.prompts[0].Nonce

			_ = b.Handle(context.Background(), domain.Turn{SessionKey: "s", User: alice, Text: "approve"}, tc.sink)
			_ = b.Handle(context.Background(), domain.Turn{SessionKey: "s", User: alice, Submission: submission(nonce, "approve")}, tc.sink)
			if len(ag.sent) != 1 {
				t.Fatalf("approval of an incomplete request reached the agent")
			}
			if !strings.Contains(tc.sink.lastNotice(), "can't be approved") {
				t.Fatalf("unexpected notice %q", tc.sink.lastNotice())
			}

			_ = b.Handle(context.Background(), domain.Turn{SessionKey: "s", User: alice, Submission: submission(nonce, "reject")}, tc.sink)
			if len(ag.sent) != 2 || !strings.Contains(hitlResponse(t, ag.sent[1]), "approved:false") {
				t.Fatalf("expected the rejection to reach the agent")
			}
		})
	}
}

func TestNestedPauseUsesSubagentTools(t *testing.T) {
	sink := &fakeSink{complete: true}
	ag := &fakeAgent{}
	ag.events = func(*domain.Message) []domain.Event {
		status := domain.NewMessage(domain.MessageRoleAgent, domain.NewTextPart("approve child"))
		status.HITL = &domain.HITL{
			Type:   domain.HITLToolApprovalRequest,
			Tools:  []domain.HITLTool{{ID: "outer", Name: "outer"}},
			Nested: &domain.HITLNested{SubagentName: "child", Tools: []domain.HITLTool{{ID: "inner", Name: "rm"}}},
		}
		return []domain.Event{&domain.TaskStatusUpdateEvent{TaskID: "t1", ContextID: "c1",
			Status: domain.TaskStatus{State: domain.TaskStateInputRequired, Message: status}}}
	}
	st := memory.NewMemory(time.Hour, 100)
	b := New(Options{Sessions: st, Locks: st, Agent: ag, TurnTimeout: time.Minute, ApprovalPolicy: "requester"})
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "s", User: identity.User{ID: "alice"}, Text: "go"}, sink); err != nil {
		t.Fatal(err)
	}
	if len(sink.prompts) != 1 || len(sink.prompts[0].Tools) != 1 || sink.prompts[0].Tools[0].Name != "rm" {
		t.Fatalf("nested pause must offer the subagent tools, got %+v", sink.prompts)
	}
}
