package bridge

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/codentient/teams-a2a/internal/domain"
	"github.com/codentient/teams-a2a/internal/store"
)

const (
	formPendingTTL = 30 * time.Minute

	formDeliveryUnknownNotice = "I couldn't confirm whether your form answer was delivered. " +
		"Use **/new** to start a new conversation; I won't automatically replay the answer."
	formUnavailableNotice = "I couldn't collect the requested input here. " +
		"The paused task was cancelled; use **/new** to start again."
)

// These interfaces are intentionally optional. Adding them to domain.Sink would
// break existing channel fakes and adapters which only implement HITL prompts.
type formPromptSink interface {
	FormPrompt(ctx context.Context, form *domain.PendingForm) (ref string, complete bool, err error)
}

type inputProfileSink interface {
	InputProfile() *domain.InputOffer
}

func withSinkInputOffer(ctx context.Context, sink domain.Sink) context.Context {
	provider, ok := sink.(inputProfileSink)
	if !ok {
		return ctx
	}
	if offer := provider.InputProfile(); offer != nil {
		return domain.ContextWithInputOffer(ctx, offer)
	}
	return ctx
}

func cloneFormRequest(req *domain.InputFormRequest) *domain.InputFormRequest {
	if req == nil {
		return nil
	}
	out := *req
	out.Fields = make([]domain.InputFormField, len(req.Fields))
	for i, field := range req.Fields {
		out.Fields[i] = field
		out.Fields[i].Choices = make([]domain.InputFormChoice, len(field.Choices))
		copy(out.Fields[i].Choices, field.Choices)
	}
	return &out
}

func cloneFormPending(p *domain.Pending) *domain.Pending {
	if p == nil {
		return nil
	}
	out := *p
	out.ToolIDs = append([]string(nil), p.ToolIDs...)
	out.Tools = append([]string(nil), p.Tools...)
	out.Questions = append([]domain.Question(nil), p.Questions...)
	if p.Form != nil {
		form := *p.Form
		form.Request = *cloneFormRequest(&p.Form.Request)
		out.Form = &form
	}
	return &out
}

