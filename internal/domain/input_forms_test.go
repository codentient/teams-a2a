package domain

import (
	"context"
	"strings"
	"testing"
)

func validTestForm() *InputFormRequest {
	return &InputFormRequest{ID: "request-1", Title: "Details", Fields: []InputFormField{
		{ID: "name", Label: "Name", Type: InputControlText},
		{ID: "environment", Label: "Environment", Type: InputControlSingleChoice, Choices: []InputFormChoice{{ID: "prod", Label: "Production"}, {ID: "dev", Label: "Development"}}},
	}}
}

func TestDecodeInputFormRequestValidation(t *testing.T) {
	offer := NewInputOffer(true, true)
	if offer == nil {
		t.Fatal("expected offer")
	}
	raw := map[string]any{
		"id": "request-1", "title": "Details",
		"fields": []any{map[string]any{"id": "name", "label": "Name", "type": "text"}},
	}
	if _, err := DecodeInputFormRequest(raw, offer); err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}
	bad := map[string]any{
		"id": "request-1", "title": "Details",
		"fields": []any{
			map[string]any{"id": "same", "label": "One", "type": "text"},
			map[string]any{"id": "same", "label": "Two", "type": "text"},
		},
	}
	if _, err := DecodeInputFormRequest(bad, offer); err == nil {
		t.Fatal("duplicate field IDs were accepted")
	}
	unknown := map[string]any{"id": "request-1", "title": "Details", "fields": []any{}, "callback": "https://example.com"}
	if _, err := DecodeInputFormRequest(unknown, offer); err == nil {
		t.Fatal("unknown callback property was accepted")
	}
	for _, invalid := range []any{
		map[string]any{"id": "bad id", "title": "Details", "fields": []any{map[string]any{"id": "name", "label": "Name", "type": "text"}}},
		map[string]any{"id": "request-1", "title": "Details", "fields": []any{map[string]any{"id": "name", "label": "Name", "type": "multiChoice"}}},
		map[string]any{"id": "request-1", "title": "Details", "fields": []any{map[string]any{"id": "name", "label": "Name", "type": "text", "extra": true}}},
	} {
		if _, err := DecodeInputFormRequest(invalid, offer); err == nil {
			t.Fatalf("invalid request accepted: %#v", invalid)
		}
	}
	tooLarge := validTestForm()
	tooLarge.Title = strings.Repeat("x", MaxInputFormDefinitionBytes)
	if _, err := DecodeInputFormRequest(tooLarge, offer); err == nil {
		t.Fatal("oversized request was accepted")
	}
	limited := NewInputOffer(false, true)
	if _, err := DecodeInputFormRequest(validTestForm(), limited); err == nil {
		t.Fatal("multi-field request passed a text-only profile")
	}
}

func TestFormSubmissionAnswerMapsGatewayKeys(t *testing.T) {
	req := validTestForm()
	submission := &FormSubmission{Values: map[string]string{FormFieldKey(0): "  Alice  ", FormFieldKey(1): FormChoiceKey(1)}}
	answer, err := submission.FormSubmissionAnswer(req, MaxInputFormTextBytes)
	if err != nil {
		t.Fatal(err)
	}
	if answer.RequestID != req.ID || answer.Values["name"] != "Alice" || answer.Values["environment"] != "dev" {
		t.Fatalf("unexpected answer: %#v", answer)
	}
	for _, values := range []map[string]string{
		{FormFieldKey(0): "Alice", FormFieldKey(1): "99"},
		{FormFieldKey(0): "Alice"},
		{FormFieldKey(0): "Alice", FormFieldKey(1): "0", "extra": "x"},
	} {
		if _, err := (&FormSubmission{Values: values}).FormSubmissionAnswer(req, MaxInputFormTextBytes); err == nil {
			t.Fatalf("invalid submission accepted: %#v", values)
		}
	}
}

func TestInputOfferContextIsCopied(t *testing.T) {
	offer := NewInputOffer(true, true)
	ctx := ContextWithInputOffer(context.Background(), offer)
	got, ok := InputOfferFromContext(ctx)
	if !ok || got == offer {
		t.Fatal("context did not return an independent offer")
	}
	got.MaxFields = 1
	again, _ := InputOfferFromContext(ctx)
	if again.MaxFields != MaxInputFormFields {
		t.Fatal("caller mutated the context offer")
	}
}
