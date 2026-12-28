package agent

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"github.com/codentient/teams-a2a/internal/domain"
)

func testInputFormOffer() *domain.InputOffer {
	return domain.NewInputOffer(true, true)
}

func testInputFormRequest() *domain.InputFormRequest {
	return &domain.InputFormRequest{
		ID: "request-1", Title: "Details",
		Fields: []domain.InputFormField{
			{ID: "name", Label: "Name", Type: domain.InputControlText},
			{ID: "environment", Label: "Environment", Type: domain.InputControlSingleChoice, Choices: []domain.InputFormChoice{{ID: "prod", Label: "Production"}, {ID: "dev", Label: "Development"}}},
		},
	}
}

func testInputFormMetadata(request any) map[string]any {
	return map[string]any{domain.InputFormsExtensionURI: map[string]any{"request": request}}
}

func TestInputFormsNegotiationPrerequisites(t *testing.T) {
	card := cardWith("http://agent.example/rpc")
	card.Capabilities.Extensions = []a2a.AgentExtension{{URI: domain.InputFormsExtensionURI}}
	advertised := New(Options{InputForms: true}, noCredentials{}, http.DefaultClient)

	if _, ok := advertised.inputFormsOffer(context.Background(), card); ok {
		t.Fatal("a missing chat offer activated input forms")
	}
	invalid := testInputFormOffer()
	invalid.MaxFields = 0
	invalidCtx := domain.ContextWithInputOffer(context.Background(), invalid)
	if _, ok := advertised.inputFormsOffer(invalidCtx, card); ok {
		t.Fatal("an invalid chat offer activated input forms")
	}

	ctx := domain.ContextWithInputOffer(context.Background(), testInputFormOffer())
	offer, ok := advertised.inputFormsOffer(ctx, card)
	if !ok || offer.MaxFields != domain.MaxInputFormFields || offer.MaxChoicesPerField != domain.MaxInputFormChoices || offer.MaxDefinitionBytes != domain.MaxInputFormDefinitionBytes || offer.MaxTextBytes != domain.MaxInputFormTextBytes {
		t.Fatalf("qualified offer was not preserved: %#v, %v", offer, ok)
	}
	if !advertised.neutralCard(card).InputForms {
		t.Fatal("neutral card did not report the advertised input-form capability")
	}

	if _, ok := New(Options{}, noCredentials{}, http.DefaultClient).inputFormsOffer(ctx, card); ok {
		t.Fatal("default-off configuration activated input forms")
	}
	unadvertised := cardWith("http://agent.example/rpc")
	if _, ok := advertised.inputFormsOffer(ctx, unadvertised); ok {
		t.Fatal("an unadvertised Agent Card activated input forms")
	}
	if New(Options{InputForms: true}, noCredentials{}, http.DefaultClient).neutralCard(unadvertised).InputForms {
		t.Fatal("neutral card reported input forms without Agent Card advertisement")
	}
}

func TestInputFormsOutboundWireAndAnswerEncoding(t *testing.T) {
	offer := testInputFormOffer()
	message := &domain.Message{
		Role: domain.MessageRoleUser, TaskID: "task-1", ContextID: "context-1",
		Extensions: []string{domain.InputFormsExtensionURI},
		Metadata:   map[string]any{domain.InputFormsExtensionURI: map[string]any{"stale": true}},
	}
	wire, err := messageToA2A(message)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyInputFormsOutbound(wire, message, offer); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(wire.Extensions, domain.InputFormsExtensionURI) {
		t.Fatal("qualified outbound message omitted the extension URI")
	}
	envelope, ok := wire.Metadata[domain.InputFormsExtensionURI].(map[string]any)
	if !ok {
		t.Fatalf("offer envelope has wrong type: %#v", wire.Metadata)
	}
	offerWire, ok := envelope["offer"].(map[string]any)
	if !ok || offerWire["maxFields"] != float64(domain.MaxInputFormFields) || offerWire["maxChoicesPerField"] != float64(domain.MaxInputFormChoices) || offerWire["maxDefinitionBytes"] != float64(domain.MaxInputFormDefinitionBytes) || offerWire["maxTextBytes"] != float64(domain.MaxInputFormTextBytes) {
		t.Fatalf("offer limits were not encoded: %#v", envelope)
	}

	answerMessage := &domain.Message{
		Role: domain.MessageRoleUser, TaskID: "task-1", ContextID: "context-1",
		InputFormAnswer: &domain.InputFormAnswer{RequestID: "request-1", Values: map[string]string{"name": "Alice", "environment": "prod"}},
	}
	answerWire, err := messageToA2A(answerMessage)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyInputFormsOutbound(answerWire, answerMessage, offer); err != nil {
		t.Fatal(err)
	}
	answerEnvelope := answerWire.Metadata[domain.InputFormsExtensionURI].(map[string]any)
	answer, ok := answerEnvelope["answer"].(map[string]any)
	if !ok || answer["requestId"] != "request-1" {
		t.Fatalf("answer envelope has wrong shape: %#v", answerEnvelope)
	}
	values, ok := answer["values"].(map[string]any)
	if !ok || values["name"] != "Alice" || values["environment"] != "prod" {
		t.Fatalf("answer values did not retain stable IDs: %#v", answer)
	}
	if answerWire.TaskID != "task-1" || answerWire.ContextID != "context-1" {
		t.Fatalf("answer changed task scope: %#v", answerWire)
	}

	inactiveWire, err := messageToA2A(message)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyInputFormsOutbound(inactiveWire, message, nil); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(inactiveWire.Extensions, domain.InputFormsExtensionURI) {
		t.Fatal("inactive outbound message retained the form extension")
	}
	if _, ok := inactiveWire.Metadata[domain.InputFormsExtensionURI]; ok {
		t.Fatal("inactive outbound message retained form metadata")
	}
}

