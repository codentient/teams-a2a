package teams

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/codentient/teams-a2a/internal/domain"
)

type formTestConnector struct {
	replies []*Activity
}

func (c *formTestConnector) SendToConversation(context.Context, string, string, *Activity) (string, error) {
	return "", nil
}

func (c *formTestConnector) ReplyToActivity(_ context.Context, _, _, _ string, act *Activity) (string, error) {
	c.replies = append(c.replies, act)
	return "form-activity", nil
}

func (c *formTestConnector) UpdateActivity(context.Context, string, string, string, *Activity) error {
	return nil
}

func testPendingForm() *domain.PendingForm {
	return &domain.PendingForm{
		Token: "opaque-token",
		Request: domain.InputFormRequest{
			ID:    "agent-request",
			Title: "Pick **literally** <now>",
			Fields: []domain.InputFormField{
				{ID: "agent-text", Label: "Name **literal**", Type: domain.InputControlText},
				{ID: "agent-choice", Label: "Decision", Type: domain.InputControlSingleChoice, Choices: []domain.InputFormChoice{
					{ID: "approve-id", Label: "Approve **now**"},
					{ID: "reject-id", Label: "No <thanks>"},
				}},
			},
		},
		TaskID:      "task-secret",
		ContextID:   "context-secret",
		RequesterID: "owner-secret",
	}
}

func TestSinkInputProfile(t *testing.T) {
	disabled := NewSink(context.Background(), SinkOptions{})
	if got := disabled.InputProfile(); got != nil {
		t.Fatalf("disabled input forms returned profile %#v", got)
	}

	sink := NewSink(context.Background(), SinkOptions{InputForms: true})
	profile := sink.InputProfile()
	if profile == nil || !profile.Native || !profile.TextFallback {
		t.Fatalf("default Teams profile = %#v", profile)
	}
	profile.Controls[0] = "changed"
	if got := sink.InputProfile(); got.Controls[0] == "changed" {
		t.Fatal("InputProfile returned a profile sharing its controls with the sink")
	}

	override := domain.NewInputOffer(true, false)
	override.MaxFields = 2
	sink = NewSink(context.Background(), SinkOptions{InputForms: true, InputProfile: override})
	got := sink.InputProfile()
	if got == override || got.MaxFields != 2 {
		t.Fatalf("override profile = %#v", got)
	}
	got.Controls[0] = "changed"
	if override.Controls[0] == "changed" {
		t.Fatal("override profile was not cloned")
	}
}

func TestFormPromptRendersFullLiteralForm(t *testing.T) {
	connector := &formTestConnector{}
	sink := NewSink(context.Background(), SinkOptions{Connector: connector, InputForms: true})
	form := testPendingForm()
	form.MaxTextBytes = 42
	ref, complete, err := sink.FormPrompt(context.Background(), form)
	if err != nil || !complete || ref != "form-activity" {
		t.Fatalf("FormPrompt = ref %q, complete %v, err %v", ref, complete, err)
	}
	if len(connector.replies) != 1 {
		t.Fatalf("sent %d activities, want 1", len(connector.replies))
	}
	activity := connector.replies[0]
	if len(activity.Attachments) != 1 {
		t.Fatalf("attachments = %d, want 1", len(activity.Attachments))
	}
	content, ok := activity.Attachments[0].Content.(map[string]any)
	if !ok {
		t.Fatalf("card content has type %T", activity.Attachments[0].Content)
	}
	body, ok := content["body"].([]any)
	if !ok || len(body) != 5 {
		t.Fatalf("card body = %#v", content["body"])
	}
	if got := body[0].(map[string]any)["text"]; got != `Pick \*\*literally\*\* &lt;now&gt;` {
		t.Errorf("title was not rendered literally: %q", got)
	}
	if got := body[1].(map[string]any)["text"]; got != `Name \*\*literal\*\*` {
		t.Errorf("field label was not rendered literally: %q", got)
	}
	textInput := body[2].(map[string]any)
	if textInput["type"] != "Input.Text" || textInput["id"] != domain.FormFieldKey(0) {
		t.Errorf("text input = %#v", textInput)
	}
	if textInput["maxLength"] != 42 {
		t.Errorf("text input maxLength = %#v, want pending form limit 42", textInput["maxLength"])
	}
	choiceInput := body[4].(map[string]any)
	if choiceInput["type"] != "Input.ChoiceSet" || choiceInput["id"] != domain.FormFieldKey(1) {
		t.Errorf("choice input = %#v", choiceInput)
	}
	choices := choiceInput["choices"].([]any)
	if len(choices) != 2 {
		t.Fatalf("choices = %d, want 2", len(choices))
	}
	for i, raw := range choices {
		choice := raw.(map[string]any)
		if choice["value"] != domain.FormChoiceKey(i) {
			t.Errorf("choice %d value = %#v", i, choice["value"])
		}
	}
	if got := choices[0].(map[string]any)["title"]; got != `Approve \*\*now\*\*` {
		t.Errorf("choice label was not rendered literally: %q", got)
	}

	actions := content["actions"].([]any)
	if len(actions) != 1 {
		t.Fatalf("actions = %d, want 1", len(actions))
	}
	action := actions[0].(map[string]any)
	if action["type"] != "Action.Submit" {
		t.Errorf("action type = %#v", action["type"])
	}
	data := action["data"].(map[string]any)
	if len(data) != 1 {
		t.Errorf("action data has extra keys: %#v", data)
	}
	envelope := data[submitKey].(map[string]any)
	if len(envelope) != 3 || envelope["form"] != domain.InputFormVersion || envelope["token"] != form.Token || envelope["action"] != "answer" {
		t.Errorf("form envelope = %#v", envelope)
	}
	actionJSON, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{
		form.Request.ID, form.Request.Fields[0].ID, form.Request.Fields[1].ID,
		form.Request.Fields[1].Choices[0].ID, form.Request.Fields[1].Choices[1].ID,
		form.TaskID, form.ContextID, form.RequesterID, "https://",
	} {
		if strings.Contains(string(actionJSON), forbidden) {
			t.Errorf("action data contains agent metadata %q: %s", forbidden, actionJSON)
		}
	}
}