func newFormToken() (string, error) {
	// A form token is an authorization credential, not a display reference. Use
	// 256 bits of cryptographic randomness rather than the injectable ID generator.
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func sameFormToken(a, b string) bool {
	if a == "" || b == "" || len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (r *turnRun) formPauseRequested() bool {
	if r.acc == nil || r.acc.status == nil || r.acc.state != domain.TaskStateInputRequired {
		return false
	}
	status := r.acc.status
	// A valid kagent HITL request always retains precedence over a general form.
	if validPause(status.HITL) || !status.InputFormNegotiated {
		return false
	}
	// A negotiated pause with neither a request nor an invalid marker is an
	// ordinary INPUT_REQUIRED pause, not a malformed form.
	return status.InputForm != nil || status.InputFormInvalid
}

func (r *turnRun) formTaskInfo() (string, string) {
	taskID, contextID := r.acc.taskID, r.acc.contextID
	if r.acc.status != nil {
		if taskID == "" {
			taskID = string(r.acc.status.TaskID)
		}
		if contextID == "" {
			contextID = r.acc.status.ContextID
		}
	}
	return taskID, contextID
}

func validateFormDefinition(req *domain.InputFormRequest, offer *domain.InputOffer) error {
	if req == nil {
		return errors.New("input form request is missing")
	}
	if offer == nil {
		return errors.New("input offer is missing")
	}
	if err := domain.ValidateInputFormRequest(req, offer); err != nil {
		return err
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("encode input form request: %w", err)
	}
	if len(raw) > offer.MaxDefinitionBytes {
		return errors.New("input form request exceeds definition limit")
	}
	return nil
}

func (b *Bridge) makeFormPending(t domain.Turn, taskID, contextID string, req *domain.InputFormRequest, offer *domain.InputOffer, collection string) (*domain.Pending, error) {
	if t.User.ID == "" || taskID == "" || contextID == "" {
		return nil, errors.New("form task, context, and requester are required")
	}
	token, err := newFormToken()
	if err != nil {
		return nil, fmt.Errorf("generate form token: %w", err)
	}
	now := b.o.Now()
	form := &domain.PendingForm{
		Token:        token,
		Request:      *cloneFormRequest(req),
		TaskID:       taskID,
		ContextID:    contextID,
		RequesterID:  t.User.ID,
		ExpiresAt:    now.Add(formPendingTTL),
		Collection:   collection,
		MaxTextBytes: offer.MaxTextBytes,
	}
	return &domain.Pending{
		Kind:          domain.PendingFormInput,
		TaskID:        taskID,
		ContextID:     contextID,
		RequestID:     req.ID,
		Nonce:         token,
		RequesterID:   t.User.ID,
		RequesterName: t.User.Name,
		CreatedAt:     now,
		Form:          form,
	}, nil
}

func sessionAtRevision(sess *domain.Session, revision uint64) bool {
	if sess == nil {
		return revision == 0
	}
	return sess.Revision == revision
}

// persistFormPause commits the final running/pending state before any form
// prompt is exposed. The expected revision prevents a stale publishing turn
// from replacing a newer session state.
func (r *turnRun) persistFormPause(ctx context.Context, p *domain.Pending) error {
	b := r.bridge
	expected := r.session.Revision
	return b.withStateLock(ctx, r.turn.SessionKey, "state:"+r.owner, func() error {
		current, err := b.o.Sessions.GetSession(ctx, r.turn.SessionKey)
		if err != nil {
			return err
		}
		if !sessionAtRevision(current, expected) {
			return store.ErrSessionConflict
		}
		if current == nil {
			current = &domain.Session{}
		}
		next := *current
		next.Pending = p
		next.RunningTaskID, next.RunningBy, next.RunningByName = "", "", ""
		if _, contextID := r.formTaskInfo(); contextID != "" {
			next.ContextID = contextID
		}
		if err := b.o.Sessions.PutSession(ctx, r.turn.SessionKey, &next); err != nil {
			return err
		}
		r.session = &next
		return nil
	})
}

var (
	errFormNotCurrent = errors.New("form is no longer current")
	errFormClaimed    = errors.New("form is already claimed")
)

func pendingFormToken(p *domain.Pending) string {
	if p == nil || p.Kind != domain.PendingFormInput || p.Form == nil {
		return ""
	}
	return p.Form.Token
}

func pendingCardRef(p *domain.Pending) string {
	if p == nil {
		return ""
	}
	if p.CardRef != "" {
		return p.CardRef
	}
	if p.Form != nil {
		return p.Form.CardRef
	}
	return ""
}

func formMatches(current, expected *domain.Pending) bool {
	if current == nil || expected == nil || current.Kind != domain.PendingFormInput || current.Form == nil || expected.Form == nil {
		return false
	}
	return sameFormToken(current.Form.Token, expected.Form.Token) &&
		current.TaskID == expected.TaskID && current.ContextID == expected.ContextID &&
		current.RequesterID == expected.RequesterID && current.Form.TaskID == expected.TaskID &&
		current.Form.ContextID == expected.ContextID && current.Form.RequesterID == expected.RequesterID
}

// updateFormDelivery changes only the delivery metadata of the same persisted
// token. It never authorizes a submission and never overwrites a claim.
func (r *turnRun) updateFormDelivery(ctx context.Context, p *domain.Pending, collection, ref string) error {
	b := r.bridge
	return b.withStateLock(ctx, r.turn.SessionKey, "state:"+r.owner, func() error {
		current, err := b.o.Sessions.GetSession(ctx, r.turn.SessionKey)
		if err != nil {
			return err
		}
		if !formMatches(current.Pending, p) {
			return errFormNotCurrent
		}
		if current.Pending.Form.Claimed {
			return errFormClaimed
		}
		if !b.o.Now().Before(current.Pending.Form.ExpiresAt) {
			return errFormNotCurrent
		}
		next := *current
		nextPending := cloneFormPending(current.Pending)
		nextPending.Form.Collection = collection
		if ref != "" {
			nextPending.Form.CardRef = ref
			nextPending.CardRef = ref
		}
		next.Pending = nextPending
		if err := b.o.Sessions.PutSession(ctx, r.turn.SessionKey, &next); err != nil {
			return err
		}
		r.session = &next
		p.Form.Collection = collection
		if ref != "" {
			p.Form.CardRef = ref
			p.CardRef = ref
		}
		return nil
	})
}

func (r *turnRun) invalidateForm(ctx context.Context, p *domain.Pending) error {
	b := r.bridge
	return b.withStateLock(ctx, r.turn.SessionKey, "state:"+r.owner, func() error {
		current, err := b.o.Sessions.GetSession(ctx, r.turn.SessionKey)
		if err != nil {
			return err
		}
		if current == nil || !formMatches(current.Pending, p) {
			return errFormNotCurrent
		}
		if current.Pending.Form.Claimed {
			return errFormClaimed
		}
		next := *current
		next.Pending = nil
		if next.RunningTaskID == r.acc.taskID {
			next.RunningTaskID, next.RunningBy, next.RunningByName = "", "", ""
		}
		if err := b.o.Sessions.PutSession(ctx, r.turn.SessionKey, &next); err != nil {
			return err
		}
		r.session = &next
		return nil
	})
}

func (r *turnRun) closeFormStream(ctx context.Context) error {
	if partial := r.acc.text(); partial != "" {
		return r.sink.Final(ctx, domain.Reply{Text: partial})
	}
	return r.sink.Final(ctx, domain.Reply{})
}

func (r *turnRun) finishFormFailure(ctx context.Context, p *domain.Pending) {
	if p != nil {
		err := r.invalidateForm(ctx, p)
		if errors.Is(err, errFormClaimed) {
			// A submission won while an ambiguous native prompt was being
			// resolved. Let that claimant finish; do not cancel its task.
			return
		}
		if err != nil && !errors.Is(err, errFormNotCurrent) && r.persistenceErr == nil {
			r.persistenceErr = fmt.Errorf("invalidate form: %w", err)
		}
	}
	if r.persistenceErr == nil {
		r.outcome = "form_unavailable"
	} else {
		r.outcome = "persistence_error"
	}
	_ = r.sink.Notice(ctx, formUnavailableNotice)
	if taskID, _ := r.formTaskInfo(); taskID != "" {
		_ = r.bridge.o.Agent.Cancel(ctx, r.turn.User, taskID)
	}
}

func (r *turnRun) abortFormBeforePrompt(ctx context.Context) {
	// There is no actionable prompt on this path. Commit the cleared state so
	// the normal end-of-turn save cannot resurrect an older pending request.
	if err := r.persistFormPause(ctx, nil); err != nil {
		r.persistenceErr = fmt.Errorf("save form pause: %w", err)
	}
	r.finishFormFailure(ctx, nil)
}

func formNoticeLabel(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.NewReplacer(
		"\\", "\\\\", "*", "\\*", "_", "\\_", "[", "\\[", "]", "\\]", "`", "\\`",
	).Replace(s)
}

func formFallbackNotice(req *domain.InputFormRequest, maxTextBytes int) string {
	if req == nil || len(req.Fields) != 1 {
		return "Reply with the requested form answer."
	}
	field := req.Fields[0]
	if field.Type == domain.InputControlSingleChoice {
		var b strings.Builder
		b.WriteString("Reply with one choice number:\n")
		for i, choice := range field.Choices {
			fmt.Fprintf(&b, "%d. %s\n", i+1, formNoticeLabel(choice.Label))
		}
		return strings.TrimSpace(b.String())
	}
	return fmt.Sprintf("Reply with your answer for **%s** (up to %d bytes).", formNoticeLabel(field.Label), maxTextBytes)
}

func (r *turnRun) pauseForm(ctx context.Context) {
	r.formPauseHandled = true
	if err := r.closeFormStream(ctx); err != nil {
		r.abortFormBeforePrompt(ctx)
		return
	}

	status := r.acc.status
	req := status.InputForm
	offer, ok := domain.InputOfferFromContext(ctx)
	if !ok || offer == nil {
		r.abortFormBeforePrompt(ctx)
		return
	}
	if err := validateFormDefinition(req, offer); err != nil {
		r.abortFormBeforePrompt(ctx)
		return
	}
	taskID, contextID := r.formTaskInfo()
	if taskID == "" || contextID == "" || r.turn.User.ID == "" {
		r.abortFormBeforePrompt(ctx)
		return
	}

	nativeSink, hasNativeSink := r.sink.(formPromptSink)
	nativePossible := offer.Native && hasNativeSink
	textPossible := offer.TextFallback && len(req.Fields) == 1
	if !nativePossible && !textPossible {
		r.abortFormBeforePrompt(ctx)
		return
	}
	collection := domain.InputCollectionNative
	if !nativePossible {
		collection = domain.InputCollectionText
	}
	p, err := r.bridge.makeFormPending(r.turn, taskID, contextID, req, offer, collection)
	if err != nil {
		r.abortFormBeforePrompt(ctx)
		return
	}
	if err := r.persistFormPause(ctx, p); err != nil {
		// Do not attempt a compensating write here: it could overwrite the
		// newer state which caused the compare-and-swap failure.
		r.persistenceErr = fmt.Errorf("persist pending form: %w", err)
		r.finishFormFailure(ctx, nil)
		return
	}

	nativeRef := ""
	if nativePossible {
		ref, complete, promptErr := nativeSink.FormPrompt(ctx, p.Form)
		if promptErr == nil && complete {
			// A missing or unsuccessfully recorded channel reference does not
			// revoke the token; the persisted form remains answerable.
			if ref != "" {
				_ = r.updateFormDelivery(ctx, p, domain.InputCollectionNative, ref)
			}
			r.outcome = "input_required"
			return
		}
		nativeRef = ref
	}

	if textPossible {
		if collection == domain.InputCollectionNative {
			// The mode change is durable before the fallback notice is sent.
			if err := r.updateFormDelivery(ctx, p, domain.InputCollectionText, nativeRef); err != nil {
				if errors.Is(err, errFormClaimed) {
					return
				}
				if !errors.Is(err, errFormNotCurrent) && r.persistenceErr == nil {
					r.persistenceErr = fmt.Errorf("persist text fallback: %w", err)
				}
				r.finishFormFailure(ctx, p)
				return
			}
		}
		if err := r.sink.Notice(ctx, formFallbackNotice(req, offer.MaxTextBytes)); err != nil {
			r.finishFormFailure(ctx, p)
			return
		}
		r.outcome = "input_required"
		return
	}

	r.finishFormFailure(ctx, p)
}

// validateStoredPendingForm revalidates the durable definition before using it
// for an answer. The offer was checked when the form was created; these checks
// also protect against corrupted or hand-crafted session state.
func validateStoredPendingForm(p *domain.Pending) error {
	if p == nil || p.Kind != domain.PendingFormInput || p.Form == nil {
		return errors.New("pending form is missing")
	}
	f := p.Form
	if f.Token == "" || f.TaskID == "" || f.ContextID == "" || f.RequesterID == "" ||
		p.TaskID == "" || p.ContextID == "" || p.RequesterID == "" ||
		f.TaskID != p.TaskID || f.ContextID != p.ContextID || f.RequesterID != p.RequesterID ||
		(p.RequestID != "" && p.RequestID != f.Request.ID) || f.MaxTextBytes < 1 || f.MaxTextBytes > domain.MaxInputFormTextBytes {
		return errors.New("pending form scope is invalid")
	}
	native := f.Collection == domain.InputCollectionNative
	text := f.Collection == domain.InputCollectionText
	if !native && !text {
		return errors.New("pending form collection is invalid")
	}
	if text && len(f.Request.Fields) != 1 {
		return errors.New("text fallback requires exactly one field")
	}
	offer := domain.NewInputOffer(native, text)
	if offer == nil {
		return errors.New("pending form has no collection path")
	}
	offer.MaxTextBytes = f.MaxTextBytes
	offer.MaxFields = len(f.Request.Fields)
	maxChoices := 1
	for _, field := range f.Request.Fields {
		if len(field.Choices) > maxChoices {
			maxChoices = len(field.Choices)
		}
	}
	offer.MaxChoicesPerField = maxChoices
	if err := domain.ValidateInputFormRequest(&f.Request, offer); err != nil {
		return err
	}
	raw, err := json.Marshal(&f.Request)
	if err != nil || len(raw) > domain.MaxInputFormDefinitionBytes {
		return errors.New("pending form definition is invalid")
	}
	return nil
}

func (b *Bridge) formAnswer(t domain.Turn, p *domain.Pending, native bool) (*domain.InputFormAnswer, string) {
	if p == nil || p.Kind != domain.PendingFormInput || p.Form == nil {
		return nil, "That input form is no longer active."
	}
	if p.RequesterID == "" || p.RequesterID != t.User.ID || p.Form.RequesterID != p.RequesterID {
		return nil, "Only the person who started this request can answer it."
	}
	if p.Form.Token == "" {
		return nil, "That input form is no longer active."
	}
	if native {
		if t.FormSubmission == nil || !sameFormToken(t.FormSubmission.Token, p.Form.Token) {
			return nil, "That input form is no longer active."
		}
	} else if token := formTokenMetadata(t.Metadata); token != "" && !sameFormToken(token, p.Form.Token) {
		return nil, "That input form is no longer active."
	}
	if p.Form.Claimed {
		return nil, "That form is already being answered."
	}
	if !b.o.Now().Before(p.Form.ExpiresAt) {
		return nil, "That input form has expired. Use **/new** to start a new conversation."
	}
	if err := validateStoredPendingForm(p); err != nil {
		return nil, "That input form is invalid or no longer active."
	}

	if native {
		answer, err := t.FormSubmission.FormSubmissionAnswer(&p.Form.Request, p.Form.MaxTextBytes)
		if err != nil {
			return nil, "That answer isn't valid for the form. Please correct it and submit again."
		}
		return answer, ""
	}
	if p.Form.Collection != domain.InputCollectionText || len(p.Form.Request.Fields) != 1 {
		return nil, "Please use the input form above to answer. Ordinary text will not continue this task."
	}
	field := p.Form.Request.Fields[0]
	raw := strings.TrimSpace(t.Text)
	if raw == "" {
		return nil, "Please answer the form before continuing."
	}
	values := map[string]string{field.ID: raw}
	if field.Type == domain.InputControlSingleChoice {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > len(field.Choices) || strconv.Itoa(n) != raw {
			return nil, "Reply with one exact choice number from the form."
		}
		values[field.ID] = field.Choices[n-1].ID
	}
	answer, err := domain.ValidateInputFormAnswer(&p.Form.Request, values, p.Form.MaxTextBytes)
	if err != nil {
		return nil, "That answer isn't valid for the form. Please correct it and try again."
	}
	return answer, ""
}

// Plain-text fallback has no callback envelope. Its token is still required in
// the durable form, and the session key plus exact requester bind the reply. If
// a gateway supplies a token in metadata, a mismatch is rejected as well.
func formTokenMetadata(metadata map[string]any) string {
	for _, key := range []string{"formToken", "form_token"} {
		if token, ok := metadata[key].(string); ok {
			return token
		}
	}
	return ""
}

func (b *Bridge) claimForm(ctx context.Context, sessionKey string, sess *domain.Session, expected *domain.Pending) (*domain.Pending, error) {
	if !formMatches(sess.Pending, expected) {
		return nil, errFormNotCurrent
	}
	claimed := cloneFormPending(sess.Pending)
	claimed.Form.Claimed = true
	next := *sess
	next.Pending = claimed
	if err := b.o.Sessions.PutSession(ctx, sessionKey, &next); err != nil {
		return nil, err
	}
	// Keep the in-memory session at the claim revision for the running-task
	// write which follows agent acceptance. The previous pending pointer is
	// deliberately left untouched for the turn's original snapshot.
	*sess = next
	return claimed, nil
}

func (b *Bridge) continueForm(ctx context.Context, t domain.Turn, sess *domain.Session, sink domain.Sink, p *domain.Pending, answer *domain.InputFormAnswer, text string) (*domain.Message, func(), error) {
	claimed, err := b.claimForm(ctx, t.SessionKey, sess, p)
	if err != nil {
		_ = sink.Notice(ctx, "That form is already being answered or the conversation changed. Please try again.")
		if errors.Is(err, store.ErrSessionConflict) || errors.Is(err, errFormNotCurrent) || errors.Is(err, errFormClaimed) {
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("claim form: %w", err)
	}
	if text == "" {
		text = "Input form submitted."
	}
	m := domain.NewMessageForTask(domain.MessageRoleUser, domain.TaskInfo{
		TaskID: domain.TaskID(p.TaskID), ContextID: p.ContextID,
	}, domain.NewTextPart(text))
	m.InputFormAnswer = answer
	summary := fmt.Sprintf("Answered by %s.", nameOr(t.User.Name))
	return m, retire(ctx, sink, pendingCardRef(claimed), summary), nil
}

func (b *Bridge) fromFormSubmission(ctx context.Context, t domain.Turn, sess *domain.Session, sink domain.Sink) (*domain.Message, func(), error) {
	p := sess.Pending
	answer, notice := b.formAnswer(t, p, true)
	if notice != "" {
		return nil, nil, sink.Notice(ctx, notice)
	}
	return b.continueForm(ctx, t, sess, sink, p, answer, "")
}

func (b *Bridge) fromFormText(ctx context.Context, t domain.Turn, sess *domain.Session, sink domain.Sink) (*domain.Message, func(), error) {
	p := sess.Pending
	answer, notice := b.formAnswer(t, p, false)
	if notice != "" {
		return nil, nil, sink.Notice(ctx, notice)
	}
	return b.continueForm(ctx, t, sess, sink, p, answer, strings.TrimSpace(t.Text))
}

// clearFormClaim removes the pending form only after the agent has accepted the
// continuation. It uses a fresh revision-checked session and never recreates a
// form which a reset or a newer request has replaced.
func (r *turnRun) clearFormClaim() error {
	if r.formClaim == nil {
		return nil
	}
	b := r.bridge
	token := pendingFormToken(r.formClaim)
	return b.withStateLock(r.ctx, r.turn.SessionKey, "state:"+r.owner, func() error {
		current, err := b.o.Sessions.GetSession(r.ctx, r.turn.SessionKey)
		if err != nil {
			return err
		}
		if current == nil || !sameFormToken(pendingFormToken(current.Pending), token) {
			return nil
		}
		next := *current
		next.Pending = nil
		if err := b.o.Sessions.PutSession(r.ctx, r.turn.SessionKey, &next); err != nil {
			return err
		}
		r.session = &next
		return nil
	})
}

// saveFormContinuation clears running state without ever restoring a claimed
// form. If the claim was not accepted, it remains claimed (and is conservatively
// marked claimed if an older writer left it unclaimed).
func (r *turnRun) saveFormContinuation(fctx context.Context) {
	b := r.bridge
	token := pendingFormToken(r.formClaim)
	err := b.withStateLock(fctx, r.turn.SessionKey, "state:"+r.owner, func() error {
		current, err := b.o.Sessions.GetSession(fctx, r.turn.SessionKey)
		if err != nil {
			return err
		}
		if current == nil {
			return nil
		}
		next := *current
		changed := false
		if sameFormToken(pendingFormToken(current.Pending), token) {
			if r.formAccepted {
				next.Pending = nil
				changed = true
			} else if current.Pending.Form != nil && !current.Pending.Form.Claimed {
				claimed := cloneFormPending(current.Pending)
				claimed.Form.Claimed = true
				next.Pending = claimed
				changed = true
			}
		}
		if r.pending != nil && (current.Pending == nil || sameFormToken(pendingFormToken(current.Pending), token)) {
			// A form continuation can lead directly to a new HITL or other
			// pending request. Persist that new state instead of leaving the
			// old claim (or no pending request) in the session.
			next.Pending = r.pending
			changed = true
		}
		if current.RunningTaskID == r.acc.taskID || current.RunningTaskID == "" {
			if current.RunningTaskID != "" || current.RunningBy != "" || current.RunningByName != "" {
				next.RunningTaskID, next.RunningBy, next.RunningByName = "", "", ""
				changed = true
			}
		}
		if _, contextID := r.formTaskInfo(); contextID != "" &&
			(current.ContextID == "" || current.ContextID == contextID) && current.ContextID != contextID {
			next.ContextID = contextID
			changed = true
		}
		if !changed {
			return nil
		}
		if err := b.o.Sessions.PutSession(fctx, r.turn.SessionKey, &next); err != nil {
			return err
		}
		r.session = &next
		return nil
	})
	if err != nil {
		r.persistenceErr = fmt.Errorf("save form continuation: %w", err)
		r.outcome = "persistence_error"
		_ = r.sink.Notice(fctx, "I couldn't save the conversation state. Please try again.")
	}
}
