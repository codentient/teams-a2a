package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/codentient/teams-a2a/internal/domain"
	"github.com/codentient/teams-a2a/internal/store"
)

// turnRun holds the state of one agent turn so stream consumption, outcome
// delivery, and session persistence stay separate and deterministic.
type turnRun struct {
	bridge  *Bridge
	ctx     context.Context
	cancel  context.CancelFunc
	log     *slog.Logger
	turn    domain.Turn
	owner   string
	session *domain.Session
	message *domain.Message
	sink    domain.Sink

	previous   *domain.Pending
	onAccepted func()
	start      time.Time
	acc        *accumulator

	// formClaim is the persisted claim for a structured continuation. A claimed
	// form is never restored after an uncertain stream outcome.
	formClaim        *domain.Pending
	formAccepted     bool
	formPauseHandled bool

	accepted       bool
	streamErr      error
	persistenceErr error
	pending        *domain.Pending
	restorePending bool
	savedRunning   bool
	tooLong        bool
	firstOutput    time.Duration
	firstOutputSet bool
	lastPartial    time.Time
	outcome        string
}

func newTurnRun(ctx context.Context, b *Bridge, log *slog.Logger, t domain.Turn, owner string, sess *domain.Session, msg *domain.Message, sink domain.Sink, prev *domain.Pending, onAccepted func()) *turnRun {
	start := b.o.Now()
	ctx, cancel := context.WithTimeout(ctx, b.o.TurnTimeout)
	r := &turnRun{
		bridge: b, ctx: ctx, cancel: cancel, log: log, turn: t, owner: owner,
		session: sess, message: msg, sink: sink, previous: prev, onAccepted: onAccepted,
		start: start, acc: newAccumulator(), lastPartial: start.Add(-partialEvery),
	}
	if msg != nil && msg.InputFormAnswer != nil && prev != nil && prev.Kind == domain.PendingFormInput && prev.Form != nil {
		r.formClaim = cloneFormPending(prev)
		prior := onAccepted
		r.onAccepted = func() {
			r.formAccepted = true
			if err := r.clearFormClaim(); err != nil {
				r.persistenceErr = fmt.Errorf("clear claimed form: %w", err)
				r.streamErr = r.persistenceErr
				r.cancel()
			}
			if prior != nil {
				prior()
			}
		}
	}
	return r
}

func (r *turnRun) consume() {
	b := r.bridge
	for ev, err := range b.o.Agent.Stream(r.ctx, r.turn.User, r.message) {
		if err != nil {
			r.streamErr = err
			break
		}
		u := r.acc.apply(ev)
		r.accepted = true
		if r.onAccepted != nil {
			r.onAccepted()
			r.onAccepted = nil
		}
		if r.persistenceErr != nil {
			break
		}
		if !r.savedRunning && r.acc.taskID != "" {
			err := b.withStateLock(r.ctx, r.turn.SessionKey, "state:"+r.owner, func() error {
				r.session.RunningTaskID = r.acc.taskID
				r.session.RunningBy, r.session.RunningByName = r.turn.User.ID, r.turn.User.Name
				if r.acc.contextID != "" {
					r.session.ContextID = r.acc.contextID
				}
				return b.o.Sessions.PutSession(r.ctx, r.turn.SessionKey, r.session)
			})
			if err != nil {
				r.persistenceErr = fmt.Errorf("save running task: %w", err)
				r.streamErr = r.persistenceErr
				r.cancel()
				break
			}
			r.savedRunning = true
		}
		if b.o.ShowToolActivity {
			for _, p := range u.progress {
				r.sink.Progress(p)
			}
		}
		if r.acc.size > maxAnswerBytes {
			r.tooLong = true
			break
		}
		if u.textChanged {
			now := b.o.Now()
			if !r.firstOutputSet {
				r.firstOutput = now.Sub(r.start)
				r.firstOutputSet = true
			}
			// Rendering the whole answer per chunk would be quadratic; the sink sends updates
			// at most every StreamInterval anyway, and Final always carries the full text.
			if now.Sub(r.lastPartial) >= partialEvery {
				r.sink.Partial(r.acc.text())
				r.lastPartial = now
			}
		}
	}
}

func (r *turnRun) pollIfNeeded() {
	// Polling a claimed continuation can turn an uncertain delivery into a second
	// pause or a replay. The claim remains authoritative instead.
	if r.formClaim != nil {
		return
	}
	if r.streamErr != nil && r.persistenceErr == nil && r.acc.taskID != "" && r.ctx.Err() == nil && !settled(r.acc.state) {
		r.log.Warn("stream interrupted, polling task", "err", r.streamErr, "task", r.acc.taskID)
		r.streamErr = r.bridge.poll(r.ctx, r.turn, r.acc)
	}
}

