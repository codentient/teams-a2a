package domain

import (
	"crypto/rand"
	"encoding/hex"
	"time"
)

type TaskID string
type ArtifactID string

type TaskInfo struct {
	TaskID    TaskID
	ContextID string
}

func (t TaskInfo) TaskInfo() TaskInfo { return t }

type TaskInfoProvider interface{ TaskInfo() TaskInfo }

type MessageRole string

const (
	MessageRoleUser  MessageRole = "user"
	MessageRoleAgent MessageRole = "agent"
)

type TaskState string

const (
	TaskStateUnspecified   TaskState = ""
	TaskStateAuthRequired  TaskState = "TASK_STATE_AUTH_REQUIRED"
	TaskStateCanceled      TaskState = "TASK_STATE_CANCELED"
	TaskStateCompleted     TaskState = "TASK_STATE_COMPLETED"
	TaskStateFailed        TaskState = "TASK_STATE_FAILED"
	TaskStateInputRequired TaskState = "TASK_STATE_INPUT_REQUIRED"
	TaskStateRejected      TaskState = "TASK_STATE_REJECTED"
	TaskStateSubmitted     TaskState = "TASK_STATE_SUBMITTED"
	TaskStateWorking       TaskState = "TASK_STATE_WORKING"
)

func (s TaskState) Terminal() bool {
	return s == TaskStateCompleted || s == TaskStateCanceled || s == TaskStateFailed || s == TaskStateRejected
}
func (s TaskState) String() string {
	if s == TaskStateUnspecified {
		return "TASK_STATE_UNSPECIFIED"
	}
	return string(s)
}

type PartContent interface{ partContent() }
type Text string

func (Text) partContent() {}

type Raw []byte

func (Raw) partContent() {}

type URL string

func (URL) partContent() {}

type Data struct{ Value any }

func (Data) partContent() {}

type Part struct {
	Content   PartContent
	Filename  string
	MediaType string
	Metadata  map[string]any
}

func NewTextPart(text string) *Part { return &Part{Content: Text(text)} }
func NewRawPart(raw []byte) *Part   { return &Part{Content: Raw(raw)} }
func NewFileURLPart(url URL, mediaType string) *Part {
	return &Part{Content: url, MediaType: mediaType}
}
func NewDataPart(data any) *Part { return &Part{Content: Data{Value: data}} }
func (p *Part) Text() string {
	if v, ok := p.Content.(Text); ok {
		return string(v)
	}
	return ""
}
func (p *Part) Raw() []byte {
	if v, ok := p.Content.(Raw); ok {
		return []byte(v)
	}
	return nil
}
func (p *Part) Data() any {
	if v, ok := p.Content.(Data); ok {
		return v.Value
	}
	return nil
}
func (p *Part) URL() URL {
	if v, ok := p.Content.(URL); ok {
		return v
	}
	return ""
}
func (p *Part) SetMeta(key string, value any) {
	if p.Metadata == nil {
		p.Metadata = map[string]any{}
	}
	p.Metadata[key] = value
}

type ContentParts []*Part

type Message struct {
	ID             string
	ContextID      string
	Extensions     []string
	Metadata       map[string]any
	Parts          ContentParts
	ReferenceTasks []TaskID
	Role           MessageRole
	TaskID         TaskID
	// HITL is the decoded extension payload, when present. Adapters own its wire codec.
	HITL *HITL
	// InputForm fields are populated only after the adapter negotiated input forms
	// for this turn. They are not serialized into A2A wire messages.
	InputForm           *InputFormRequest
	InputFormAnswer     *InputFormAnswer
	InputFormNegotiated bool
	InputFormInvalid    bool
}

func (m *Message) TaskInfo() TaskInfo { return TaskInfo{TaskID: m.TaskID, ContextID: m.ContextID} }
func (m *Message) SetMeta(key string, value any) {
	if m.Metadata == nil {
		m.Metadata = map[string]any{}
	}
	m.Metadata[key] = value
}
func (m *Message) event() {}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func NewMessage(role MessageRole, parts ...*Part) *Message {
	return &Message{ID: newID(), Role: role, Parts: parts}
}
func NewMessageForTask(role MessageRole, info TaskInfoProvider, parts ...*Part) *Message {
	t := info.TaskInfo()
	return &Message{ID: newID(), Role: role, TaskID: t.TaskID, ContextID: t.ContextID, Parts: parts}
}

type TaskStatus struct {
	Message   *Message
	State     TaskState
	Timestamp *time.Time
}

type Task struct {
	ID        TaskID
	Artifacts []*Artifact
	ContextID string
	History   []*Message
	Metadata  map[string]any
	Status    TaskStatus
}

func (t *Task) TaskInfo() TaskInfo { return TaskInfo{TaskID: t.ID, ContextID: t.ContextID} }
func (t *Task) event()             {}

func NewSubmittedTask(info TaskInfoProvider, initial *Message) *Task {
	t := info.TaskInfo()
	if t.TaskID == "" {
		t.TaskID = TaskID(newID())
	}
	if t.ContextID == "" {
		t.ContextID = newID()
	}
	return &Task{ID: t.TaskID, ContextID: t.ContextID, Status: TaskStatus{State: TaskStateSubmitted}, History: []*Message{initial}}
}

