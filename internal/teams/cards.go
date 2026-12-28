package teams

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/codentient/teams-a2a/internal/domain"
)

// maxCardBytes keeps a prompt card, plus the activity envelope around it, under the ~28 KB
// Teams message limit.
const maxCardBytes = 24 << 10

type card = map[string]any

// submitKey is the wire key for gateway-owned Adaptive Card submissions.
const submitKey = "teamsA2A"

func newCard(body []any, actions []any) card {
	c := card{
		"type":    "AdaptiveCard",
		"$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
		"version": "1.5",
		"body":    body,
	}
	if len(actions) > 0 {
		c["actions"] = actions
	}
	return c
}

func textBlock(text string, opts ...func(map[string]any)) map[string]any {
	b := map[string]any{"type": "TextBlock", "text": text, "wrap": true}
	for _, o := range opts {
		o(b)
	}
	return b
}

func bold(b map[string]any)   { b["weight"] = "Bolder" }
func subtle(b map[string]any) { b["isSubtle"] = true; b["size"] = "Small" }
func heading(b map[string]any) {
	b["weight"] = "Bolder"
	b["size"] = "Medium"
}
func mono(b map[string]any) { b["fontType"] = "Monospace"; b["size"] = "Small" }

func submit(title, style, nonce, owner, action string) map[string]any {
	a := map[string]any{
		"type":  "Action.Submit",
		"title": title,
		"data":  map[string]any{submitKey: map[string]any{"nonce": nonce, "owner": owner, "action": action}},
	}
	if style != "" {
		a["style"] = style
	}
	return a
}

// Adaptive Card text is Markdown. Escape the small set of constructs that could
// turn an agent-supplied label into formatting, a link, or markup.
var formTextEscaper = strings.NewReplacer(
	"&", "&amp;",
	"<", "&lt;",
	">", "&gt;",
	"\\", "\\\\",
	"`", "\\`",
	"*", "\\*",
	"_", "\\_",
	"[", "\\[",
	"]", "\\]",
)

func escapeFormText(text string) string {
	return formTextEscaper.Replace(text)
}

// fullFormCard renders only gateway-generated input IDs and choice values. Agent
// labels are display text; none of the request's IDs or metadata enter action data.
func fullFormCard(form *domain.PendingForm) card {
	req := form.Request
	maxTextBytes := form.MaxTextBytes
	if maxTextBytes == 0 {
		maxTextBytes = domain.MaxInputFormTextBytes
	}
	body := []any{textBlock(escapeFormText(req.Title), heading)}
	for i, field := range req.Fields {
		body = append(body, textBlock(escapeFormText(field.Label), bold))
		id := domain.FormFieldKey(i)
		if field.Type == domain.InputControlSingleChoice {
			choices := make([]any, len(field.Choices))
			for j, choice := range field.Choices {
				choices[j] = map[string]any{
					"title": escapeFormText(choice.Label),
					"value": domain.FormChoiceKey(j),
				}
			}
			body = append(body, map[string]any{
				"type": "Input.ChoiceSet", "id": id, "style": "expanded",
				"isMultiSelect": false, "choices": choices, "isRequired": true,
				"errorMessage": "Please choose an answer",
			})
			continue
		}
		body = append(body, map[string]any{
			"type": "Input.Text", "id": id, "isMultiline": true,
			"maxLength": maxTextBytes, "isRequired": true,
			"errorMessage": "Please answer this question",
		})
	}
	action := map[string]any{
		"type":  "Action.Submit",
		"title": "Submit",
		"data": map[string]any{submitKey: map[string]any{
			"form": domain.InputFormVersion, "token": form.Token, "action": "answer",
		}},
	}
	return newCard(body, []any{action})
}

// formActivity serializes both representations before delivery. The activity has
// additional envelope overhead, so checking only the card can admit an oversized message.
func formActivity(form *domain.PendingForm) (*Activity, error) {
	if form == nil {
		return nil, fmt.Errorf("input form is required")
	}
	if form.MaxTextBytes < 0 || form.MaxTextBytes > domain.MaxInputFormTextBytes {
		return nil, fmt.Errorf("input form text limit is invalid")
	}
	c := fullFormCard(form)
	activity := AdaptiveCardActivity(c)
	cardJSON, err := json.Marshal(c)
	if err != nil {
		return nil, fmt.Errorf("encode input form card: %w", err)
	}
	activityJSON, err := json.Marshal(activity)
	if err != nil {
		return nil, fmt.Errorf("encode input form activity: %w", err)
	}
	if len(cardJSON) > maxCardBytes || len(activityJSON) > maxCardBytes {
		return nil, fmt.Errorf("input form exceeds Teams card size limit")
	}
	return activity, nil
}

