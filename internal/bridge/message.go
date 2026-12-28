package bridge

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/codentient/teams-a2a/internal/domain"
)

const (
	// maxAnswerBytes caps the text of one answer (security review L2).
	maxAnswerBytes = 1 << 20
	// maxPartialOnError bounds the partial answer shown when a turn is stopped.
	maxPartialOnError = 20_000
	// partialEvery throttles how often the accumulated text is rendered for streaming.
	partialEvery = 200 * time.Millisecond
)

const incompleteNotice = "This request couldn't be shown in full here, so it can't be approved from Teams. " +
	"Reply **reject**, or review it in the agent's own interface."

// buildMessage decides what to send to the agent. A nil message with nil error means the
// turn was fully handled (for example by asking the user to use the card). onAccepted, if
// not nil, must run once the agent has accepted the message.
func (b *Bridge) buildMessage(ctx context.Context, t domain.Turn, sess *domain.Session, sink domain.Sink) (msg *domain.Message, onAccepted func(), err error) {
	p := sess.Pending
	if p != nil && p.Kind == domain.PendingToolApproval && b.o.Now().Sub(p.CreatedAt) > b.o.ApprovalTTL {
		return b.expireApproval(ctx, t, sess, sink)
	}
	if t.FormSubmission != nil {
		return b.fromFormSubmission(ctx, t, sess, sink)
	}
	if t.Submission != nil {
		if p != nil && p.Kind == domain.PendingFormInput {
			return nil, nil, sink.Notice(ctx, "That action doesn't match the active input form.")
		}
		return b.fromSubmission(ctx, t, sess, sink)
	}
	if p == nil {
		m := domain.NewMessage(domain.MessageRoleUser, domain.NewTextPart(t.Text))
		m.ContextID = sess.ContextID
		return m, nil, nil
	}
	if !b.mayAnswer(t, p) {
		return nil, nil, sink.Notice(ctx, "The agent is waiting for an answer from the person who started this request.")
	}
	switch p.Kind {
	case domain.PendingToolApproval:
		// Typed text can reject but never approve: "ok" typed for another reason, or a button
		// that makes the user send "approve", must not run a tool. Only the card's Approve
		// button, bound to the pending request's nonce, approves.
		switch strings.ToLower(strings.Trim(strings.TrimSpace(t.Text), ".!")) {
		case "reject", "rejected", "deny", "no", "n":
			return b.resolveApproval(ctx, t, sess, sink, false, "")
		}
		if p.Incomplete {
			return nil, nil, sink.Notice(ctx, incompleteNotice)
		}
		return nil, nil, sink.Notice(ctx, "The agent is waiting for your approval. Use the **Approve** button on the card, or reply **reject**.")
	case domain.PendingFormInput:
		if p.Form == nil {
			return nil, nil, sink.Notice(ctx, "That input form is no longer active.")
		}
		if !b.o.Now().Before(p.Form.ExpiresAt) {
			return nil, nil, sink.Notice(ctx, "That input form has expired. Use **/new** to start a new conversation.")
		}
		if p.Form.Collection == domain.InputCollectionText {
			return b.fromFormText(ctx, t, sess, sink)
		}
		return nil, nil, sink.Notice(ctx, "Please use the input form above to answer. Ordinary text will not continue this task.")
	case domain.PendingAskUser:
		if len(p.Questions) != 1 || p.Questions[0].Multiple {
			return nil, nil, sink.Notice(ctx, "Please answer the agent's questions on the card above.")
		}
		answer := strings.TrimSpace(t.Text)
		if choices := p.Questions[0].Choices; len(choices) > 0 {
			i := slices.IndexFunc(choices, func(c string) bool { return strings.EqualFold(c, answer) })
			if i < 0 {
				return nil, nil, sink.Notice(ctx, "Please pick one of the choices on the card above.")
			}
			answer = choices[i]
		}
		return b.resolveAnswers(ctx, t, sess, sink, [][]string{{answer}})
	default:
		m := domain.NewMessageForTask(domain.MessageRoleUser, domain.TaskInfo{
			TaskID: domain.TaskID(p.TaskID), ContextID: p.ContextID,
		}, domain.NewTextPart(t.Text))
		sess.Pending = nil
		return m, nil, nil
	}
}