func TestInputFormsAnnotationRules(t *testing.T) {
	offer := testInputFormOffer()
	request := testInputFormRequest()
	statusWire := &a2a.TaskStatusUpdateEvent{
		TaskID: "task-1", ContextID: "context-1",
		Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired, Message: &a2a.Message{
			Role: a2a.MessageRoleAgent, Metadata: testInputFormMetadata(request),
		}},
	}
	converted, err := eventFromA2A(statusWire)
	if err != nil {
		t.Fatal(err)
	}
	annotateInputFormsEvent(converted, offer)
	status := converted.(*domain.TaskStatusUpdateEvent)
	if !status.Status.Message.InputFormNegotiated || !reflect.DeepEqual(status.Status.Message.InputForm, request) || status.Status.Message.InputFormInvalid {
		t.Fatalf("valid status request was not decoded: %#v", status.Status.Message)
	}

	malformedWire := &a2a.TaskStatusUpdateEvent{Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired, Message: &a2a.Message{
		Role: a2a.MessageRoleAgent, Metadata: testInputFormMetadata(map[string]any{"id": "bad id"}),
	}}}
	malformed, _ := eventFromA2A(malformedWire)
	annotateInputFormsEvent(malformed, offer)
	malformedMessage := malformed.(*domain.TaskStatusUpdateEvent).Status.Message
	if !malformedMessage.InputFormNegotiated || !malformedMessage.InputFormInvalid || malformedMessage.InputForm != nil {
		t.Fatalf("malformed request was not marked invalid: %#v", malformedMessage)
	}

	absentWire := &a2a.TaskStatusUpdateEvent{Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired, Message: &a2a.Message{Role: a2a.MessageRoleAgent}}}
	absent, _ := eventFromA2A(absentWire)
	annotateInputFormsEvent(absent, offer)
	absentMessage := absent.(*domain.TaskStatusUpdateEvent).Status.Message
	if !absentMessage.InputFormNegotiated || absentMessage.InputFormInvalid || absentMessage.InputForm != nil {
		t.Fatalf("absent request should remain absent: %#v", absentMessage)
	}

	direct := messageFromA2A(&a2a.Message{Role: a2a.MessageRoleAgent, Metadata: testInputFormMetadata(request)})
	annotateInputFormsEvent(direct, offer)
	if !direct.InputFormNegotiated || direct.InputForm != nil || direct.InputFormInvalid {
		t.Fatalf("direct reply became an actionable form: %#v", direct)
	}

	inactive := messageFromA2A(statusWire.Status.Message)
	annotateInputFormsMessage(inactive, nil, true)
	if inactive.InputFormNegotiated || inactive.InputFormInvalid || inactive.InputForm != nil {
		t.Fatalf("inactive turn trusted form metadata: %#v", inactive)
	}

	completed := messageFromA2A(&a2a.Message{Role: a2a.MessageRoleAgent, Metadata: testInputFormMetadata(request)})
	annotateInputFormsMessage(completed, offer, false)
	if completed.InputForm != nil || completed.InputFormInvalid {
		t.Fatalf("completed status decoded a form: %#v", completed)
	}
}

func TestInputFormsTaskRecoveryAndHITLPrecedence(t *testing.T) {
	offer := testInputFormOffer()
	request := testInputFormRequest()
	statusMessage := &a2a.Message{Role: a2a.MessageRoleAgent, Metadata: testInputFormMetadata(request)}
	task := taskFromA2A(&a2a.Task{
		ID: "task-1", ContextID: "context-1",
		History: []*a2a.Message{{Role: a2a.MessageRoleUser}},
		Status:  a2a.TaskStatus{State: a2a.TaskStateInputRequired, Message: statusMessage},
	})
	annotateInputFormsTask(task, offer)
	if !task.Status.Message.InputFormNegotiated || !reflect.DeepEqual(task.Status.Message.InputForm, request) {
		t.Fatalf("GetTask-style status was not annotated: %#v", task.Status.Message)
	}
	if !task.History[0].InputFormNegotiated || task.History[0].InputForm != nil {
		t.Fatalf("history was not annotated safely: %#v", task.History[0])
	}

	hitlMessage := &a2a.Message{
		Role: a2a.MessageRoleAgent, Extensions: []string{HITLExtensionURI},
		Metadata: map[string]any{
			HITLExtensionURI:              map[string]any{"type": domain.HITLAskUserRequest, "id": "hitl-1", "questions": []any{map[string]any{"question": "Continue?", "choices": []any{"yes"}}}},
			domain.InputFormsExtensionURI: map[string]any{"request": request},
		},
	}
	converted := messageFromA2A(hitlMessage)
	annotateInputFormsMessage(converted, offer, true)
	if converted.HITL == nil || converted.InputForm != nil || converted.InputFormInvalid {
		t.Fatalf("HITL did not retain precedence: %#v", converted)
	}

	native := messageFromA2A(&a2a.Message{Role: a2a.MessageRoleAgent, Parts: a2a.ContentParts{a2a.NewDataPart(map[string]any{"type": "AdaptiveCard"})}})
	annotateInputFormsEvent(native, offer)
	nativeCard, ok := native.Parts[0].Data().(map[string]any)
	if !ok || nativeCard["type"] != "AdaptiveCard" || !native.InputFormNegotiated {
		t.Fatalf("native card behavior changed: %#v", native)
	}
}
