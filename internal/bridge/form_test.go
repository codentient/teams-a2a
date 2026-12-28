package bridge

import (
	"context"
	"errors"
	"iter"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/codentient/teams-a2a/internal/domain"
	"github.com/codentient/teams-a2a/internal/identity"
	"github.com/codentient/teams-a2a/internal/store"
	"github.com/codentient/teams-a2a/internal/store/memory"
)

type formTestSink struct {
	*fakeSink
	profile      *domain.InputOffer
	formRef      string
	formComplete bool
	formErr      error
	mu           sync.Mutex
	forms        []*domain.PendingForm
	order        []string
	onForm       func()
	onNotice     func(string)
}

func newFormTestSink(profile *domain.InputOffer) *formTestSink {
	return &formTestSink{fakeSink: &fakeSink{complete: true}, profile: profile, formRef: "form-card", formComplete: true}
}

func (s *formTestSink) InputProfile() *domain.InputOffer {
	if s.profile == nil {
		return nil
	}
	return s.profile.Clone()
}

func (s *formTestSink) FormPrompt(_ context.Context, form *domain.PendingForm) (string, bool, error) {
	s.mu.Lock()
	s.forms = append(s.forms, cloneFormPending(&domain.Pending{Kind: domain.PendingFormInput, Form: form}).Form)
	s.order = append(s.order, "form")
	s.mu.Unlock()
	if s.onForm != nil {
		s.onForm()
	}
	return s.formRef, s.formComplete, s.formErr
}

func (s *formTestSink) Final(ctx context.Context, reply domain.Reply) error {
	s.mu.Lock()
	s.order = append(s.order, "final")
	s.mu.Unlock()
	return s.fakeSink.Final(ctx, reply)
}

func (s *formTestSink) Notice(ctx context.Context, text string) error {
	s.mu.Lock()
	s.order = append(s.order, "notice:"+text)
	s.mu.Unlock()
	if s.onNotice != nil {
		s.onNotice(text)
	}
	return s.fakeSink.Notice(ctx, text)
}

type formWriteRepository struct {
	*memory.Memory
	mu          sync.Mutex
	collections []string
}

func (r *formWriteRepository) PutSession(ctx context.Context, key string, sess *domain.Session) error {
	if err := r.Memory.PutSession(ctx, key, sess); err != nil {
		return err
	}
	if sess.Pending != nil && sess.Pending.Form != nil {
		r.mu.Lock()
		r.collections = append(r.collections, sess.Pending.Form.Collection)
		r.mu.Unlock()
	}
	return nil
}

func (r *formWriteRepository) lastCollection() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.collections) == 0 {
		return ""
	}
	return r.collections[len(r.collections)-1]
}

func TestFormPersistenceOrdering(t *testing.T) {
	for _, tc := range []struct {
		name        string
		nativeError error
		wantPrompt  string
		wantNotice  string
	}{
		{name: "native", wantPrompt: domain.InputCollectionNative},
		{name: "fallback", nativeError: errors.New("native failed"), wantPrompt: domain.InputCollectionNative, wantNotice: domain.InputCollectionText},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := memory.NewMemory(time.Hour, 100)
			repo := &formWriteRepository{Memory: base}
			sink := newFormTestSink(domain.NewInputOffer(true, true))
			sink.formErr = tc.nativeError
			var promptCollection, noticeCollection string
			sink.onForm = func() { promptCollection = repo.lastCollection() }
			sink.onNotice = func(text string) {
				if strings.HasPrefix(text, "Reply with") {
					noticeCollection = repo.lastCollection()
				}
			}
			ag := &fakeAgent{}
			b := New(Options{Sessions: repo, Locks: base, Agent: ag, TurnTimeout: time.Minute, ApprovalPolicy: "anyone"})
			req := testFormRequest()
			if tc.nativeError != nil {
				req = &domain.InputFormRequest{ID: "request-1", Title: "Choose", Fields: []domain.InputFormField{
					{ID: "environment", Label: "Environment", Type: domain.InputControlSingleChoice, Choices: []domain.InputFormChoice{{ID: "prod", Label: "Production"}}},
				}}
			}
			ag.events = func(*domain.Message) []domain.Event { return formPauseEvents(req, nil) }
			if err := b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: identity.User{ID: "alice"}, Text: "go"}, sink); err != nil {
				t.Fatal(err)
			}
			if promptCollection != tc.wantPrompt {
				t.Fatalf("collection at native prompt = %q, want %q", promptCollection, tc.wantPrompt)
			}
			if tc.wantNotice != "" && noticeCollection != tc.wantNotice {
				t.Fatalf("collection at fallback notice = %q, want %q", noticeCollection, tc.wantNotice)
			}
		})
	}
}