type Artifact struct {
	ID          ArtifactID
	Description string
	Extensions  []string
	Metadata    map[string]any
	Name        string
	Parts       ContentParts
}

type TaskArtifactUpdateEvent struct {
	Append    bool
	Artifact  *Artifact
	ContextID string
	LastChunk bool
	TaskID    TaskID
	Metadata  map[string]any
}

func (e *TaskArtifactUpdateEvent) TaskInfo() TaskInfo {
	return TaskInfo{TaskID: e.TaskID, ContextID: e.ContextID}
}
func (e *TaskArtifactUpdateEvent) event() {}

func NewArtifactEvent(info TaskInfoProvider, parts ...*Part) *TaskArtifactUpdateEvent {
	t := info.TaskInfo()
	return &TaskArtifactUpdateEvent{ContextID: t.ContextID, TaskID: t.TaskID, Artifact: &Artifact{ID: ArtifactID(newID()), Parts: parts}}
}
func NewArtifactUpdateEvent(info TaskInfoProvider, id ArtifactID, parts ...*Part) *TaskArtifactUpdateEvent {
	t := info.TaskInfo()
	return &TaskArtifactUpdateEvent{ContextID: t.ContextID, TaskID: t.TaskID, Append: true, Artifact: &Artifact{ID: id, Parts: parts}}
}

type TaskStatusUpdateEvent struct {
	ContextID string
	Status    TaskStatus
	TaskID    TaskID
	Metadata  map[string]any
}

func (e *TaskStatusUpdateEvent) TaskInfo() TaskInfo {
	return TaskInfo{TaskID: e.TaskID, ContextID: e.ContextID}
}
func (e *TaskStatusUpdateEvent) event() {}

func NewStatusUpdateEvent(info TaskInfoProvider, state TaskState, msg *Message, clock ...func() time.Time) *TaskStatusUpdateEvent {
	t := info.TaskInfo()
	now := time.Now
	if len(clock) > 0 && clock[0] != nil {
		now = clock[0]
	}
	timestamp := now().UTC().Truncate(time.Millisecond)
	return &TaskStatusUpdateEvent{ContextID: t.ContextID, TaskID: t.TaskID, Status: TaskStatus{State: state, Message: msg, Timestamp: &timestamp}}
}

// Event is implemented by the four neutral stream event types.
type Event interface {
	TaskInfo() TaskInfo
	event()
}

type AgentCard struct {
	Name       string
	Streaming  bool
	HITL       bool
	InputForms bool
}

type HITL struct {
	Type      string         `json:"type"`
	ID        string         `json:"id,omitempty"`
	Hint      string         `json:"hint,omitempty"`
	Tools     []HITLTool     `json:"tools,omitempty"`
	Questions []HITLQuestion `json:"questions,omitempty"`
	Nested    *HITLNested    `json:"nested,omitempty"`
	Approvals []HITLApproval `json:"approvals,omitempty"`
	Answers   [][]string     `json:"answers,omitempty"`
}

type HITLTool struct {
	ID     string         `json:"id"`
	CallID string         `json:"call_id,omitempty"`
	Name   string         `json:"name"`
	Args   map[string]any `json:"args,omitempty"`
}

type HITLQuestion struct {
	Question string   `json:"question"`
	Choices  []string `json:"choices"`
	Multiple bool     `json:"multiple"`
}

type HITLNested struct {
	SubagentName string     `json:"subagent_name,omitempty"`
	TaskID       string     `json:"task_id,omitempty"`
	ContextID    string     `json:"context_id,omitempty"`
	Tools        []HITLTool `json:"tools"`
}

type HITLApproval struct {
	ID              string `json:"id"`
	Approved        bool   `json:"approved"`
	RejectionReason string `json:"rejection_reason,omitempty"`
}

func (h *HITL) ToolsForDecision() []HITLTool {
	if h == nil {
		return nil
	}
	if h.Nested != nil && len(h.Nested.Tools) > 0 {
		return h.Nested.Tools
	}
	return h.Tools
}

const (
	HITLToolApprovalRequest  = "tool_approval_request"
	HITLAskUserRequest       = "ask_user_request"
	HITLToolApprovalResponse = "tool_approval_response"
	HITLAskUserResponse      = "ask_user_response"
)

func ToolApprovalMessage(taskID, contextID string, toolIDs []string, approved bool, reason, text string) *Message {
	approvals := make([]HITLApproval, 0, len(toolIDs))
	for _, id := range toolIDs {
		a := HITLApproval{ID: id, Approved: approved}
		if !approved {
			a.RejectionReason = reason
		}
		approvals = append(approvals, a)
	}
	return &Message{
		ID: newID(), Role: MessageRoleUser, TaskID: TaskID(taskID), ContextID: contextID,
		Parts: ContentParts{NewTextPart(text)},
		HITL:  &HITL{Type: HITLToolApprovalResponse, Approvals: approvals},
	}
}

func AskUserMessage(taskID, contextID, requestID string, answers [][]string, text string) *Message {
	return &Message{
		ID: newID(), Role: MessageRoleUser, TaskID: TaskID(taskID), ContextID: contextID,
		Parts: ContentParts{NewTextPart(text)},
		HITL:  &HITL{Type: HITLAskUserResponse, ID: requestID, Answers: answers},
	}
}
