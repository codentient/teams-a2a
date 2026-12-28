package agent

import (
	"testing"

	"github.com/codentient/teams-a2a/internal/domain"
)

func TestInputFormsDocumentedWireExamples(t *testing.T) {
	offer := domain.NewInputOffer(true, true)
	if offer.Version != "v1" || !offer.Native || !offer.TextFallback || offer.MaxFields != 5 || offer.MaxChoicesPerField != 10 || offer.MaxDefinitionBytes != 8192 || offer.MaxTextBytes != 1000 {
		t.Fatalf("documented offer differs from implementation: %#v", offer)
	}
	rawRequest := map[string]any{
		"id": "environment-request", "title": "Choose an environment",
		"fields": []any{map[string]any{
			"id": "environment", "label": "Environment", "type": "singleChoice",
			"choices": []any{
				map[string]any{"id": "production", "label": "Production"},
				map[string]any{"id": "development", "label": "Development"},
			},
		}},
	}
	request, err := domain.DecodeInputFormRequest(rawRequest, offer)
	if err != nil {
		t.Fatalf("documented request rejected: %v", err)
	}
	message := &domain.Message{
		Role: domain.MessageRoleUser, TaskID: "task-1", ContextID: "context-1",
		InputFormAnswer: &domain.InputFormAnswer{RequestID: request.ID, Values: map[string]string{"environment": "production"}},
	}
	wire, err := messageToA2A(message)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyInputFormsOutbound(wire, message, offer); err != nil {
		t.Fatal(err)
	}
	envelope, ok := wire.Metadata[domain.InputFormsExtensionURI].(map[string]any)
	if !ok {
		t.Fatalf("documented answer envelope missing: %#v", wire.Metadata)
	}
	answer, ok := envelope["answer"].(map[string]any)
	if !ok || answer["requestId"] != "environment-request" {
		t.Fatalf("documented answer differs: %#v", envelope)
	}
	values, _ := answer["values"].(map[string]any)
	if values["environment"] != "production" || wire.TaskID != "task-1" || wire.ContextID != "context-1" {
		t.Fatalf("documented answer changed scope or values: %#v", wire)
	}
}