func (b *Bridge) fromSubmission(ctx context.Context, t domain.Turn, sess *domain.Session, sink domain.Sink) (*domain.Message, func(), error) {
	meta, _ := t.Submission[SubmitKey].(map[string]any)
	nonce, _ := meta["nonce"].(string)
	action, _ := meta["action"].(string)
	p := sess.Pending
	if p == nil || nonce == "" || nonce != p.Nonce {
		return nil, nil, sink.Notice(ctx, "That request is no longer waiting for an answer.")
	}
	if !b.mayAnswer(t, p) {
		return nil, nil, sink.Notice(ctx, "Only the person who started this request can answer it.")
	}
	switch {
	case p.Kind == domain.PendingToolApproval && action == "approve" && p.Incomplete:
		return nil, nil, sink.Notice(ctx, incompleteNotice)
	case p.Kind == domain.PendingToolApproval && (action == "approve" || action == "reject"):
		reason, _ := t.Submission["reason"].(string)
		return b.resolveApproval(ctx, t, sess, sink, action == "approve", strings.TrimSpace(reason))
	case p.Kind == domain.PendingAskUser && action == "answer":
		answers := make([][]string, len(p.Questions))
		for i, q := range p.Questions {
			raw, _ := t.Submission[fmt.Sprintf("q%d", i)].(string)
			var vals []string
			if len(q.Choices) > 0 {
				// Cards submit choice indexes; anything else is rejected rather than forwarded.
				for _, v := range strings.Split(raw, ",") {
					v = strings.TrimSpace(v)
					if v == "" {
						continue
					}
					idx, err := strconv.Atoi(v)
					if err != nil || idx < 0 || idx >= len(q.Choices) {
						return nil, nil, sink.Notice(ctx, "That answer isn't one of the offered choices.")
					}
					vals = append(vals, q.Choices[idx])
				}
				if !q.Multiple && len(vals) > 1 {
					vals = vals[:1]
				}
			} else if v := strings.TrimSpace(raw); v != "" {
				vals = []string{v}
			}
			if len(vals) == 0 {
				return nil, nil, sink.Notice(ctx, "Please answer every question before submitting.")
			}
			answers[i] = vals
		}
		return b.resolveAnswers(ctx, t, sess, sink, answers)
	}
	return nil, nil, sink.Notice(ctx, "That action doesn't match what the agent is waiting for.")
}

func (b *Bridge) resolveApproval(ctx context.Context, t domain.Turn, sess *domain.Session, sink domain.Sink, approved bool, reason string) (*domain.Message, func(), error) {
	p := sess.Pending
	decision := "approved"
	if !approved {
		decision = "rejected"
	}
	b.audit("tool_approval", t, "decision", decision, "task", p.TaskID, "context", p.ContextID,
		"tools", strings.Join(p.Tools, ","), "requester", p.RequesterID, "reason", reason)
	text, summary := "Approved.", fmt.Sprintf("✅ **Approved** by %s", nameOr(t.User.Name))
	if !approved {
		text, summary = "Rejected.", fmt.Sprintf("❌ **Rejected** by %s", nameOr(t.User.Name))
		if reason != "" {
			text += " Reason: " + reason
			summary += ": " + reason
		}
	}
	m := domain.ToolApprovalMessage(p.TaskID, p.ContextID, p.ToolIDs, approved, reason, text)
	sess.Pending = nil
	return m, retire(ctx, sink, p.CardRef, summary+"\n\n"+toolList(p.Tools)), nil
}

// expireApproval rejects a tool approval request that was not answered within ApprovalTTL:
// whatever the answer, the tool does not run, the agent is told why and the card is retired.
func (b *Bridge) expireApproval(ctx context.Context, t domain.Turn, sess *domain.Session, sink domain.Sink) (*domain.Message, func(), error) {
	p := sess.Pending
	b.audit("tool_approval", t, "decision", "expired", "task", p.TaskID, "context", p.ContextID,
		"tools", strings.Join(p.Tools, ","), "requester", p.RequesterID, "ttl", b.o.ApprovalTTL)
	ttl := shortDuration(b.o.ApprovalTTL)
	reason := "the approval request expired after " + ttl + " without an answer"
	m := domain.ToolApprovalMessage(p.TaskID, p.ContextID, p.ToolIDs, false, reason, "Rejected. Reason: "+reason)
	sess.Pending = nil
	b.o.Logger.Info("tool approval expired", "task", p.TaskID, "ttl", b.o.ApprovalTTL)
	if err := sink.Notice(ctx, "The approval request expired after "+ttl+", so it was rejected. Ask the agent again if it is still needed."); err != nil {
		b.o.Logger.Warn("send expiry notice", "err", err)
	}
	return m, retire(ctx, sink, p.CardRef, "⌛ **Expired** after "+ttl+": not approved\n\n"+toolList(p.Tools)), nil
}

