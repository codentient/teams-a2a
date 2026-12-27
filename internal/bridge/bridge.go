// Package bridge runs one chat turn against an agent. It is channel agnostic: a channel
// adapter turns inbound traffic into a domain.Turn and renders output through a domain.Sink.
package bridge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/codentient/teams-a2a/internal/domain"
	"github.com/codentient/teams-a2a/internal/store"
)

// SubmitKey marks card submissions that belong to the gateway.
const SubmitKey = "teamsA2A"

const helpText = "I relay your messages to an AI agent.\n\n" +
	"- **/new**: start a fresh conversation with the agent\n" +
	"- **/cancel**: stop the request that is currently running\n" +
	"- **/help**: show this message"

// Options configures the application layer. Sessions and Locks are deliberately narrow
// ports; protocol conversion belongs to the agent and channel adapters.
type Options struct {
	Sessions         store.SessionRepository
	Locks            store.TurnLock
	Agent            domain.AgentAPI
	TurnTimeout      time.Duration
	ShowToolActivity bool
	ApprovalPolicy   string // "requester" or "anyone"
	// ApprovalTTL is how long a tool approval request can be answered (default 30m). After
	// that, any answer rejects it.
	ApprovalTTL time.Duration
	// Now returns the current time (default time.Now); tests replace it.
	Now func() time.Time
	// NewID generates opaque ownership, nonce, and reference IDs. The default uses
	// cryptographically secure randomness.
	NewID           func() string
	ForwardMetadata bool
	PollInterval    time.Duration
	Logger          *slog.Logger
	// ObserveTurn, if set, receives the outcome and duration of every turn.
	ObserveTurn func(outcome string, total, firstOutput time.Duration)
}

type ticker interface {
	Chan() <-chan time.Time
	Stop()
}

type realTicker struct{ *time.Ticker }

func (t realTicker) Chan() <-chan time.Time { return t.Ticker.C }

type Bridge struct {
	o         Options
	newTicker func(time.Duration) ticker
}

