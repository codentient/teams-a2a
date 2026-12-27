package gateway_test

import (
	"testing"

	"github.com/codentient/teams-a2a/internal/domain"
)

func TestInputFormInvokeFlow(t *testing.T) {
	e := newEnv(t, opts{mutate: enableInputForms})
	e.send(e.activity("form request"))
	card := waitFormCard(e)
	submission := formSubmissionValue(card, map[string]any{domain.FormFieldKey(0): "Alice", domain.FormFieldKey(1): domain.FormChoiceKey(1)})
	if submission == nil {
		t.Fatal("form card has no gateway submit action")
	}
	activity := e.activity("", value(submission))
	activity["type"] = "invoke"
	activity["name"] = "adaptiveCard/action"
	e.send(activity)
	e.waitFinal("Form answered")
}

func TestInputFormRejectsAnotherUsersSubmission(t *testing.T) {
	e := newEnv(t, opts{mutate: enableInputForms})
	e.send(e.activity("form request", groupChat))
	card := waitFormCard(e)
	submission := formSubmissionValue(card, map[string]any{domain.FormFieldKey(0): "Alice", domain.FormFieldKey(1): domain.FormChoiceKey(0)})
	if submission == nil {
		t.Fatal("form card has no gateway submit action")
	}

	e.send(e.activity("", value(submission), groupChat, from(bob, "Bob")))
	e.waitFinal("no longer active")
	if got := len(e.agent.Messages()); got != 1 {
		t.Fatalf("another user's submission reached the agent; messages = %d", got)
	}

	e.send(e.activity("", value(submission), groupChat))
	e.waitFinal("Form answered")
}
