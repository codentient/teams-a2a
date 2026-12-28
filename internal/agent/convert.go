package agent

import (
	"fmt"
	"maps"
	"slices"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"github.com/codentient/teams-a2a/internal/domain"
)

func cloneMetadata(metadata map[string]any) map[string]any {
	return maps.Clone(metadata)
}

func partToA2A(part *domain.Part) (*a2a.Part, error) {
	if part == nil {
		return nil, nil
	}
	out := &a2a.Part{
		Filename:  part.Filename,
		MediaType: part.MediaType,
		Metadata:  cloneMetadata(part.Metadata),
	}
	switch content := part.Content.(type) {
	case nil:
	case domain.Text:
		out.Content = a2a.Text(content)
	case domain.Raw:
		out.Content = a2a.Raw(content)
	case domain.URL:
		out.Content = a2a.URL(content)
	case domain.Data:
		out.Content = a2a.Data{Value: content.Value}
	default:
		return nil, fmt.Errorf("unsupported part content %T", part.Content)
	}
	return out, nil
}

func partsToA2A(parts domain.ContentParts) (a2a.ContentParts, error) {
	if parts == nil {
		return nil, nil
	}
	out := make(a2a.ContentParts, len(parts))
	for i, part := range parts {
		converted, err := partToA2A(part)
		if err != nil {
			return nil, err
		}
		out[i] = converted
	}
	return out, nil
}

func partFromA2A(part *a2a.Part) *domain.Part {
	if part == nil {
		return nil
	}
	out := &domain.Part{
		Filename:  part.Filename,
		MediaType: part.MediaType,
		Metadata:  cloneMetadata(part.Metadata),
	}
	switch content := part.Content.(type) {
	case a2a.Text:
		out.Content = domain.Text(content)
	case a2a.Raw:
		out.Content = domain.Raw(content)
	case a2a.URL:
		out.Content = domain.URL(content)
	case a2a.Data:
		out.Content = domain.Data{Value: content.Value}
	}
	return out
}

func partsFromA2A(parts a2a.ContentParts) domain.ContentParts {
	if parts == nil {
		return nil
	}
	out := make(domain.ContentParts, len(parts))
	for i, part := range parts {
		out[i] = partFromA2A(part)
	}
	return out
}

func messageRoleToA2A(role domain.MessageRole) (a2a.MessageRole, error) {
	switch role {
	case domain.MessageRoleUser:
		return a2a.MessageRoleUser, nil
	case domain.MessageRoleAgent:
		return a2a.MessageRoleAgent, nil
	case domain.MessageRole(""):
		return a2a.MessageRoleUnspecified, nil
	default:
		return a2a.MessageRoleUnspecified, fmt.Errorf("unsupported message role %q", role)
	}
}

func messageRoleFromA2A(role a2a.MessageRole) domain.MessageRole {
	switch role {
	case a2a.MessageRoleUser:
		return domain.MessageRoleUser
	case a2a.MessageRoleAgent:
		return domain.MessageRoleAgent
	case a2a.MessageRoleUnspecified, a2a.MessageRole("ROLE_UNSPECIFIED"):
		return domain.MessageRole("")
	default:
		return domain.MessageRole(role)
	}
}

// messageToA2A converts a neutral message to the SDK wire model.
func messageToA2A(message *domain.Message) (*a2a.Message, error) {
	if message == nil {
		return nil, fmt.Errorf("cannot convert a nil message")
	}
	role, err := messageRoleToA2A(message.Role)
	if err != nil {
		return nil, err
	}
	parts, err := partsToA2A(message.Parts)
	if err != nil {
		return nil, err
	}
	out := &a2a.Message{
		ID:         message.ID,
		ContextID:  message.ContextID,
		Extensions: slices.Clone(message.Extensions),
		Metadata:   cloneMetadata(message.Metadata),
		Parts:      parts,
		Role:       role,
		TaskID:     a2a.TaskID(message.TaskID),
	}
	if message.ReferenceTasks != nil {
		out.ReferenceTasks = make([]a2a.TaskID, len(message.ReferenceTasks))
		for i, id := range message.ReferenceTasks {
			out.ReferenceTasks[i] = a2a.TaskID(id)
		}
	}
	if message.HITL != nil {
		raw, err := encodeHITL(message.HITL)
		if err != nil {
			return nil, fmt.Errorf("encode HITL payload: %w", err)
		}
		if out.Metadata == nil {
			out.Metadata = make(map[string]any)
		}
		out.Metadata[HITLExtensionURI] = raw
		if !slices.Contains(out.Extensions, HITLExtensionURI) {
			out.Extensions = append(out.Extensions, HITLExtensionURI)
		}
	}
	// Without a qualified offer the base converter must not pass through a
	// caller-supplied input-form envelope. Stream applies the qualified offer
	// after it has made the cached-card negotiation decision.
	if err := applyInputFormsOutbound(out, message, nil); err != nil {
		return nil, err
	}
	return out, nil
}

