package agent

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"github.com/codentient/teams-a2a/internal/domain"
)

// inputFormsAdvertised reports the route and Agent Card prerequisites for the
// extension. A chat offer is deliberately checked separately for each turn.
func (a *Agent) inputFormsAdvertised(card *a2a.AgentCard) bool {
	if !a.cfg.InputForms || card == nil {
		return false
	}
	return slices.ContainsFunc(card.Capabilities.Extensions, func(extension a2a.AgentExtension) bool {
		return extension.URI == domain.InputFormsExtensionURI
	})
}

// inputFormsOffer qualifies the chat offer against the cached card used for a
// call. Invalid or missing offers disable the extension for that call.
func (a *Agent) inputFormsOffer(ctx context.Context, card *a2a.AgentCard) (*domain.InputOffer, bool) {
	if !a.inputFormsAdvertised(card) {
		return nil, false
	}
	offer, ok := domain.InputOfferFromContext(ctx)
	if !ok || offer.Validate() != nil {
		return nil, false
	}
	return offer, true
}

// applyInputFormsOutbound adds the extension only to a qualified call. It also
// removes a caller-supplied form envelope when the call is not qualified, so
// inactive turns cannot accidentally activate the extension on the wire.
func applyInputFormsOutbound(wire *a2a.Message, message *domain.Message, offer *domain.InputOffer) error {
	if wire == nil || message == nil {
		return nil
	}
	if offer == nil {
		if wire.Metadata != nil {
			delete(wire.Metadata, domain.InputFormsExtensionURI)
			if len(wire.Metadata) == 0 {
				wire.Metadata = nil
			}
		}
		wire.Extensions = slices.DeleteFunc(wire.Extensions, func(uri string) bool {
			return uri == domain.InputFormsExtensionURI
		})
		return nil
	}

	if !slices.Contains(wire.Extensions, domain.InputFormsExtensionURI) {
		wire.Extensions = append(wire.Extensions, domain.InputFormsExtensionURI)
	}

	// A continuation carries the answer instead of a new offer. Both payloads
	// use the domain JSON tags so field and choice IDs remain stable end to end.
	var payload any
	if message.InputFormAnswer != nil {
		payload = struct {
			Answer *domain.InputFormAnswer `json:"answer"`
		}{Answer: message.InputFormAnswer}
	} else {
		payload = struct {
			Offer *domain.InputOffer `json:"offer"`
		}{Offer: offer}
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var metadata map[string]any
	if err := json.Unmarshal(encoded, &metadata); err != nil {
		return err
	}
	if wire.Metadata == nil {
		wire.Metadata = make(map[string]any)
	}
	wire.Metadata[domain.InputFormsExtensionURI] = metadata
	return nil
}

// inputFormRequest returns the request member of the namespaced envelope. A
// present but non-object envelope is considered malformed; an envelope without
// a request member is an ordinary input-required pause with no form.
func inputFormRequest(metadata map[string]any) (any, bool) {
	envelope, ok := metadata[domain.InputFormsExtensionURI]
	if !ok {
		return nil, false
	}
	object, ok := envelope.(map[string]any)
	if !ok {
		return nil, true
	}
	request, ok := object["request"]
	return request, ok
}

func hasHITLRequest(hitl *domain.HITL) bool {
	if hitl == nil {
		return false
	}
	return hitl.Type == domain.HITLToolApprovalRequest || hitl.Type == domain.HITLAskUserRequest
}

func discardInputFormMetadata(message *domain.Message) {
	if message.Metadata == nil {
		return
	}
	delete(message.Metadata, domain.InputFormsExtensionURI)
	if len(message.Metadata) == 0 {
		message.Metadata = nil
	}
}

// annotateInputFormsMessage records negotiation on every message in a
// qualified turn. Requests are decoded only on an INPUT_REQUIRED status
// message; direct replies and history are never actionable form sources.
func annotateInputFormsMessage(message *domain.Message, offer *domain.InputOffer, inputRequired bool) {
	if message == nil {
		return
	}
	message.InputForm = nil
	message.InputFormInvalid = false
	message.InputFormNegotiated = offer != nil
	if offer == nil || !inputRequired || hasHITLRequest(message.HITL) {
		discardInputFormMetadata(message)
		return
	}
	raw, ok := inputFormRequest(message.Metadata)
	if !ok {
		discardInputFormMetadata(message)
		return
	}
	request, err := domain.DecodeInputFormRequest(raw, offer)
	if err != nil {
		discardInputFormMetadata(message)
		message.InputFormInvalid = true
		return
	}
	message.InputForm = request
}

// annotateInputFormsTask applies the same turn decision to recovered history
// and to the current status message, which is the only place a request may be
// decoded from a task.
func annotateInputFormsTask(task *domain.Task, offer *domain.InputOffer) {
	if task == nil {
		return
	}
	for _, message := range task.History {
		annotateInputFormsMessage(message, offer, false)
	}
	annotateInputFormsMessage(task.Status.Message, offer, task.Status.State == domain.TaskStateInputRequired)
}

// annotateInputFormsEvent covers direct messages and status updates as well as
// complete tasks returned by either streaming or blocking fallback.
func annotateInputFormsEvent(event domain.Event, offer *domain.InputOffer) {
	switch event := event.(type) {
	case *domain.Message:
		annotateInputFormsMessage(event, offer, false)
	case *domain.Task:
		annotateInputFormsTask(event, offer)
	case *domain.TaskStatusUpdateEvent:
		if event != nil {
			annotateInputFormsMessage(event.Status.Message, offer, event.Status.State == domain.TaskStateInputRequired)
		}
	}
}
