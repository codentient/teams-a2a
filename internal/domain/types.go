// Package domain contains application-owned state and protocol-neutral turn models.
// Infrastructure adapters convert these types to and from their wire formats.
package domain

import (
	"context"
	"iter"
	"time"

	"github.com/codentient/teams-a2a/internal/identity"
)

const (
	PendingInput        = "input"
	PendingToolApproval = "tool_approval"
	PendingAskUser      = "ask_user"
	PendingFormInput    = "form"
)

// Session is the durable state associated with one conversation scope.
type Session struct {
	ContextID     string    `json:"contextId,omitempty"`
	RunningTaskID string    `json:"runningTaskId,omitempty"`
	RunningBy     string    `json:"runningBy,omitempty"`
	RunningByName string    `json:"runningByName,omitempty"`
	Pending       *Pending  `json:"pending,omitempty"`
	UpdatedAt     time.Time `json:"updatedAt"`
	Revision      uint64    `json:"revision,omitempty"`
}

// Pending is a human-in-the-loop request awaiting an answer.
type Pending struct {
	Kind          string       `json:"kind"`
	TaskID        string       `json:"taskId"`
	ContextID     string       `json:"contextId"`
	RequestID     string       `json:"requestId,omitempty"`
	ToolIDs       []string     `json:"toolIds,omitempty"`
	Tools         []string     `json:"tools,omitempty"`
	Questions     []Question   `json:"questions,omitempty"`
	Nonce         string       `json:"nonce"`
	CardRef       string       `json:"cardRef,omitempty"`
	RequesterID   string       `json:"requesterId"`
	RequesterName string       `json:"requesterName,omitempty"`
	Incomplete    bool         `json:"incomplete,omitempty"`
	CreatedAt     time.Time    `json:"createdAt"`
	Form          *PendingForm `json:"form,omitempty"`
}

// Question is one question in an ask-user request.
type Question struct {
	Text     string   `json:"text"`
	Choices  []string `json:"choices,omitempty"`
	Multiple bool     `json:"multiple,omitempty"`
}

// Turn is one inbound user action.
type Turn struct {
	SessionKey     string
	User           identity.User
	Text           string
	Submission     map[string]any
	FormSubmission *FormSubmission
	Metadata       map[string]any
}

// Prompt asks the user for a human-in-the-loop decision.
type Prompt struct {
	Kind          string
	Nonce         string
	Hint          string
	Subagent      string
	Tools         []PromptTool
	Questions     []Question
	RequesterName string
	OwnerID       string
}

type PromptTool struct {
	Name string
	Args map[string]any
}

// Image is an inline image produced by the agent.
type Image struct {
	MediaType string
	Name      string
	DataURL   string
}

// Reply is a channel-neutral final answer.
type Reply struct {
	Text    string
	Cards   []any
	Images  []Image
	IsError bool
}

// Sink renders a turn into a channel.
type Sink interface {
	Progress(text string)
	Partial(fullText string)
	Final(ctx context.Context, reply Reply) error
	Notice(ctx context.Context, text string) error
	Prompt(ctx context.Context, prompt Prompt) (ref string, complete bool, err error)
	Retire(ctx context.Context, ref, summary string) error
}

// AgentAPI is the turn-execution port implemented by an agent adapter.
type AgentAPI interface {
	Stream(ctx context.Context, user identity.User, msg *Message) iter.Seq2[Event, error]
	GetTask(ctx context.Context, user identity.User, id string) (*Task, error)
	Cancel(ctx context.Context, user identity.User, id string) error
}

// DiscoveryAPI is separate from turn execution.
type DiscoveryAPI interface {
	Card(ctx context.Context) (*AgentCard, error)
	HITL(card *AgentCard) bool
}

// TurnHandler is the application port consumed by inbound adapters.
type TurnHandler interface {
	Handle(ctx context.Context, turn Turn, sink Sink) error
}