func New(o Options) *Bridge {
	if o.PollInterval <= 0 {
		o.PollInterval = 2 * time.Second
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.ApprovalTTL <= 0 {
		o.ApprovalTTL = 30 * time.Minute
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.NewID == nil {
		o.NewID = secureID
	}
	return &Bridge{
		o: o,
		newTicker: func(d time.Duration) ticker {
			return realTicker{time.NewTicker(d)}
		},
	}
}

func secureID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (b *Bridge) newID() string { return b.o.NewID() }

func (b *Bridge) tickerFor(d time.Duration) ticker {
	if b.newTicker != nil {
		return b.newTicker(d)
	}
	return realTicker{time.NewTicker(d)}
}

func (b *Bridge) referenceID() string {
	id := b.newID()
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func lockKey(sessionKey string) string { return "turn:" + sessionKey }

// Handle runs one turn to completion. Errors are reported to the user through the sink;
// the returned error is for logging and callers that need persistence failures.
func (b *Bridge) Handle(ctx context.Context, t domain.Turn, sink domain.Sink) error {
	ctx = withSinkInputOffer(ctx, sink)
	log := b.o.Logger.With("session", short(t.SessionKey))

	cmd := strings.ToLower(strings.TrimSpace(t.Text))
	formCallback := t.FormSubmission != nil
	if !formCallback && t.Submission == nil && (cmd == "/help" || cmd == "help") {
		return sink.Notice(ctx, helpText)
	}
	// Cancellation uses the short session-state lock rather than the execution turn lock.
	// The running turn may still own the turn lock while /cancel reads, authorizes, and
	// cancels the agent task.
	if !formCallback && t.Submission == nil && cmd == "/cancel" {
		return b.cancel(ctx, t, sink)
	}

	owner := b.newID()
	ok, err := b.o.Locks.Acquire(ctx, lockKey(t.SessionKey), owner, b.o.TurnTimeout+time.Minute)
	if err != nil {
		_ = sink.Notice(ctx, "Sorry, I can't process messages right now. Please try again shortly.")
		return fmt.Errorf("acquire turn lock: %w", err)
	}
	if !ok {
		return sink.Notice(ctx, "I'm still working on your previous message. Send **/cancel** to stop it.")
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = b.o.Locks.Release(rctx, lockKey(t.SessionKey), owner)
	}()

	sess, prev, msg, onAccepted, handled, err := b.prepare(ctx, t, sink, owner)
	if err != nil || handled || msg == nil {
		return err
	}
	if b.o.ForwardMetadata && len(t.Metadata) > 0 {
		if msg.Metadata == nil {
			msg.Metadata = map[string]any{}
		}
		for k, v := range t.Metadata {
			msg.Metadata[k] = v
		}
	}
	return b.run(ctx, log, t, owner, sess, msg, sink, prev, onAccepted)
}

// prepare serializes session reads and message decisions with cancellation. It releases
// the state lock before running the agent, so an active stream never blocks /cancel.
func (b *Bridge) prepare(ctx context.Context, t domain.Turn, sink domain.Sink, owner string) (
	sess *domain.Session, prev *domain.Pending, msg *domain.Message, onAccepted func(), handled bool, err error,
) {
	err = b.withStateLock(ctx, t.SessionKey, "state:"+owner, func() error {
		var getErr error
		sess, getErr = b.o.Sessions.GetSession(ctx, t.SessionKey)
		if getErr != nil {
			_ = sink.Notice(ctx, "Sorry, I can't process messages right now. Please try again shortly.")
			return fmt.Errorf("load session: %w", getErr)
		}
		if sess == nil {
			sess = &domain.Session{}
		}

		cmd := strings.ToLower(strings.TrimSpace(t.Text))
		if t.FormSubmission == nil && t.Submission == nil && (cmd == "/new" || cmd == "/reset") {
			if owner := b.otherOwner(t, sess); owner != "" {
				return sink.Notice(ctx, "Only "+owner+" can start a new conversation while their request is open.")
			}
			discarded := ""
			if sess.Pending != nil {
				discarded = sess.Pending.TaskID
			}
			b.audit("new_conversation", t, "context", sess.ContextID, "discardedTask", discarded)
			if ref := pendingCardRef(sess.Pending); ref != "" {
				_ = sink.Retire(ctx, ref, "_This request was abandoned when a new conversation started._")
			}
			if err := b.o.Sessions.DeleteSession(ctx, t.SessionKey); err != nil {
				return err
			}
			handled = true
			return sink.Notice(ctx, "Started a new conversation. The agent won't remember earlier messages.")
		}

		prev = sess.Pending
		msg, onAccepted, err = b.buildMessage(ctx, t, sess, sink)
		return err
	})
	return sess, prev, msg, onAccepted, handled, err
}

func (b *Bridge) cancel(ctx context.Context, t domain.Turn, sink domain.Sink) error {
	return b.withStateLock(ctx, t.SessionKey, "cancel:"+b.newID(), func() error {
		sess, err := b.o.Sessions.GetSession(ctx, t.SessionKey)
		if err != nil {
			return err
		}
		if sess == nil {
			return sink.Notice(ctx, "There's nothing running to cancel.")
		}
		if b.formOtherOwner(t, sess) {
			return sink.Notice(ctx, "Only "+nameOr(sess.Pending.RequesterName)+" can cancel this form request.")
		}
		if b.o.ApprovalPolicy == "requester" && sess.RunningBy != "" && sess.RunningBy != t.User.ID {
			return sink.Notice(ctx, "Only "+nameOr(sess.RunningByName)+" can cancel the request they started.")
		}
		form := sess.Pending != nil && sess.Pending.Kind == domain.PendingFormInput
		taskID := sess.RunningTaskID
		if taskID == "" && form {
			taskID = sess.Pending.TaskID
		}
		if taskID == "" {
			return sink.Notice(ctx, "There's nothing running to cancel.")
		}
		b.audit("cancel", t, "task", taskID, "context", sess.ContextID, "startedBy", sess.RunningBy)
		if err := b.o.Agent.Cancel(ctx, t.User, taskID); err != nil {
			_ = sink.Notice(ctx, "I couldn't cancel the running request.")
			return fmt.Errorf("cancel task: %w", err)
		}
		if form {
			// A cancelled paused task must not leave an actionable form behind.
			// The state lock makes this write revision-checked against the session
			// read above; a conflict is never overwritten with stale state.
			cardRef := pendingCardRef(sess.Pending)
			sess.Pending = nil
			sess.RunningTaskID, sess.RunningBy, sess.RunningByName = "", "", ""
			if err := b.o.Sessions.PutSession(ctx, t.SessionKey, sess); err != nil {
				_ = sink.Notice(ctx, "The request was cancelled, but I couldn't save the conversation state.")
				return fmt.Errorf("save cancelled form: %w", err)
			}
			if cardRef != "" {
				_ = sink.Retire(ctx, cardRef, "_This request was cancelled._")
			}
		}
		return sink.Notice(ctx, "Cancelling the running request…")
	})
}

// audit records a human decision that changes what the agent does (security review L5): HITL
// approvals, rejections, expiries and answers, /cancel and /new. Ship these log events, which
// carry audit=true, to tamper-resistant storage.
func (b *Bridge) audit(event string, t domain.Turn, attrs ...any) {
	b.o.Logger.Info("audit", append([]any{
		"audit", true, "event", event, "user", t.User.ID, "userName", t.User.Name, "tenant", t.User.TenantID,
	}, attrs...)...)
}

// otherOwner returns the name of another user whose open request in this session /new would
// discard, or "" when /new is allowed. With approvalPolicy requester, a member of a shared chat
// cannot wipe someone else's pending approval or running task. A pending request older than
// ApprovalTTL no longer protects the chat, so an unanswered question cannot lock it.
func (b *Bridge) otherOwner(t domain.Turn, sess *domain.Session) string {
	if sess != nil && b.formOtherOwner(t, sess) {
		if p := sess.Pending; p != nil {
			return nameOr(p.RequesterName)
		}
	}
	if b.o.ApprovalPolicy != "requester" {
		return ""
	}
	if sess.RunningTaskID != "" && sess.RunningBy != "" && sess.RunningBy != t.User.ID {
		return nameOr(sess.RunningByName)
	}
	if p := sess.Pending; p != nil && p.RequesterID != "" && p.RequesterID != t.User.ID &&
		b.o.Now().Sub(p.CreatedAt) <= b.o.ApprovalTTL {
		return nameOr(p.RequesterName)
	}
	return ""
}

func (b *Bridge) mayAnswer(t domain.Turn, p *domain.Pending) bool {
	if p != nil && p.Kind == domain.PendingFormInput {
		return p.RequesterID != "" && p.RequesterID == t.User.ID
	}
	return b.o.ApprovalPolicy == "anyone" || p.RequesterID == "" || p.RequesterID == t.User.ID
}

// formOtherOwner reports whether an open form belongs to somebody else. Forms
// always use their stored requester, independently of the kagent approval policy.
func (b *Bridge) formOtherOwner(t domain.Turn, sess *domain.Session) bool {
	if sess == nil || sess.Pending == nil || sess.Pending.Kind != domain.PendingFormInput {
		return false
	}
	p := sess.Pending
	if p.RequesterID != "" && p.RequesterID == t.User.ID {
		return false
	}
	// A malformed form fails closed rather than becoming a way for another chat
	// member to discard it. A normally expired form no longer protects the chat.
	return p.Form == nil || p.Form.ExpiresAt.IsZero() || b.o.Now().Before(p.Form.ExpiresAt)
}

func nameOr(n string) string {
	if n == "" {
		return "a user"
	}
	return n
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func withPartial(partial, note string) string {
	if strings.TrimSpace(partial) == "" {
		return note
	}
	return partial + "\n\n" + note
}