func testFormRequest() *domain.InputFormRequest {
	return &domain.InputFormRequest{ID: "request-1", Title: "Details", Fields: []domain.InputFormField{
		{ID: "name", Label: "Name", Type: domain.InputControlText},
		{ID: "environment", Label: "Environment", Type: domain.InputControlSingleChoice, Choices: []domain.InputFormChoice{
			{ID: "prod", Label: "Production"}, {ID: "dev", Label: "Development"},
		}},
	}}
}

func formPauseEvents(req *domain.InputFormRequest, hitl *domain.HITL) []domain.Event {
	status := domain.NewMessage(domain.MessageRoleAgent, domain.NewTextPart("input needed"))
	status.InputFormNegotiated = true
	status.InputForm = req
	status.InputFormInvalid = req == nil
	status.HITL = hitl
	return []domain.Event{&domain.TaskStatusUpdateEvent{TaskID: "task-1", ContextID: "context-1",
		Status: domain.TaskStatus{State: domain.TaskStateInputRequired, Message: status}}}
}

func completedFormEvents() []domain.Event {
	status := domain.NewMessage(domain.MessageRoleAgent, domain.NewTextPart("done"))
	return []domain.Event{&domain.TaskStatusUpdateEvent{TaskID: "task-1", ContextID: "context-1",
		Status: domain.TaskStatus{State: domain.TaskStateCompleted, Message: status}}}
}

func formBridge(t *testing.T, sink *formTestSink, ag *fakeAgent, now func() time.Time) (*Bridge, *memory.Memory) {
	t.Helper()
	st := memory.NewMemory(time.Hour, 100)
	b := New(Options{Sessions: st, Locks: st, Agent: ag, TurnTimeout: time.Minute, ApprovalPolicy: "anyone", Now: now})
	return b, st
}

func startForm(t *testing.T, b *Bridge, sink *formTestSink, ag *fakeAgent, req *domain.InputFormRequest) identity.User {
	t.Helper()
	ag.events = func(msg *domain.Message) []domain.Event {
		if msg.InputFormAnswer != nil {
			return completedFormEvents()
		}
		return formPauseEvents(req, nil)
	}
	user := identity.User{ID: "alice", Name: "Alice"}
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: user, Text: "go"}, sink); err != nil {
		t.Fatal(err)
	}
	return user
}

func pendingForm(t *testing.T, st *memory.Memory) *domain.Pending {
	t.Helper()
	sess, err := st.GetSession(context.Background(), "route:chat")
	if err != nil {
		t.Fatal(err)
	}
	if sess == nil || sess.Pending == nil || sess.Pending.Form == nil {
		t.Fatalf("pending form = %+v", sess)
	}
	return sess.Pending
}

