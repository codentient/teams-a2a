package domain

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// InputFormsExtensionURI identifies the gateway's versioned input-form contract.
	InputFormsExtensionURI = "https://github.com/codentient/teams-a2a/blob/main/docs/extensions/input-forms-v1.md"
	InputFormVersion       = "v1"

	InputControlText         = "text"
	InputControlSingleChoice = "singleChoice"

	InputCollectionNative = "native"
	InputCollectionText   = "text"

	MaxInputFormFields          = 5
	MaxInputFormChoices         = 10
	MaxInputFormDefinitionBytes = 8 << 10
	MaxInputFormTextBytes       = 1000
	MaxInputFormIDBytes         = 64
)

// InputOffer describes what one chat can render or collect. Native and text
// fallback are independent: a native failure can still use a one-field text path.
type InputOffer struct {
	Version            string   `json:"version"`
	Controls           []string `json:"controls"`
	Native             bool     `json:"native"`
	TextFallback       bool     `json:"textFallback"`
	MaxFields          int      `json:"maxFields"`
	MaxChoicesPerField int      `json:"maxChoicesPerField"`
	MaxDefinitionBytes int      `json:"maxDefinitionBytes"`
	MaxTextBytes       int      `json:"maxTextBytes"`
}

// NewInputOffer returns the v1 limits for a chat profile. A profile with
// neither native rendering nor text fallback has no usable offer.
func NewInputOffer(native, textFallback bool) *InputOffer {
	if !native && !textFallback {
		return nil
	}
	maxFields := MaxInputFormFields
	if !native {
		maxFields = 1 // text fallback is deliberately single-field
	}
	return &InputOffer{
		Version: InputFormVersion, Controls: []string{InputControlText, InputControlSingleChoice},
		Native: native, TextFallback: textFallback, MaxFields: maxFields,
		MaxChoicesPerField: MaxInputFormChoices, MaxDefinitionBytes: MaxInputFormDefinitionBytes,
		MaxTextBytes: MaxInputFormTextBytes,
	}
}

func (o *InputOffer) Clone() *InputOffer {
	if o == nil {
		return nil
	}
	out := *o
	out.Controls = append([]string(nil), o.Controls...)
	return &out
}

func (o *InputOffer) Validate() error {
	if o == nil {
		return fmt.Errorf("input offer is required")
	}
	if o.Version != InputFormVersion {
		return fmt.Errorf("unsupported input form version %q", o.Version)
	}
	if !o.Native && !o.TextFallback {
		return fmt.Errorf("input offer has no collection path")
	}
	if len(o.Controls) == 0 {
		return fmt.Errorf("input offer has no controls")
	}
	seen := map[string]bool{}
	for _, control := range o.Controls {
		if control != InputControlText && control != InputControlSingleChoice {
			return fmt.Errorf("unsupported input control %q", control)
		}
		if seen[control] {
			return fmt.Errorf("duplicate input control %q", control)
		}
		seen[control] = true
	}
	if o.MaxFields < 1 || o.MaxFields > MaxInputFormFields || (!o.Native && o.MaxFields > 1) {
		return fmt.Errorf("invalid maximum field count %d", o.MaxFields)
	}
	if o.MaxChoicesPerField < 1 || o.MaxChoicesPerField > MaxInputFormChoices {
		return fmt.Errorf("invalid maximum choice count %d", o.MaxChoicesPerField)
	}
	if o.MaxDefinitionBytes < 1 || o.MaxDefinitionBytes > MaxInputFormDefinitionBytes || o.MaxTextBytes < 1 || o.MaxTextBytes > MaxInputFormTextBytes {
		return fmt.Errorf("input limits exceed v1 ceilings")
	}
	return nil
}

// InputFormRequest is the agent-facing, channel-neutral request. Keys used by
// channel callbacks are derived from field and choice indexes, never sent by agents.
type InputFormRequest struct {
	ID     string           `json:"id"`
	Title  string           `json:"title"`
	Fields []InputFormField `json:"fields"`
}

type InputFormField struct {
	ID      string            `json:"id"`
	Label   string            `json:"label"`
	Type    string            `json:"type"`
	Choices []InputFormChoice `json:"choices,omitempty"`
}

type InputFormChoice struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// InputFormAnswer is sent to the agent with stable field and choice IDs.
type InputFormAnswer struct {
	RequestID string            `json:"requestId"`
	Values    map[string]string `json:"values"`
}

// FormSubmission is the channel-neutral callback envelope. Values use gateway
// keys: f<field index> for a field and the decimal choice index for a choice.
// The bridge maps these to stable IDs before constructing an InputFormAnswer.
type FormSubmission struct {
	Token  string
	Values map[string]string
}

// PendingForm is durable gateway-owned state. Submitted values are deliberately
// absent; Claimed is persisted before an A2A continuation is attempted.
type PendingForm struct {
	Token        string           `json:"token"`
	Request      InputFormRequest `json:"request"`
	TaskID       string           `json:"taskId"`
	ContextID    string           `json:"contextId"`
	RequesterID  string           `json:"requesterId"`
	ExpiresAt    time.Time        `json:"expiresAt"`
	Collection   string           `json:"collection"`
	MaxTextBytes int              `json:"maxTextBytes"`
	CardRef      string           `json:"cardRef,omitempty"`
	Claimed      bool             `json:"claimed,omitempty"`
}

