package agent

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"github.com/codentient/teams-a2a/internal/domain"
)

func TestMessageConversionRoundTripPreservesParts(t *testing.T) {
	original := &domain.Message{
		ID:             "message-1",
		ContextID:      "context-1",
		Extensions:     []string{"example-extension"},
		Metadata:       map[string]any{"message-key": "message-value"},
		ReferenceTasks: []domain.TaskID{"referenced-task"},
		Role:           domain.MessageRoleUser,
		TaskID:         "task-1",
		Parts: domain.ContentParts{
			{Content: domain.Text("hello"), Filename: "hello.txt", MediaType: "text/plain", Metadata: map[string]any{"part": "text"}},
			{Content: domain.Raw([]byte{0, 1, 2}), MediaType: "application/octet-stream"},
			{Content: domain.URL("https://example.com/file"), MediaType: "text/plain"},
			{Content: domain.Data{Value: map[string]any{"key": "value"}}},
		},
	}

	wire, err := messageToA2A(original)
	if err != nil {
		t.Fatal(err)
	}
	if wire.Role != a2a.MessageRoleUser || wire.TaskID != "task-1" || wire.ContextID != "context-1" {
		t.Fatalf("message identity changed: %+v", wire)
	}
	if !slices.Contains(wire.Extensions, "example-extension") || len(wire.ReferenceTasks) != 1 {
		t.Fatalf("extensions or references changed: %+v", wire)
	}
	if _, ok := wire.Parts[0].Content.(a2a.Text); !ok {
		t.Fatalf("text part became %T", wire.Parts[0].Content)
	}
	if _, ok := wire.Parts[1].Content.(a2a.Raw); !ok {
		t.Fatalf("raw part became %T", wire.Parts[1].Content)
	}
	if _, ok := wire.Parts[2].Content.(a2a.URL); !ok {
		t.Fatalf("URL part became %T", wire.Parts[2].Content)
	}
	if _, ok := wire.Parts[3].Content.(a2a.Data); !ok {
		t.Fatalf("data part became %T", wire.Parts[3].Content)
	}

	decoded := messageFromA2A(wire)
	if !reflect.DeepEqual(decoded, original) {
		t.Fatalf("round trip changed message:\n got: %#v\nwant: %#v", decoded, original)
	}
}

func TestHITLConversionPreservesNestedRequestsAndResponses(t *testing.T) {
	request := &domain.HITL{
		Type: domain.HITLToolApprovalRequest,
		Tools: []domain.HITLTool{{
			ID: "outer", CallID: "call-outer", Name: "outer-tool", Args: map[string]any{"outer": true},
		}},
		Nested: &domain.HITLNested{
			SubagentName: "subagent", TaskID: "nested-task", ContextID: "nested-context",
			Tools: []domain.HITLTool{{ID: "inner", CallID: "call-inner", Name: "inner-tool", Args: map[string]any{"inner": true}}},
		},
	}
	wire, err := messageToA2A(&domain.Message{Role: domain.MessageRoleAgent, HITL: request})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(wire.Extensions, HITLExtensionURI) {
		t.Fatal("HITL extension was not activated on the outbound message")
	}
	decoded := messageFromA2A(wire).HITL
	if !reflect.DeepEqual(decoded, request) {
		t.Fatalf("nested HITL request changed:\n got: %#v\nwant: %#v", decoded, request)
	}
	if got := decoded.ToolsForDecision(); len(got) != 1 || got[0].ID != "inner" {
		t.Fatalf("nested tool decision was not preserved: %#v", got)
	}

	approval := domain.ToolApprovalMessage("task-1", "context-1", []string{"inner"}, false, "not allowed", "reject")
	approvalWire, err := messageToA2A(approval)
	if err != nil {
		t.Fatal(err)
	}
	approvals, ok := approvalWire.Metadata[HITLExtensionURI].(map[string]any)["approvals"].([]any)
	if !ok || len(approvals) != 1 {
		t.Fatalf("approval wire shape is wrong: %#v", approvalWire.Metadata)
	}
	approvalObject, ok := approvals[0].(map[string]any)
	if !ok || approvalObject["id"] != "inner" || approvalObject["approved"] != false || approvalObject["rejection_reason"] != "not allowed" {
		t.Fatalf("approval response shape is wrong: %#v", approvals[0])
	}
	if got := messageFromA2A(approvalWire).HITL.Approvals; !reflect.DeepEqual(got, approval.HITL.Approvals) {
		t.Fatalf("approval response changed: %#v", got)
	}

	answer := domain.AskUserMessage("task-1", "context-1", "request-1", [][]string{{"one", "two"}, {"three"}}, "answer")
	answerWire, err := messageToA2A(answer)
	if err != nil {
		t.Fatal(err)
	}
	answers, ok := answerWire.Metadata[HITLExtensionURI].(map[string]any)["answers"].([]any)
	if !ok || len(answers) != 2 {
		t.Fatalf("answer wire shape is wrong: %#v", answerWire.Metadata)
	}
	first, ok := answers[0].(map[string]any)
	if !ok || !slices.Contains(first["answer"].([]any), "one") {
		t.Fatalf("answer response shape is wrong: %#v", answers[0])
	}
	if got := messageFromA2A(answerWire).HITL.Answers; !reflect.DeepEqual(got, answer.HITL.Answers) {
		t.Fatalf("answer response changed: %#v", got)
	}
}