func TestFormPersistsBeforePromptAndContinuesSameTask(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	sink := newFormTestSink(domain.NewInputOffer(true, true))
	ag := &fakeAgent{}
	b, st := formBridge(t, sink, ag, func() time.Time { return now })
	user := startForm(t, b, sink, ag, testFormRequest())
	if len(sink.forms) != 1 {
		t.Fatalf("native prompts = %d", len(sink.forms))
	}
	if len(sink.order) < 2 || sink.order[0] != "final" || sink.order[1] != "form" {
		t.Fatalf("stream must close before form prompt: %v", sink.order)
	}
	p := pendingForm(t, st)
	f := p.Form
	if f.Token == "" || f.ExpiresAt != now.Add(30*time.Minute) || f.Collection != domain.InputCollectionNative ||
		f.TaskID != "task-1" || f.ContextID != "context-1" || f.RequesterID != "alice" || f.MaxTextBytes != domain.MaxInputFormTextBytes {
		t.Fatalf("unexpected pending form: %+v", f)
	}
	if f.CardRef != "form-card" || p.CardRef != "form-card" {
		t.Fatalf("channel reference was not recorded: %+v", p)
	}

	answer := &domain.FormSubmission{Token: f.Token, Values: map[string]string{
		domain.FormFieldKey(0): "  Alice  ", domain.FormFieldKey(1): domain.FormChoiceKey(1),
	}}
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: user, FormSubmission: answer}, sink); err != nil {
		t.Fatal(err)
	}
	if len(ag.sent) != 2 {
		t.Fatalf("agent messages = %d", len(ag.sent))
	}
	m := ag.sent[1]
	if m.TaskID != "task-1" || m.ContextID != "context-1" || m.InputFormAnswer == nil ||
		m.InputFormAnswer.RequestID != "request-1" || m.InputFormAnswer.Values["name"] != "Alice" ||
		m.InputFormAnswer.Values["environment"] != "dev" {
		t.Fatalf("unexpected continuation: %+v", m)
	}
	sess, _ := st.GetSession(context.Background(), "route:chat")
	if sess.Pending != nil || sess.RunningTaskID != "" {
		t.Fatalf("accepted form was not cleared: %+v", sess)
	}
	if len(sink.retired) != 1 {
		t.Fatalf("old form card retirements = %d", len(sink.retired))
	}
}

func TestFormPendingWriteFailurePublishesNothing(t *testing.T) {
	base := memory.NewMemory(time.Hour, 100)
	repo := &conflictRepository{Memory: base, failAt: 2}
	sink := newFormTestSink(domain.NewInputOffer(true, false))
	ag := &fakeAgent{}
	b := New(Options{Sessions: repo, Locks: base, Agent: ag, TurnTimeout: time.Minute, ApprovalPolicy: "anyone"})
	ag.events = func(*domain.Message) []domain.Event { return formPauseEvents(testFormRequest(), nil) }
	err := b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: identity.User{ID: "alice"}, Text: "go"}, sink)
	if !errors.Is(err, store.ErrSessionConflict) {
		t.Fatalf("pending write error = %v", err)
	}
	if len(sink.forms) != 0 {
		t.Fatal("form was published after pending state failed to persist")
	}
	if len(ag.canceled) != 1 || ag.canceled[0] != "task-1" {
		t.Fatalf("paused task was not cancelled: %v", ag.canceled)
	}
}

func TestFormNativeFailurePersistsTextModeBeforeFallbackNotice(t *testing.T) {
	req := &domain.InputFormRequest{ID: "request-1", Title: "Choose", Fields: []domain.InputFormField{
		{ID: "environment", Label: "Environment", Type: domain.InputControlSingleChoice, Choices: []domain.InputFormChoice{
			{ID: "prod", Label: "Production"}, {ID: "dev", Label: "Development"},
		}},
	}}
	sink := newFormTestSink(domain.NewInputOffer(true, true))
	sink.formErr = errors.New("ambiguous native delivery")
	ag := &fakeAgent{}
	b, st := formBridge(t, sink, ag, nil)
	user := startForm(t, b, sink, ag, req)
	p := pendingForm(t, st)
	if p.Form.Collection != domain.InputCollectionText || p.Form.CardRef != "form-card" {
		t.Fatalf("fallback mode/ref = %+v", p.Form)
	}
	foundModeBeforeNotice := false
	for i, event := range sink.order {
		if strings.HasPrefix(event, "notice:") && i > 0 && strings.HasPrefix(sink.order[i-1], "notice:") == false {
			foundModeBeforeNotice = true
		}
	}
	if !foundModeBeforeNotice || len(sink.notices) != 1 || !strings.Contains(sink.notices[0], "1.") || !strings.Contains(sink.notices[0], "2.") {
		t.Fatalf("fallback notice = %v, order = %v", sink.notices, sink.order)
	}
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: user, Text: "2"}, sink); err != nil {
		t.Fatal(err)
	}
	if len(ag.sent) != 2 || ag.sent[1].InputFormAnswer == nil || ag.sent[1].InputFormAnswer.Values["environment"] != "dev" {
		t.Fatalf("text choice did not map to stable ID: %+v", ag.sent)
	}
}

