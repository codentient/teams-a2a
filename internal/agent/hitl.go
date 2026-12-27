package agent

import (
	"encoding/json"
	"slices"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"github.com/codentient/teams-a2a/internal/domain"
)

// hitlWire mirrors kagent's HITL extension. Answers have a wire-specific wrapper:
// each answer is {"answer": [...]} rather than a bare string array.
type hitlWire struct {
	Type      string                `json:"type"`
	ID        string                `json:"id,omitempty"`
	Hint      string                `json:"hint,omitempty"`
	Tools     []domain.HITLTool     `json:"tools,omitempty"`
	Questions []domain.HITLQuestion `json:"questions,omitempty"`
	Nested    *domain.HITLNested    `json:"nested,omitempty"`
	Approvals []domain.HITLApproval `json:"approvals,omitempty"`
	Answers   []hitlAnswer          `json:"answers,omitempty"`
}

type hitlAnswer struct {
	Answer []string `json:"answer"`
}

// encodeHITL converts the neutral payload to the plain metadata value used by A2A.
func encodeHITL(h *domain.HITL) (map[string]any, error) {
	if h == nil {
		return nil, nil
	}
	var answers []hitlAnswer
	if h.Answers != nil {
		answers = make([]hitlAnswer, len(h.Answers))
	}
	for i, answer := range h.Answers {
		answers[i] = hitlAnswer{Answer: answer}
	}
	wire := hitlWire{
		Type:      h.Type,
		ID:        h.ID,
		Hint:      h.Hint,
		Tools:     h.Tools,
		Questions: h.Questions,
		Nested:    h.Nested,
		Approvals: h.Approvals,
		Answers:   answers,
	}
	b, err := json.Marshal(wire)
	if err != nil {
		return nil, err
	}
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, err
	}
	// The response constructors use non-nil empty slices. Keep those as []
	// rather than letting omitempty accidentally turn them into absent fields.
	switch h.Type {
	case domain.HITLToolApprovalResponse:
		if h.Approvals != nil {
			if _, ok := raw["approvals"]; !ok {
				raw["approvals"] = []any{}
			}
		}
	case domain.HITLAskUserResponse:
		if h.Answers != nil {
			if _, ok := raw["answers"]; !ok {
				raw["answers"] = []any{}
			}
		}
	}
	return raw, nil
}

// decodeHITL extracts a valid kagent HITL payload from a message. Malformed or
// unrelated extension metadata is ignored, as it is not a HITL request.
func decodeHITL(m *a2a.Message) *domain.HITL {
	if m == nil || m.Metadata == nil || !slices.Contains(m.Extensions, HITLExtensionURI) {
		return nil
	}
	raw, ok := m.Metadata[HITLExtensionURI]
	if !ok {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var wire hitlWire
	if err := json.Unmarshal(b, &wire); err != nil {
		return nil
	}
	var answers [][]string
	if wire.Answers != nil {
		answers = make([][]string, len(wire.Answers))
	}
	h := &domain.HITL{
		Type:      wire.Type,
		ID:        wire.ID,
		Hint:      wire.Hint,
		Tools:     wire.Tools,
		Questions: wire.Questions,
		Nested:    wire.Nested,
		Approvals: wire.Approvals,
		Answers:   answers,
	}
	for i, answer := range wire.Answers {
		h.Answers[i] = answer.Answer
	}
	switch h.Type {
	case domain.HITLToolApprovalRequest:
		if len(h.ToolsForDecision()) == 0 {
			return nil
		}
	case domain.HITLAskUserRequest:
		if h.ID == "" || len(h.Questions) == 0 {
			return nil
		}
	case domain.HITLToolApprovalResponse, domain.HITLAskUserResponse:
	default:
		return nil
	}
	return h
}