func validFormID(s string) bool {
	if len(s) == 0 || len(s) > MaxInputFormIDBytes {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func validFormLabel(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.ValidString(s)
}

// DecodeInputFormRequest strictly decodes and validates an agent request against
// the effective offer. Unknown properties are rejected rather than ignored.
func DecodeInputFormRequest(raw any, offer *InputOffer) (*InputFormRequest, error) {
	if err := offer.Validate(); err != nil {
		return nil, err
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("encode input request: %w", err)
	}
	if len(b) == 0 || len(b) > offer.MaxDefinitionBytes {
		return nil, fmt.Errorf("input request exceeds definition limit")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var req InputFormRequest
	if err := dec.Decode(&req); err != nil {
		return nil, fmt.Errorf("decode input request: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("input request has trailing data")
	}
	if err := ValidateInputFormRequest(&req, offer); err != nil {
		return nil, err
	}
	return &req, nil
}

func ValidateInputFormRequest(req *InputFormRequest, offer *InputOffer) error {
	if err := offer.Validate(); err != nil {
		return err
	}
	if req == nil || !validFormID(req.ID) || !validFormLabel(req.Title) {
		return fmt.Errorf("input request has an invalid ID or title")
	}
	if len(req.Fields) == 0 || len(req.Fields) > offer.MaxFields {
		return fmt.Errorf("input request has an invalid field count")
	}
	controls := map[string]bool{}
	for _, control := range offer.Controls {
		controls[control] = true
	}
	fields := map[string]bool{}
	for _, field := range req.Fields {
		if !validFormID(field.ID) || !validFormLabel(field.Label) || fields[field.ID] {
			return fmt.Errorf("input request has an invalid or duplicate field")
		}
		fields[field.ID] = true
		if !controls[field.Type] {
			return fmt.Errorf("input control %q is not available", field.Type)
		}
		switch field.Type {
		case InputControlText:
			if len(field.Choices) != 0 {
				return fmt.Errorf("text field %q has choices", field.ID)
			}
		case InputControlSingleChoice:
			if len(field.Choices) == 0 || len(field.Choices) > offer.MaxChoicesPerField {
				return fmt.Errorf("choice field %q has an invalid choice count", field.ID)
			}
			choices := map[string]bool{}
			for _, choice := range field.Choices {
				if !validFormID(choice.ID) || !validFormLabel(choice.Label) || choices[choice.ID] {
					return fmt.Errorf("choice field %q has an invalid or duplicate choice", field.ID)
				}
				choices[choice.ID] = true
			}
		default:
			return fmt.Errorf("unsupported field type %q", field.Type)
		}
	}
	return nil
}

// FormFieldKey and FormChoiceKey are gateway-generated callback keys.
func FormFieldKey(index int) string  { return "f" + strconv.Itoa(index) }
func FormChoiceKey(index int) string { return strconv.Itoa(index) }

// FormSubmissionAnswer maps callback keys to stable IDs and validates all values.
func (s *FormSubmission) FormSubmissionAnswer(req *InputFormRequest, maxTextBytes int) (*InputFormAnswer, error) {
	if s == nil || req == nil || len(s.Values) != len(req.Fields) {
		return nil, fmt.Errorf("submission does not match the form")
	}
	values := make(map[string]string, len(req.Fields))
	for i, field := range req.Fields {
		raw, ok := s.Values[FormFieldKey(i)]
		if !ok {
			return nil, fmt.Errorf("missing field %q", field.ID)
		}
		switch field.Type {
		case InputControlText:
			values[field.ID] = raw
		case InputControlSingleChoice:
			index, err := strconv.Atoi(raw)
			if err != nil || index < 0 || index >= len(field.Choices) || FormChoiceKey(index) != raw {
				return nil, fmt.Errorf("invalid choice for field %q", field.ID)
			}
			values[field.ID] = field.Choices[index].ID
		default:
			return nil, fmt.Errorf("unsupported field type %q", field.Type)
		}
	}
	return ValidateInputFormAnswer(req, values, maxTextBytes)
}

// ValidateInputFormAnswer requires exactly the requested fields and validates
// text length and choice IDs before anything is sent to the agent.
func ValidateInputFormAnswer(req *InputFormRequest, values map[string]string, maxTextBytes int) (*InputFormAnswer, error) {
	if req == nil || len(values) != len(req.Fields) || maxTextBytes < 1 || maxTextBytes > MaxInputFormTextBytes {
		return nil, fmt.Errorf("invalid form answer")
	}
	out := make(map[string]string, len(values))
	for _, field := range req.Fields {
		raw, ok := values[field.ID]
		if !ok {
			return nil, fmt.Errorf("missing field %q", field.ID)
		}
		switch field.Type {
		case InputControlText:
			raw = strings.TrimSpace(raw)
			if raw == "" || len(raw) > maxTextBytes || !utf8.ValidString(raw) {
				return nil, fmt.Errorf("invalid text for field %q", field.ID)
			}
			out[field.ID] = raw
		case InputControlSingleChoice:
			found := false
			for _, choice := range field.Choices {
				if raw == choice.ID {
					found = true
					break
				}
			}
			if !found {
				return nil, fmt.Errorf("invalid choice for field %q", field.ID)
			}
			out[field.ID] = raw
		default:
			return nil, fmt.Errorf("unsupported field type %q", field.Type)
		}
	}
	return &InputFormAnswer{RequestID: req.ID, Values: out}, nil
}

type inputOfferContextKey struct{}

func ContextWithInputOffer(ctx context.Context, offer *InputOffer) context.Context {
	return context.WithValue(ctx, inputOfferContextKey{}, offer.Clone())
}

func InputOfferFromContext(ctx context.Context) (*InputOffer, bool) {
	offer, ok := ctx.Value(inputOfferContextKey{}).(*InputOffer)
	if !ok || offer == nil {
		return nil, false
	}
	return offer.Clone(), true
}