func TestFormPromptRejectsOversizedActivity(t *testing.T) {
	connector := &formTestConnector{}
	sink := NewSink(context.Background(), SinkOptions{Connector: connector, InputForms: true})
	form := testPendingForm()
	form.Request.Title = strings.Repeat("x", maxCardBytes)
	ref, complete, err := sink.FormPrompt(context.Background(), form)
	if err == nil || complete || ref != "" {
		t.Fatalf("oversized FormPrompt = ref %q, complete %v, err %v", ref, complete, err)
	}
	if len(connector.replies) != 0 {
		t.Fatalf("oversized form sent %d activities", len(connector.replies))
	}
}

func TestParseFormSubmission(t *testing.T) {
	value := map[string]any{
		submitKey:              map[string]any{"form": domain.InputFormVersion, "token": "token", "action": "answer"},
		domain.FormFieldKey(0): "hello",
		domain.FormFieldKey(1): "1",
	}
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	submission, ok := ParseFormSubmission(&Activity{Value: raw})
	if !ok || submission == nil || submission.Token != "token" {
		t.Fatalf("ParseFormSubmission = %#v, %v", submission, ok)
	}
	if len(submission.Values) != 2 || submission.Values[domain.FormFieldKey(0)] != "hello" || submission.Values[domain.FormFieldKey(1)] != "1" {
		t.Errorf("submission values = %#v", submission.Values)
	}
	if _, exists := submission.Values[submitKey]; exists {
		t.Error("envelope was included as an input value")
	}
}

func TestParseFormSubmissionRejectsHITLAndMalformedEnvelopes(t *testing.T) {
	tests := map[string]map[string]any{
		"HITL answer": {
			submitKey: map[string]any{"nonce": "nonce", "owner": "owner", "action": "answer"},
			"q0":      "choice",
		},
		"HITL approval": {
			submitKey: map[string]any{"nonce": "nonce", "owner": "owner", "action": "approve"},
		},
		"wrong version": {
			submitKey: map[string]any{"form": "v2", "token": "token", "action": "answer"},
		},
		"wrong action": {
			submitKey: map[string]any{"form": domain.InputFormVersion, "token": "token", "action": "approve"},
		},
		"HITL metadata mixed with form": {
			submitKey: map[string]any{"form": domain.InputFormVersion, "token": "token", "action": "answer", "owner": "owner"},
		},
		"non-string input": {
			submitKey: map[string]any{"form": domain.InputFormVersion, "token": "token", "action": "answer"},
			"f0":      1,
		},
	}
	for name, value := range tests {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			if submission, ok := ParseFormSubmission(&Activity{Value: raw}); ok || submission != nil {
				t.Fatalf("ParseFormSubmission = %#v, %v", submission, ok)
			}
		})
	}
	if submission, ok := ParseFormSubmission(nil); ok || submission != nil {
		t.Fatalf("nil activity = %#v, %v", submission, ok)
	}
}