// PromptCard renders a human-in-the-loop request. complete reports whether the card shows
// the whole request. When the full card would not fit in a Teams message, a fallback card is
// returned instead: it never offers Approve, because the person could not see everything an
// approval would cover.
func PromptCard(p domain.Prompt, requesterOnly bool) (c card, complete bool) {
	full := fullPromptCard(p, requesterOnly)
	if b, err := json.Marshal(full); err == nil && len(b) <= maxCardBytes {
		return full, true
	}
	return tooLargeCard(p), false
}

func fullPromptCard(p domain.Prompt, requesterOnly bool) card {
	var body []any
	var actions []any
	who := ""
	if requesterOnly && p.RequesterName != "" {
		who = fmt.Sprintf("Only %s can answer this.", p.RequesterName)
	}
	switch p.Kind {
	case domain.PendingToolApproval:
		body = append(body, textBlock("Approval needed", heading))
		intro := "The agent wants to run the following tool"
		if len(p.Tools) > 1 {
			intro += "s"
		}
		body = append(body, textBlock(intro+":"))
		if p.Hint != "" {
			body = append(body, textBlock("Agent's explanation:", subtle), textBlock(p.Hint))
		}
		if p.Subagent != "" {
			body = append(body, textBlock("Requested by sub-agent **"+p.Subagent+"**", subtle))
		}
		for _, t := range p.Tools {
			body = append(body, textBlock(t.Name, bold))
			if len(t.Args) > 0 {
				b, _ := json.MarshalIndent(t.Args, "", "  ")
				body = append(body, textBlock(string(b), mono))
			}
		}
		body = append(body, map[string]any{
			"type": "Input.Text", "id": "reason", "isMultiline": true, "maxLength": 500,
			"placeholder": "Reason (optional; sent to the agent if you reject)",
		})
		actions = []any{
			submit("Approve", "positive", p.Nonce, p.OwnerID, "approve"),
			submit("Reject", "destructive", p.Nonce, p.OwnerID, "reject"),
		}
	case domain.PendingAskUser:
		body = append(body, textBlock("The agent has a question", heading))
		if p.Subagent != "" {
			body = append(body, textBlock("Asked by sub-agent **"+p.Subagent+"**", subtle))
		}
		for i, q := range p.Questions {
			id := "q" + strconv.Itoa(i)
			body = append(body, textBlock(q.Text, bold))
			if len(q.Choices) > 0 {
				choices := make([]any, len(q.Choices))
				for j, c := range q.Choices {
					// Values are indexes, so commas in choice text cannot break multi-select parsing.
					choices[j] = map[string]any{"title": c, "value": strconv.Itoa(j)}
				}
				body = append(body, map[string]any{
					"type": "Input.ChoiceSet", "id": id, "style": "expanded",
					"isMultiSelect": q.Multiple, "choices": choices, "isRequired": true,
					"errorMessage": "Please choose an answer",
				})
			} else {
				body = append(body, map[string]any{
					"type": "Input.Text", "id": id, "isMultiline": true, "maxLength": 2000,
					"isRequired": true, "errorMessage": "Please answer this question",
				})
			}
		}
		actions = []any{submit("Send", "positive", p.Nonce, p.OwnerID, "answer")}
	}
	if who != "" {
		body = append(body, textBlock(who, subtle))
	}
	return newCard(body, actions)
}

func tooLargeCard(p domain.Prompt) card {
	switch p.Kind {
	case domain.PendingToolApproval:
		return newCard([]any{
			textBlock("Approval needed", heading),
			textBlock(fmt.Sprintf("The agent wants to run %d tool call(s), but the request is too large to show in Teams. "+
				"It can't be approved here: reject it, or review it in the agent's own interface.", len(p.Tools))),
		}, []any{submit("Reject", "destructive", p.Nonce, p.OwnerID, "reject")})
	default:
		return newCard([]any{
			textBlock("The agent has a question", heading),
			textBlock("The question is too large to show in Teams. Please answer it in the agent's own interface."),
		}, nil)
	}
}

// SummaryCard replaces an answered prompt so it cannot be submitted twice.
func SummaryCard(summary string) card {
	return newCard([]any{textBlock(summary)}, nil)
}