func TestNativeOnlyFormDoesNotConsumeOrdinaryText(t *testing.T) {
	sink := newFormTestSink(domain.NewInputOffer(true, false))
	ag := &fakeAgent{}
	b, _ := formBridge(t, sink, ag, nil)
	user := startForm(t, b, sink, ag, testFormRequest())
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: user, Text: "hello"}, sink); err != nil {
		t.Fatal(err)
	}
	if len(ag.sent) != 1 || !strings.Contains(sink.lastNotice(), "Ordinary text") {
		t.Fatalf("ordinary text continued native form: sent=%d notices=%v", len(ag.sent), sink.notices)
	}
}

func TestFormSubmissionAuthorizationAndValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		user   identity.User
		key    string
		token  string
		values map[string]string
	}{
		{name: "wrong requester", user: identity.User{ID: "mallory"}, key: "route:chat", token: "valid", values: map[string]string{domain.FormFieldKey(0): "x", domain.FormFieldKey(1): "0"}},
		{name: "wrong session", user: identity.User{ID: "alice"}, key: "route:other", token: "valid", values: map[string]string{domain.FormFieldKey(0): "x", domain.FormFieldKey(1): "0"}},
		{name: "wrong token", user: identity.User{ID: "alice"}, key: "route:chat", token: "wrong", values: map[string]string{domain.FormFieldKey(0): "x", domain.FormFieldKey(1): "0"}},
		{name: "bad choice", user: identity.User{ID: "alice"}, key: "route:chat", token: "valid", values: map[string]string{domain.FormFieldKey(0): "x", domain.FormFieldKey(1): "9"}},
		{name: "extra field", user: identity.User{ID: "alice"}, key: "route:chat", token: "valid", values: map[string]string{domain.FormFieldKey(0): "x", domain.FormFieldKey(1): "0", "extra": "x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := newFormTestSink(domain.NewInputOffer(true, true))
			ag := &fakeAgent{}
			b, st := formBridge(t, sink, ag, nil)
			user := startForm(t, b, sink, ag, testFormRequest())
			token := pendingForm(t, st).Form.Token
			if tc.token == "valid" {
				tc.token = token
			}
			if tc.name == "wrong requester" {
				_ = user
			}
			err := b.Handle(context.Background(), domain.Turn{SessionKey: tc.key, User: tc.user, FormSubmission: &domain.FormSubmission{Token: tc.token, Values: tc.values}}, sink)
			if err != nil {
				t.Fatal(err)
			}
			if len(ag.sent) != 1 {
				t.Fatalf("invalid submission reached agent: %+v", ag.sent)
			}
			if pendingForm(t, st).Form.Claimed {
				t.Fatal("invalid submission claimed the form")
			}
		})
	}
}

func TestFormExpiryAndCorrection(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	sink := newFormTestSink(domain.NewInputOffer(true, true))
	ag := &fakeAgent{}
	b, st := formBridge(t, sink, ag, func() time.Time { return now })
	user := startForm(t, b, sink, ag, testFormRequest())
	token := pendingForm(t, st).Form.Token
	bad := &domain.FormSubmission{Token: token, Values: map[string]string{domain.FormFieldKey(0): "x", domain.FormFieldKey(1): "99"}}
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: user, FormSubmission: bad}, sink); err != nil {
		t.Fatal(err)
	}
	if len(ag.sent) != 1 || pendingForm(t, st).Form.Claimed {
		t.Fatal("bad answer was claimed")
	}
	good := &domain.FormSubmission{Token: token, Values: map[string]string{domain.FormFieldKey(0): "x", domain.FormFieldKey(1): "0"}}
	now = now.Add(31 * time.Minute)
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: user, FormSubmission: good}, sink); err != nil {
		t.Fatal(err)
	}
	if len(ag.sent) != 1 {
		t.Fatal("expired form continued")
	}
}

