package bridge

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/codentient/teams-a2a/internal/domain"
)

func (b *Bridge) run(ctx context.Context, log *slog.Logger, t domain.Turn, owner string, sess *domain.Session, msg *domain.Message, sink domain.Sink, prev *domain.Pending, onAccepted func()) error {
	r := newTurnRun(ctx, b, log, t, owner, sess, msg, sink, prev, onAccepted)
	defer r.cancel()
	r.consume()
	r.pollIfNeeded()
	fctx, fcancel := context.WithTimeout(context.WithoutCancel(r.ctx), 30*time.Second)
	defer fcancel()
	r.deliver(fctx)
	r.saveFinal(fctx)
	if b.o.ObserveTurn != nil {
		b.o.ObserveTurn(r.outcome, b.o.Now().Sub(r.start), r.firstOutput)
	}
	log.Info("turn finished", "outcome", r.outcome, "task", r.acc.taskID, "duration", b.o.Now().Sub(r.start).Round(time.Millisecond))
	return r.persistenceErr
}

func settled(s domain.TaskState) bool {
	return s.Terminal() || s == domain.TaskStateInputRequired || s == domain.TaskStateAuthRequired
}

func (b *Bridge) poll(ctx context.Context, t domain.Turn, acc *accumulator) error {
	ticker := b.tickerFor(b.o.PollInterval)
	defer ticker.Stop()
	var lastErr error
	for {
		task, err := b.o.Agent.GetTask(ctx, t.User, acc.taskID)
		if err == nil {
			acc.applyTask(task)
			if settled(acc.state) {
				return nil
			}
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			if lastErr != nil {
				return lastErr
			}
			return ctx.Err()
		case <-ticker.Chan():
		}
	}
}

func stateWord(s domain.TaskState) string {
	return strings.ToLower(strings.TrimPrefix(string(s), "TASK_STATE_"))
}