// shortDuration formats whole hours and minutes, for example "30m", "2h" or "1h30m".
func shortDuration(d time.Duration) string {
	d = d.Round(time.Minute)
	h, m := int(d/time.Hour), int(d%time.Hour/time.Minute)
	switch {
	case h == 0:
		return fmt.Sprintf("%dm", m)
	case m == 0:
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh%dm", h, m)
}

func (b *Bridge) resolveAnswers(ctx context.Context, t domain.Turn, sess *domain.Session, sink domain.Sink, answers [][]string) (*domain.Message, func(), error) {
	p := sess.Pending
	b.audit("ask_user_answer", t, "task", p.TaskID, "context", p.ContextID, "requester", p.RequesterID)
	var lines []string
	for i, q := range p.Questions {
		lines = append(lines, fmt.Sprintf("- %s **%s**", q.Text, strings.Join(answers[i], ", ")))
	}
	var flat []string
	for _, a := range answers {
		flat = append(flat, strings.Join(a, ", "))
	}
	m := domain.AskUserMessage(p.TaskID, p.ContextID, p.RequestID, answers, strings.Join(flat, "; "))
	sess.Pending = nil
	return m, retire(ctx, sink, p.CardRef, fmt.Sprintf("Answered by %s:\n\n%s", nameOr(t.User.Name), strings.Join(lines, "\n"))), nil
}

func retire(ctx context.Context, sink domain.Sink, ref, summary string) func() {
	return func() {
		if ref != "" {
			_ = sink.Retire(ctx, ref, summary)
		}
	}
}

// pause records a pending request and asks the user for input. HITL has already been decoded
// by the agent adapter; this package does not own its wire representation.
func (b *Bridge) pause(ctx context.Context, t domain.Turn, acc *accumulator, sink domain.Sink) *domain.Pending {
	p := &domain.Pending{
		Kind:          domain.PendingInput,
		TaskID:        acc.taskID,
		ContextID:     acc.contextID,
		Nonce:         b.newID(),
		RequesterID:   t.User.ID,
		RequesterName: t.User.Name,
		CreatedAt:     b.o.Now(),
	}
	var req *domain.HITL
	if acc.status != nil {
		req = acc.status.HITL
	}
	if !validPause(req) {
		question := acc.statusText()
		if question == "" {
			question = "The agent needs more information to continue."
		}
		if acc.state == domain.TaskStateAuthRequired {
			question = "🔐 " + question
		}
		_ = sink.Final(ctx, domain.Reply{Text: withPartial(acc.text(), question)})
		return p
	}

	// Close any open stream first, so the card appears below the partial answer.
	if partial := acc.text(); partial != "" {
		_ = sink.Final(ctx, domain.Reply{Text: partial})
	} else {
		_ = sink.Final(ctx, domain.Reply{})
	}
	prompt := domain.Prompt{Nonce: p.Nonce, Hint: req.Hint, RequesterName: t.User.Name, OwnerID: t.User.ID}
	if req.Nested != nil {
		prompt.Subagent = req.Nested.SubagentName
	}
	switch req.Type {
	case domain.HITLToolApprovalRequest:
		p.Kind = domain.PendingToolApproval
		prompt.Kind = domain.PendingToolApproval
		for _, tool := range req.ToolsForDecision() {
			p.ToolIDs = append(p.ToolIDs, tool.ID)
			p.Tools = append(p.Tools, tool.Name)
			prompt.Tools = append(prompt.Tools, domain.PromptTool{Name: tool.Name, Args: tool.Args})
		}
	case domain.HITLAskUserRequest:
		p.Kind = domain.PendingAskUser
		prompt.Kind = domain.PendingAskUser
		p.RequestID = req.ID
		for _, q := range req.Questions {
			sq := domain.Question{Text: q.Question, Choices: q.Choices, Multiple: q.Multiple}
			p.Questions = append(p.Questions, sq)
		}
		prompt.Questions = p.Questions
	}
	ref, complete, err := sink.Prompt(ctx, prompt)
	if err != nil {
		b.o.Logger.Error("send prompt card", "err", err)
	}
	p.CardRef = ref
	// If the card failed or could not show everything, the person never saw the full request.
	p.Incomplete = err != nil || !complete
	return p
}

func validPause(req *domain.HITL) bool {
	if req == nil {
		return false
	}
	switch req.Type {
	case domain.HITLToolApprovalRequest:
		return len(req.ToolsForDecision()) > 0
	case domain.HITLAskUserRequest:
		return req.ID != "" && len(req.Questions) > 0
	default:
		return false
	}
}

func toolList(tools []string) string {
	if len(tools) == 0 {
		return ""
	}
	return "Tools: `" + strings.Join(tools, "`, `") + "`"
}