func TestClaimedFormDoesNotReopenAfterStreamError(t *testing.T) {
	sink := newFormTestSink(domain.NewInputOffer(true, true))
	st := memory.NewMemory(time.Hour, 100)
	ag := &fakeAgent{}
	b := New(Options{Sessions: st, Locks: st, Agent: ag, TurnTimeout: time.Minute, ApprovalPolicy: "anyone"})
	ag.events = func(msg *domain.Message) []domain.Event {
		if msg.InputFormAnswer != nil {
			return nil
		}
		return formPauseEvents(testFormRequest(), nil)
	}
	user := startForm(t, b, sink, ag, testFormRequest())
	token := pendingForm(t, st).Form.Token
	// Replace the agent with one which fails before yielding an event.
	ag.events = func(msg *domain.Message) []domain.Event {
		if msg.InputFormAnswer != nil {
			return nil
		}
		return formPauseEvents(testFormRequest(), nil)
	}
	// A stream error is injected by a small wrapper below.
	failing := &errorAgent{fakeAgent: ag}
	b.o.Agent = failing
	answer := &domain.FormSubmission{Token: token, Values: map[string]string{domain.FormFieldKey(0): "x", domain.FormFieldKey(1): "0"}}
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: user, FormSubmission: answer}, sink); err != nil {
		t.Fatal(err)
	}
	if !pendingForm(t, st).Form.Claimed {
		t.Fatal("claimed form was reopened after stream error")
	}
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: user, FormSubmission: answer}, sink); err != nil {
		t.Fatal(err)
	}
	if len(ag.sent) != 2 {
		t.Fatalf("redelivery sent another continuation: %d", len(ag.sent))
	}
}

type errorAgent struct{ *fakeAgent }

func (a *errorAgent) Stream(ctx context.Context, user identity.User, msg *domain.Message) iter.Seq2[domain.Event, error] {
	return func(yield func(domain.Event, error) bool) {
		a.fakeAgent.mu.Lock()
		a.fakeAgent.sent = append(a.fakeAgent.sent, msg)
		a.fakeAgent.mu.Unlock()
		if msg.InputFormAnswer != nil {
			yield(nil, errors.New("ambiguous dispatch"))
			return
		}
		for _, event := range a.fakeAgent.events(msg) {
			if !yield(event, nil) {
				return
			}
		}
	}
}

func TestConcurrentFormDeliveriesHaveOneClaimant(t *testing.T) {
	sink := newFormTestSink(domain.NewInputOffer(true, true))
	st := memory.NewMemory(time.Hour, 100)
	ag := &concurrentFormAgent{fakeAgent: &fakeAgent{}, started: make(chan struct{}), release: make(chan struct{})}
	b := New(Options{Sessions: st, Locks: st, Agent: ag, TurnTimeout: time.Minute, ApprovalPolicy: "anyone"})
	user := identity.User{ID: "alice", Name: "Alice"}
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: user, Text: "go"}, sink); err != nil {
		t.Fatal(err)
	}
	token := pendingForm(t, st).Form.Token
	answer := &domain.FormSubmission{Token: token, Values: map[string]string{
		domain.FormFieldKey(0): "Alice", domain.FormFieldKey(1): "0",
	}}
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: user, FormSubmission: answer, Metadata: map[string]any{"delivery": "one"}}, sink)
	}()
	select {
	case <-ag.started:
	case <-time.After(2 * time.Second):
		t.Fatal("first continuation did not reach the agent")
	}
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: user, FormSubmission: answer, Metadata: map[string]any{"delivery": "two"}}, sink)
	}()
	select {
	case err := <-secondDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second delivery blocked behind the turn lock")
	}
	if len(ag.sent) != 2 {
		t.Fatalf("two deliveries produced %d agent messages", len(ag.sent))
	}
	close(ag.release)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	// A later redelivery is harmless after acceptance as well.
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: user, FormSubmission: answer}, sink); err != nil {
		t.Fatal(err)
	}
	if len(ag.sent) != 2 {
		t.Fatalf("redelivery produced another continuation: %d", len(ag.sent))
	}
}