func TestEventConversionPreservesTaskArtifactAndStatus(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	statusWire := &a2a.TaskStatusUpdateEvent{
		TaskID: "task-1", ContextID: "context-1", Metadata: map[string]any{"status": "metadata"},
		Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired, Timestamp: &now, Message: a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("pause"))},
	}
	converted, err := eventFromA2A(statusWire)
	if err != nil {
		t.Fatal(err)
	}
	status, ok := converted.(*domain.TaskStatusUpdateEvent)
	if !ok || status.TaskID != "task-1" || status.Status.State != domain.TaskStateInputRequired || status.Status.Timestamp == nil || !status.Status.Timestamp.Equal(now) {
		t.Fatalf("status event changed: %#v", converted)
	}
	if len(status.Status.Message.Parts) != 1 || status.Status.Message.Parts[0].Text() != "pause" || status.Metadata["status"] != "metadata" {
		t.Fatalf("status message or metadata changed: %#v", status)
	}

	artifactWire := &a2a.TaskArtifactUpdateEvent{
		TaskID: "task-1", ContextID: "context-1", Append: true, LastChunk: true,
		Metadata: map[string]any{"artifact": "metadata"},
		Artifact: &a2a.Artifact{ID: "artifact-1", Name: "result", Parts: a2a.ContentParts{a2a.NewRawPart([]byte{4, 5})}},
	}
	converted, err = eventFromA2A(artifactWire)
	if err != nil {
		t.Fatal(err)
	}
	artifact, ok := converted.(*domain.TaskArtifactUpdateEvent)
	if !ok || !artifact.Append || !artifact.LastChunk || artifact.Artifact.ID != "artifact-1" || len(artifact.Artifact.Parts) != 1 {
		t.Fatalf("artifact append event changed: %#v", converted)
	}
	if !reflect.DeepEqual(artifact.Artifact.Parts[0].Raw(), []byte{4, 5}) || artifact.Metadata["artifact"] != "metadata" {
		t.Fatalf("artifact content or metadata changed: %#v", artifact)
	}

	taskWire := &a2a.Task{
		ID: "task-1", ContextID: "context-1", Metadata: map[string]any{"task": "metadata"},
		History:   []*a2a.Message{a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hello"))},
		Artifacts: []*a2a.Artifact{{ID: "artifact-1", Parts: a2a.ContentParts{a2a.NewTextPart("result")}}},
		Status:    a2a.TaskStatus{State: a2a.TaskStateCompleted, Timestamp: &now},
	}
	task := taskFromA2A(taskWire)
	if task.ID != "task-1" || task.Status.State != domain.TaskStateCompleted || len(task.History) != 1 || len(task.Artifacts) != 1 || task.Metadata["task"] != "metadata" {
		t.Fatalf("task changed during conversion: %#v", task)
	}
}