// messageFromA2A converts an SDK message to the neutral model.
func messageFromA2A(message *a2a.Message) *domain.Message {
	if message == nil {
		return nil
	}
	out := &domain.Message{
		ID:         message.ID,
		ContextID:  message.ContextID,
		Extensions: slices.Clone(message.Extensions),
		Metadata:   cloneMetadata(message.Metadata),
		Parts:      partsFromA2A(message.Parts),
		Role:       messageRoleFromA2A(message.Role),
		TaskID:     domain.TaskID(message.TaskID),
		HITL:       decodeHITL(message),
	}
	if message.ReferenceTasks != nil {
		out.ReferenceTasks = make([]domain.TaskID, len(message.ReferenceTasks))
		for i, id := range message.ReferenceTasks {
			out.ReferenceTasks[i] = domain.TaskID(id)
		}
	}
	return out
}

func artifactFromA2A(artifact *a2a.Artifact) *domain.Artifact {
	if artifact == nil {
		return nil
	}
	return &domain.Artifact{
		ID:          domain.ArtifactID(artifact.ID),
		Description: artifact.Description,
		Extensions:  slices.Clone(artifact.Extensions),
		Metadata:    cloneMetadata(artifact.Metadata),
		Name:        artifact.Name,
		Parts:       partsFromA2A(artifact.Parts),
	}
}

func taskFromA2A(task *a2a.Task) *domain.Task {
	if task == nil {
		return nil
	}
	out := &domain.Task{
		ID:        domain.TaskID(task.ID),
		ContextID: task.ContextID,
		Metadata:  cloneMetadata(task.Metadata),
		Status: domain.TaskStatus{
			Message:   messageFromA2A(task.Status.Message),
			State:     domain.TaskState(task.Status.State),
			Timestamp: task.Status.Timestamp,
		},
	}
	if task.Artifacts != nil {
		out.Artifacts = make([]*domain.Artifact, len(task.Artifacts))
		for i, artifact := range task.Artifacts {
			out.Artifacts[i] = artifactFromA2A(artifact)
		}
	}
	if task.History != nil {
		out.History = make([]*domain.Message, len(task.History))
		for i, message := range task.History {
			out.History[i] = messageFromA2A(message)
		}
	}
	return out
}

// eventFromA2A converts every SDK stream event to its neutral counterpart.
func eventFromA2A(event a2a.Event) (domain.Event, error) {
	switch event := event.(type) {
	case *a2a.Message:
		if event == nil {
			return nil, fmt.Errorf("cannot convert a nil A2A message event")
		}
		return messageFromA2A(event), nil
	case *a2a.Task:
		if event == nil {
			return nil, fmt.Errorf("cannot convert a nil A2A task event")
		}
		return taskFromA2A(event), nil
	case *a2a.TaskArtifactUpdateEvent:
		if event == nil {
			return nil, fmt.Errorf("cannot convert a nil A2A artifact event")
		}
		return &domain.TaskArtifactUpdateEvent{
			Append:    event.Append,
			Artifact:  artifactFromA2A(event.Artifact),
			ContextID: event.ContextID,
			LastChunk: event.LastChunk,
			TaskID:    domain.TaskID(event.TaskID),
			Metadata:  cloneMetadata(event.Metadata),
		}, nil
	case *a2a.TaskStatusUpdateEvent:
		if event == nil {
			return nil, fmt.Errorf("cannot convert a nil A2A status event")
		}
		return &domain.TaskStatusUpdateEvent{
			ContextID: event.ContextID,
			Status: domain.TaskStatus{
				Message:   messageFromA2A(event.Status.Message),
				State:     domain.TaskState(event.Status.State),
				Timestamp: event.Status.Timestamp,
			},
			TaskID:   domain.TaskID(event.TaskID),
			Metadata: cloneMetadata(event.Metadata),
		}, nil
	default:
		return nil, fmt.Errorf("unsupported A2A event %T", event)
	}
}