type concurrentFormAgent struct {
	*fakeAgent
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (a *concurrentFormAgent) Stream(ctx context.Context, _ identity.User, msg *domain.Message) iter.Seq2[domain.Event, error] {
	return func(yield func(domain.Event, error) bool) {
		a.fakeAgent.mu.Lock()
		a.fakeAgent.sent = append(a.fakeAgent.sent, msg)
		a.fakeAgent.mu.Unlock()
		if msg.InputFormAnswer == nil {
			for _, event := range formPauseEvents(testFormRequest(), nil) {
				if !yield(event, nil) {
					return
				}
			}
			return
		}
		a.once.Do(func() { close(a.started) })
		select {
		case <-a.release:
			yield(completedFormEvents()[0], nil)
		case <-ctx.Done():
			yield(nil, ctx.Err())
		}
	}
}

func TestValidHITLPrecedesForm(t *testing.T) {
	sink := newFormTestSink(domain.NewInputOffer(true, true))
	ag := &fakeAgent{}
	b, st := formBridge(t, sink, ag, nil)
	hitl := &domain.HITL{Type: domain.HITLAskUserRequest, ID: "hitl-1", Questions: []domain.HITLQuestion{{Question: "Continue?", Choices: []string{"yes"}}}}
	ag.events = func(*domain.Message) []domain.Event { return formPauseEvents(testFormRequest(), hitl) }
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: identity.User{ID: "alice"}, Text: "go"}, sink); err != nil {
		t.Fatal(err)
	}
	if len(sink.forms) != 0 || len(sink.prompts) != 1 {
		t.Fatalf("HITL did not retain precedence: forms=%d prompts=%d", len(sink.forms), len(sink.prompts))
	}
	if pendingFormKind(st) != domain.PendingAskUser {
		t.Fatalf("pending kind = %s", pendingFormKind(st))
	}
}

func pendingFormKind(st *memory.Memory) string {
	sess, _ := st.GetSession(context.Background(), "route:chat")
	if sess == nil || sess.Pending == nil {
		return ""
	}
	return sess.Pending.Kind
}

func TestInputProfileReachesAgentContext(t *testing.T) {
	sink := newFormTestSink(domain.NewInputOffer(true, true))
	ag := &contextAgent{fakeAgent: &fakeAgent{}}
	st := memory.NewMemory(time.Hour, 100)
	b := New(Options{Sessions: st, Locks: st, Agent: ag, TurnTimeout: time.Minute})
	ag.events = func(*domain.Message) []domain.Event { return completedFormEvents() }
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: identity.User{ID: "alice"}, Text: "go"}, sink); err != nil {
		t.Fatal(err)
	}
	if ag.offer == nil || !ag.offer.Native || !ag.offer.TextFallback {
		t.Fatalf("agent context offer = %+v", ag.offer)
	}
}

type contextAgent struct {
	*fakeAgent
	offer *domain.InputOffer
}

func (a *contextAgent) Stream(ctx context.Context, user identity.User, msg *domain.Message) iter.Seq2[domain.Event, error] {
	a.offer, _ = domain.InputOfferFromContext(ctx)
	return a.fakeAgent.Stream(ctx, user, msg)
}

func TestFormCancelRequiresRequesterWithAnyonePolicy(t *testing.T) {
	sink := newFormTestSink(domain.NewInputOffer(true, true))
	ag := &fakeAgent{}
	b, st := formBridge(t, sink, ag, nil)
	user := startForm(t, b, sink, ag, testFormRequest())
	_ = user
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: identity.User{ID: "mallory"}, Text: "/cancel"}, sink); err != nil {
		t.Fatal(err)
	}
	if len(ag.canceled) != 0 || pendingFormKind(st) != domain.PendingFormInput {
		t.Fatalf("other user cancelled form: canceled=%v", ag.canceled)
	}
	if err := b.Handle(context.Background(), domain.Turn{SessionKey: "route:chat", User: identity.User{ID: "alice"}, Text: "/cancel"}, sink); err != nil {
		t.Fatal(err)
	}
	if len(ag.canceled) != 1 || ag.canceled[0] != "task-1" || pendingFormKind(st) != "" {
		t.Fatalf("requester could not cancel form: canceled=%v", ag.canceled)
	}
}
