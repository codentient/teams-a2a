package bridge

import (
	"context"
	"testing"
	"time"

	"github.com/codentient/teams-a2a/internal/domain"
	"github.com/codentient/teams-a2a/internal/identity"
)

func TestFormApproveChoiceIsNotToolApproval(t *testing.T) {
	sink := newFormTestSink(domain.NewInputOffer(true, true))
	ag := &fakeAgent{}
	b, st := formBridge(t, sink, ag, nil)
	req := &domain.InputFormRequest{ID: "approval-choice", Title: "Choose", Fields: []domain.InputFormField{{
		ID: "decision", Label: "Decision", Type: domain.InputControlSingleChoice,
		Choices: []domain.InputFormChoice{{ID: "approve", Label: "Approve"}},
	}}}
	user := startForm(t, b, sink, ag, req)
	token := pendingForm(t, st).Form.Token
	answer := &domain.FormSubmission{Token: token, Values: map[string]string{domain.FormFieldKey(0): domain.FormChoiceKey(0)}}
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: user, FormSubmission: answer}, sink); err != nil {
		t.Fatal(err)
	}
	if len(ag.sent) != 2 {
		t.Fatalf("agent messages = %d, want initial request and form answer", len(ag.sent))
	}
	continuation := ag.sent[1]
	if continuation.InputFormAnswer == nil || continuation.InputFormAnswer.Values["decision"] != "approve" || continuation.HITL != nil {
		t.Fatalf("generic Approve choice became a tool approval: %+v", continuation)
	}
}

func TestFormSubmissionDuringPromptPublicationIsRetriable(t *testing.T) {
	sink := newFormTestSink(domain.NewInputOffer(true, true))
	ag := &fakeAgent{}
	b, st := formBridge(t, sink, ag, nil)
	req := testFormRequest()
	ag.events = func(msg *domain.Message) []domain.Event {
		if msg.InputFormAnswer != nil {
			return completedFormEvents()
		}
		return formPauseEvents(req, nil)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	sink.onForm = func() {
		close(started)
		<-release
	}
	user := identity.User{ID: "alice", Name: "Alice"}
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: user, Text: "go"}, sink)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("form publication did not start")
	}
	token := pendingForm(t, st).Form.Token
	answer := &domain.FormSubmission{Token: token, Values: map[string]string{
		domain.FormFieldKey(0): "Alice", domain.FormFieldKey(1): domain.FormChoiceKey(0),
	}}
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: user, FormSubmission: answer}, sink)
	}()
	select {
	case err := <-secondDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("racing submission was not explicitly retriable")
	}
	if len(ag.sent) != 1 {
		t.Fatal("racing submission reached the agent before the first turn finished")
	}
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: user, FormSubmission: answer}, sink); err != nil {
		t.Fatal(err)
	}
	if len(ag.sent) != 2 || ag.sent[1].InputFormAnswer == nil {
		t.Fatalf("retry did not continue the form: %+v", ag.sent)
	}
}