func (r *turnRun) deliver(fctx context.Context) {
	b := r.bridge
	r.outcome = "completed"
	switch {
	case r.persistenceErr != nil:
		r.outcome = "persistence_error"
		if r.acc.taskID != "" {
			_ = b.o.Agent.Cancel(fctx, r.turn.User, r.acc.taskID)
		}
		r.log.Error("save running session", "err", r.persistenceErr)
		if r.formClaim != nil && !r.formAccepted {
			_ = r.sink.Notice(fctx, formDeliveryUnknownNotice)
		} else {
			_ = r.sink.Notice(fctx, "I couldn't save the conversation state. Please try again.")
		}
	case r.tooLong:
		r.outcome = "too_long"
		if r.acc.taskID != "" {
			_ = b.o.Agent.Cancel(fctx, r.turn.User, r.acc.taskID)
		}
		r.log.Warn("agent answer exceeded the size limit; stopped", "bytes", r.acc.size, "task", r.acc.taskID)
		note := "✂️ The agent's answer was too long (over 1 MB), so I stopped it. Please ask for something more specific."
		if r.formClaim != nil && !r.formAccepted {
			note = formDeliveryUnknownNotice
		}
		_ = r.sink.Final(fctx, domain.Reply{IsError: true, Text: withPartial(truncate(r.acc.text(), maxPartialOnError), note)})
	case errors.Is(r.ctx.Err(), context.DeadlineExceeded):
		r.outcome = "timeout"
		if r.acc.taskID != "" {
			_ = b.o.Agent.Cancel(fctx, r.turn.User, r.acc.taskID)
		}
		note := "⏱️ The agent took too long to answer, so I stopped waiting. Please try again or ask for something smaller."
		if r.formClaim != nil && !r.formAccepted {
			note = formDeliveryUnknownNotice
		}
		_ = r.sink.Final(fctx, domain.Reply{IsError: true, Text: withPartial(r.acc.text(), note)})
	case r.streamErr != nil:
		r.outcome = "error"
		if !r.accepted && r.formClaim == nil {
			// The agent never saw the message: keep any pending request open for a retry.
			// Claimed forms are deliberately not restored after an uncertain outcome.
			r.restorePending = true
		}
		ref := b.referenceID()
		r.log.Error("agent call failed", "err", r.streamErr, "ref", ref, "task", r.acc.taskID)
		note := fmt.Sprintf("⚠️ I couldn't get an answer from the agent. Please try again. (ref `%s`)", ref)
		if r.formClaim != nil && !r.formAccepted {
			note = formDeliveryUnknownNotice
		}
		_ = r.sink.Final(fctx, domain.Reply{IsError: true, Text: withPartial(r.acc.text(), note)})
	case r.acc.state == domain.TaskStateInputRequired || r.acc.state == domain.TaskStateAuthRequired:
		r.outcome = "input_required"
		if r.formPauseRequested() {
			r.pauseForm(fctx)
		} else {
			r.pending = b.pause(fctx, r.turn, r.acc, r.sink)
		}
	case r.acc.state == domain.TaskStateFailed || r.acc.state == domain.TaskStateRejected:
		r.outcome = "failed"
		// The agent's status text can carry stack traces or internal hostnames: log it under a
		// reference and show the user only the reference (security review L6).
		ref := b.referenceID()
		r.log.Warn("agent reported failure", "state", stateWord(r.acc.state), "detail", truncate(r.acc.statusText(), 2000), "ref", ref, "task", r.acc.taskID)
		_ = r.sink.Final(fctx, domain.Reply{IsError: true, Text: withPartial(r.acc.text(),
			fmt.Sprintf("⚠️ The agent couldn't complete this request (%s). Please try again, or quote ref `%s` when asking for help.", stateWord(r.acc.state), ref))})
	case r.acc.state == domain.TaskStateCanceled:
		r.outcome = "canceled"
		_ = r.sink.Final(fctx, domain.Reply{Text: withPartial(r.acc.text(), "_The request was cancelled._")})
	case r.formClaim != nil && !r.formAccepted:
		r.outcome = "delivery_unknown"
		_ = r.sink.Final(fctx, domain.Reply{IsError: true, Text: withPartial(r.acc.text(), formDeliveryUnknownNotice)})
	default:
		reply := r.acc.reply()
		if strings.TrimSpace(reply.Text) == "" && len(reply.Cards) == 0 && len(reply.Images) == 0 {
			reply.Text = "_The agent finished without a text answer._"
		}
		if err := r.sink.Final(fctx, reply); err != nil {
			r.outcome = "delivery_error"
			r.log.Error("deliver final answer", "err", err)
		}
	}
}

func (r *turnRun) saveFinal(fctx context.Context) {
	b := r.bridge
	if r.persistenceErr != nil || r.formPauseHandled {
		return
	}
	if r.formClaim != nil {
		r.saveFormContinuation(fctx)
		return
	}
	err := b.withStateLock(fctx, r.turn.SessionKey, "state:"+r.owner, func() error {
		if r.restorePending {
			r.session.Pending = r.previous
		}
		if r.pending != nil {
			r.session.Pending = r.pending
		}
		r.session.RunningTaskID, r.session.RunningBy, r.session.RunningByName = "", "", ""
		if r.acc.contextID != "" {
			r.session.ContextID = r.acc.contextID
		}
		return b.o.Sessions.PutSession(fctx, r.turn.SessionKey, r.session)
	})
	if err != nil {
		r.persistenceErr = fmt.Errorf("save session: %w", err)
		r.outcome = "persistence_error"
		if errors.Is(err, store.ErrSessionConflict) {
			r.log.Error("session compare-and-swap conflict", "err", err)
		} else {
			r.log.Error("save session", "err", err)
		}
		_ = r.sink.Notice(fctx, "I couldn't save the conversation state. Please try again.")
	}
}
