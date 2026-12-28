package bridge

import (
	"context"
	"testing"

	"github.com/codentient/teams-a2a/internal/domain"
)

func TestFormContinuationPersistsFollowupHITL(t *testing.T) {
	sink := newFormTestSink(domain.NewInputOffer(true, true))
	ag := &fakeAgent{}
	b, st := formBridge(t, sink, ag, nil)
	user := startForm(t, b, sink, ag, testFormRequest())
	ag.events = func(msg *domain.Message) []domain.Event {
		if msg.InputFormAnswer != nil {
			return approvalPause(domain.HITLTool{ID: "call-1", Name: "delete_resource"})
		}
		if msg.HITL != nil {
			return completedFormEvents()
		}
		return formPauseEvents(testFormRequest(), nil)
	}
	token := pendingForm(t, st).Form.Token
	answer := &domain.FormSubmission{Token: token, Values: map[string]string{
		domain.FormFieldKey(0): "Alice", domain.FormFieldKey(1): domain.FormChoiceKey(0),
	}}
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: user, FormSubmission: answer}, sink); err != nil {
		t.Fatal(err)
	}
	if len(sink.prompts) != 1 {
		t.Fatalf("follow-up HITL prompts = %d, want 1", len(sink.prompts))
	}
	sess, err := st.GetSession(context.Background(), "route:chat")
	if err != nil || sess == nil || sess.Pending == nil {
		t.Fatalf("follow-up session = %+v, %v", sess, err)
	}
	pending := sess.Pending
	if pending.Kind != domain.PendingToolApproval || pending.Nonce == "" {
		t.Fatalf("follow-up HITL was not persisted: %+v", pending)
	}

	hitlAnswer := map[string]any{SubmitKey: map[string]any{
		"nonce": pending.Nonce, "owner": user.ID, "action": "approve",
	}}
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: user, Submission: hitlAnswer}, sink); err != nil {
		t.Fatal(err)
	}
	if len(ag.sent) != 3 || ag.sent[2].HITL == nil || ag.sent[2].HITL.Type != domain.HITLToolApprovalResponse {
		t.Fatalf("follow-up approval did not reach the agent: %+v", ag.sent)
	}
	if kind := pendingFormKind(st); kind != "" {
		t.Fatalf("answered follow-up remained pending: %s", kind)
	}
}
