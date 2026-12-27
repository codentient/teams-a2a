// Package gateway exposes the Bot Service messaging endpoint. Route infrastructure is
// assembled by the composition root; this package only adapts inbound HTTP traffic.
package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/codentient/teams-a2a/internal/domain"
	"github.com/codentient/teams-a2a/internal/identity"
	"github.com/codentient/teams-a2a/internal/metrics"
	"github.com/codentient/teams-a2a/internal/store"
	"github.com/codentient/teams-a2a/internal/teams"
)

const dedupeTTL = 30 * time.Minute

// Validator is the inbound Bot Connector token validator. The concrete Teams
// validator is supplied by the composition root.
type Validator interface {
	Validate(ctx context.Context, authHeader string, act *teams.Activity) (*teams.Claims, error)
	Refresh(ctx context.Context) error
	StartBackgroundRefresh(ctx context.Context, onError func(error))
}

// Connector is the outbound Teams connector surface used by inbound activities.
type Connector interface {
	SendToConversation(ctx context.Context, serviceURL, conversationID string, act *teams.Activity) (string, error)
	ReplyToActivity(ctx context.Context, serviceURL, conversationID, replyToID string, act *teams.Activity) (string, error)
	GetMember(ctx context.Context, serviceURL, conversationID, memberID string) (*teams.Member, error)
}

// JWKS publishes the public keys used to validate agent user tokens.
type JWKS interface {
	JWKS() map[string]any
}

// SinkFactory creates a channel-neutral sink for one inbound Teams activity.
// The composition root binds the route's connector and rendering policy here.
type SinkFactory func(ctx context.Context, act *teams.Activity) domain.Sink

// Route contains the inbound policy and prebuilt application/channel ports for one
// Teams bot and agent pair.
type Route struct {
	Config    RouteOptions
	Handler   domain.TurnHandler
	Discovery domain.DiscoveryAPI
	Connector Connector
	NewSink   SinkFactory

	limiter *userLimiter
	roles   *roleCache
}

// Server handles Bot Service traffic for every configured route.
type Server struct {
	options        Options
	now            func() time.Time
	refreshOnce    sync.Once
	rejectLog      *rate.Limiter
	userMu         sync.Mutex
	userTurns      map[string]int
	log            *slog.Logger
	validator      Validator
	dedupe         store.DeliveryDedupe
	health         store.HealthChecker
	metrics        metrics.Observer
	metricsHandler http.Handler
	routes         map[string]*Route // lower-case bot appId
	signers        []JWKS

	sem     chan struct{}
	wg      sync.WaitGroup
	baseCtx context.Context
	cancel  context.CancelFunc
	ready   bool
	readyMu sync.RWMutex
}

// Deps contains the prebuilt routes and narrow ports shared by the HTTP adapter.
type Deps struct {
	Routes         []Route
	Validator      Validator
	Dedupe         store.DeliveryDedupe
	Health         store.HealthChecker
	Metrics        metrics.Observer
	MetricsHandler http.Handler
	Signers        []JWKS
	Logger         *slog.Logger
	// Version is reported through metrics.Observer.BuildInfo.
	Version string
}

func New(options Options, d Deps) (*Server, error) {
	if options.MaxBodyBytes <= 0 {
		options.MaxBodyBytes = defaultMaxBodyBytes
	}
	if options.MaxConcurrentTurns <= 0 {
		options.MaxConcurrentTurns = defaultMaxConcurrentTurns
	}
	if options.MaxTurnsPerUser <= 0 {
		options.MaxTurnsPerUser = min(defaultMaxTurnsPerUser, options.MaxConcurrentTurns)
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Metrics == nil {
		d.Metrics = metrics.NewNoop()
	}
	if d.MetricsHandler == nil {
		d.MetricsHandler = http.NotFoundHandler()
	}
	if d.Validator == nil {
		return nil, fmt.Errorf("gateway: validator is required")
	}
	if d.Dedupe == nil {
		return nil, fmt.Errorf("gateway: delivery dedupe is required")
	}
	if d.Health == nil {
		return nil, fmt.Errorf("gateway: health checker is required")
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	ctx, cancel := context.WithCancel(context.Background())
	d.Metrics.BuildInfo(d.Version)
	s := &Server{
		options:        options,
		now:            now,
		log:            d.Logger,
		validator:      d.Validator,
		dedupe:         d.Dedupe,
		health:         d.Health,
		metrics:        d.Metrics,
		metricsHandler: d.MetricsHandler,
		routes:         map[string]*Route{},
		signers:        slices.Clone(d.Signers),
		sem:            make(chan struct{}, options.MaxConcurrentTurns),
		baseCtx:        ctx,
		cancel:         cancel,
		rejectLog:      rate.NewLimiter(1, 5),
		userTurns:      map[string]int{},
	}
	for _, rc := range d.Routes {
		appID := strings.ToLower(rc.Config.BotAppID)
		if appID == "" {
			cancel()
			return nil, fmt.Errorf("gateway: route %s has no bot appId", rc.Config.Name)
		}
		if _, exists := s.routes[appID]; exists {
			cancel()
			return nil, fmt.Errorf("gateway: duplicate bot appId %s", rc.Config.BotAppID)
		}
		if rc.Handler == nil || rc.Discovery == nil || rc.Connector == nil || rc.NewSink == nil {
			cancel()
			return nil, fmt.Errorf("gateway: route %s is missing a required port", rc.Config.Name)
		}
		rc.limiter = newUserLimiter(rc.Config.RateLimitPerMinute, rc.Config.RateLimitBurst, s.now)
		rc.roles = newRoleCache(time.Hour, 10_000, s.now)
		s.routes[appID] = &rc
	}
	return s, nil
}

// Warmup fetches signing keys and agent cards so configuration errors surface at startup.
// Agent card failures are logged, not fatal: the agent may come up after the gateway.
// It does not mark the server ready: call SetReady once the public listener accepts traffic.
func (s *Server) Warmup(ctx context.Context) error {
	if err := s.validator.Refresh(ctx); err != nil {
		return err
	}
	s.refreshOnce.Do(func() {
		s.validator.StartBackgroundRefresh(s.baseCtx, func(err error) {
			s.log.Warn("background signing-key refresh failed; keeping the current keys", "err", err)
		})
	})
	for _, r := range s.routes {
		if card, err := r.Discovery.Card(ctx); err != nil {
			s.log.Warn("agent card not available yet", "route", r.Config.Name, "err", err)
		} else {
			s.log.Info("agent ready", "route", r.Config.Name, "agent", card.Name, "streaming", card.Streaming, "hitl", r.Discovery.HITL(card))
		}
	}
	return nil
}

// SetReady makes /readyz report ready. Call it only after the public listener is bound, so a
// probe can never pass while /api/messages still refuses connections.
func (s *Server) SetReady() {
	s.readyMu.Lock()
	s.ready = true
	s.readyMu.Unlock()
}

// SetNotReady makes /readyz fail again. Call it first on shutdown, so load balancers remove the
// pod before the listener closes and no request lands on a closed port.
func (s *Server) SetNotReady() {
	s.readyMu.Lock()
	s.ready = false
	s.readyMu.Unlock()
}

// Handler is the public Bot Service endpoint.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/messages", s.handleMessages)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := s.now()
		sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		mux.ServeHTTP(sw, r)
		if r.URL.Path == "/api/messages" {
			code := strconv.Itoa(sw.code)
			s.metrics.HTTPRequest(code, s.now().Sub(start))
		}
	})
}

// AdminHandler serves health, metrics and the user-JWT JWKS. Do not expose it publicly.
func (s *Server) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		s.readyMu.RLock()
		ready := s.ready
		s.readyMu.RUnlock()
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if !ready || s.health.Ping(ctx) != nil {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("GET /metrics", s.metricsHandler)
	mux.HandleFunc("GET /.well-known/jwks.json", func(w http.ResponseWriter, _ *http.Request) {
		keys := []any{}
		for _, sg := range s.signers {
			if sg == nil {
				continue
			}
			switch published := sg.JWKS()["keys"].(type) {
			case []map[string]any:
				for _, key := range published {
					keys = append(keys, key)
				}
			case []any:
				keys = append(keys, published...)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "public, max-age=300")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	})
	return mux
}

func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	reject := func(status int, reason string) {
		s.metrics.AuthFailure(fmt.Sprint(status))
		if s.rejectLog.AllowN(s.now(), 1) { // sampled: unauthenticated traffic must not flood the logs
			s.log.Warn("rejected inbound request", "status", status, "reason", reason, "remote", r.RemoteAddr)
		}
		http.Error(w, http.StatusText(status), status)
	}
	// Refuse requests without a bearer token before reading the body (security review L8).
	if scheme, tok, ok := strings.Cut(r.Header.Get("Authorization"), " "); !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(tok) == "" {
		reject(http.StatusUnauthorized, "missing bearer token")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.options.MaxBodyBytes)
	var act teams.Activity
	if err := json.NewDecoder(r.Body).Decode(&act); err != nil {
		http.Error(w, "invalid activity", http.StatusBadRequest)
		return
	}
	claims, err := s.validator.Validate(r.Context(), r.Header.Get("Authorization"), &act)
	if err != nil {
		status := http.StatusUnauthorized
		var ae *teams.AuthError
		if errors.As(err, &ae) {
			status = ae.Status
		}
		reject(status, err.Error())
		return
	}
	rt := s.routes[strings.ToLower(claims.AppID)]
	if rt == nil {
		reject(http.StatusUnauthorized, "unknown bot application")
		return
	}
	if act.Recipient != nil && act.Recipient.ID != "" && !strings.HasSuffix(strings.ToLower(act.Recipient.ID), strings.ToLower(claims.AppID)) {
		s.metrics.AuthFailure("403")
		http.Error(w, "recipient does not match token audience", http.StatusForbidden)
		return
	}
	result := s.dispatch(r.Context(), rt, &act)
	s.metrics.Activity(rt.Config.Name, act.Type, result)
	if act.Type == teams.ActivityInvoke {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":200}`))
		return
	}
	w.WriteHeader(http.StatusOK)
}

// dispatch decides what to do with a validated activity and returns a metrics label.
// It never blocks on the agent: Bot Service expects an answer within 15 seconds.
func (s *Server) dispatch(ctx context.Context, rt *Route, act *teams.Activity) string {
	tenant := act.TenantID()
	if !slices.Contains(rt.Config.AllowedTenants, tenant) {
		s.log.Warn("dropping activity from a tenant that is not allowed", "route", rt.Config.Name, "tenant", tenant)
		return "tenant_denied"
	}
	if act.Conversation == nil || act.Conversation.ID == "" {
		return "ignored"
	}
	if act.ID != "" {
		first, err := s.dedupe.FirstDelivery(ctx, rt.Config.Name+":"+act.ID, dedupeTTL)
		if err == nil && !first {
			return "duplicate"
		}
	}
	switch act.Type {
	case teams.ActivityMessage:
		return s.onMessage(rt, act)
	case teams.ActivityInvoke:
		if hasGatewaySubmission(act) {
			return s.onMessage(rt, act)
		}
	case teams.ActivityConversationUpdate:
		if rt.Config.Welcome != "" && act.Recipient != nil && slices.ContainsFunc(act.MembersAdded, func(m teams.ChannelAccount) bool {
			return m.ID == act.Recipient.ID
		}) {
			s.background(func(ctx context.Context) {
				_, err := rt.Connector.SendToConversation(ctx, act.ServiceURL, act.Conversation.ID, teams.MessageActivity(rt.Config.Welcome))
				if err != nil {
					s.log.Warn("send welcome", "route", rt.Config.Name, "err", err)
				}
			}, 30*time.Second)
			return "welcome"
		}
	}
	return "ignored"
}

// sessionKey scopes agent sessions. owner is the user whose session is addressed: the
// sender, or for a card submission the user the card was issued to. The key is always bound
// to the route and the conversation the activity arrived in, so a card can only address
// sessions of its own chat; who may answer is then enforced by the bridge.
func (s *Server) sessionKey(rt *Route, act *teams.Activity, owner string) string {
	parts := []string{rt.Config.Name, act.Conversation.ID}
	if rt.Config.SessionScope == "user" && !act.IsPersonal() {
		parts = append(parts, owner)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func hasGatewaySubmission(act *teams.Activity) bool {
	var v map[string]any
	return json.Unmarshal(act.Value, &v) == nil && v["teamsA2A"] != nil
}

func (s *Server) onMessage(rt *Route, act *teams.Activity) string {
	if act.From == nil || act.From.AADObjectID == "" {
		return "no_identity" // bots, anonymous meeting guests, etc.
	}
	notice := func(text string) {
		s.background(func(ctx context.Context) {
			_, _ = rt.Connector.ReplyToActivity(ctx, act.ServiceURL, act.Conversation.ID, act.ID, teams.MessageActivity(text))
		}, 30*time.Second)
	}
	if len(rt.Config.AllowedUsers) > 0 && !slices.Contains(rt.Config.AllowedUsers, act.From.AADObjectID) {
		notice("Sorry, you don't have access to this agent.")
		return "user_denied"
	}
	if !rt.limiter.Allow(rt.Config.Name + ":" + act.From.AADObjectID) {
		notice("You're sending messages faster than I can handle. Please wait a moment.")
		return "rate_limited"
	}

	tenant := act.TenantID()
	turn := domain.Turn{
		SessionKey: s.sessionKey(rt, act, act.From.AADObjectID),
		User: identity.User{
			ID:       act.From.AADObjectID,
			Name:     act.From.Name,
			TenantID: tenant,
			Attributes: map[string]string{
				"aadObjectId": act.From.AADObjectID,
				"teamsUserId": act.From.ID,
				"userName":    act.From.Name,
				"tenantId":    tenant,
			},
		},
		Text: act.TextWithoutBotMention(),
	}
	if submission, ok := teams.ParseFormSubmission(act); ok {
		turn.FormSubmission = submission
	}
	if len(act.Value) > 0 {
		var v map[string]any
		if json.Unmarshal(act.Value, &v) == nil {
			if meta, ours := v["teamsA2A"].(map[string]any); ours {
				if _, general := meta["form"]; general {
					if turn.FormSubmission == nil {
						notice("That form submission is invalid or no longer supported.")
						return "invalid_form"
					}
				} else {
					turn.Submission = v
					if owner, _ := meta["owner"].(string); owner != "" {
						turn.SessionKey = s.sessionKey(rt, act, owner)
					}
				}
			}
		}
	}
	if turn.Text == "" && turn.Submission == nil && turn.FormSubmission == nil {
		notice("I can only handle text messages for now.")
		return "unsupported"
	}
	turn.Metadata = map[string]any{
		"teams-a2a-gateway/channel":          act.ChannelID,
		"teams-a2a-gateway/conversationType": act.Conversation.ConversationType,
		"teams-a2a-gateway/tenantId":         tenant,
		"teams-a2a-gateway/userName":         act.From.Name,
		"teams-a2a-gateway/locale":           act.Locale,
	}

	user := act.From.AADObjectID
	if !s.acquireUserTurn(user) {
		notice(fmt.Sprintf("You already have %d requests running. Please wait for one to finish.", s.options.MaxTurnsPerUser))
		return "user_busy"
	}
	select {
	case s.sem <- struct{}{}:
	default:
		s.releaseUserTurn(user)
		notice("I'm handling a lot of requests right now. Please try again in a minute.")
		return "overloaded"
	}
	s.background(func(ctx context.Context) {
		defer func() { <-s.sem; s.releaseUserTurn(user) }()
		s.metrics.InFlight(1)
		defer s.metrics.InFlight(-1)
		if rt.Config.DenyGuests && !s.memberAllowed(ctx, rt, act) {
			return
		}
		sink := rt.NewSink(ctx, act)
		if err := rt.Handler.Handle(ctx, turn, sink); err != nil {
			s.log.Error("turn failed", "route", rt.Config.Name, "err", err)
		}
	}, rt.Config.TurnTimeout+2*time.Minute)
	return "accepted"
}

// acquireUserTurn reserves one of the user's MaxTurnsPerUser concurrent turns (security review
// L1), so a single user cannot hold most of the global MaxConcurrentTurns.
func (s *Server) acquireUserTurn(user string) bool {
	s.userMu.Lock()
	defer s.userMu.Unlock()
	if s.userTurns[user] >= s.options.MaxTurnsPerUser {
		return false
	}
	s.userTurns[user]++
	return true
}

func (s *Server) releaseUserTurn(user string) {
	s.userMu.Lock()
	defer s.userMu.Unlock()
	if s.userTurns[user]--; s.userTurns[user] <= 0 {
		delete(s.userTurns, user)
	}
}

// statusWriter records the response status for metrics.
type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

// memberAllowed enforces denyGuests: guests are refused, and so is everyone whose role cannot
// be verified. It runs in the background turn because the roster lookup is a network call.
func (s *Server) memberAllowed(ctx context.Context, rt *Route, act *teams.Activity) bool {
	reply := func(text string) {
		_, _ = rt.Connector.ReplyToActivity(ctx, act.ServiceURL, act.Conversation.ID, act.ID, teams.MessageActivity(text))
	}
	role, ok := rt.roles.get(act.From.AADObjectID)
	if !ok {
		m, err := rt.Connector.GetMember(ctx, act.ServiceURL, act.Conversation.ID, act.From.ID)
		if err != nil {
			s.log.Warn("member role lookup failed; refusing", "route", rt.Config.Name, "err", err)
			reply("I couldn't verify your access right now. Please try again later.")
			return false
		}
		role = strings.ToLower(m.UserRole)
		rt.roles.put(act.From.AADObjectID, role)
	}
	if role == "guest" {
		s.log.Info("guest refused", "route", rt.Config.Name)
		reply("Sorry, guests can't use this agent.")
		return false
	}
	return true
}

// roleCache remembers Teams member roles for a while, so a guest check is not a roster call
// per message. It is bounded: when full it starts over.
type roleCache struct {
	mu   sync.Mutex
	ttl  time.Duration
	max  int
	now  func() time.Time
	data map[string]roleEntry
}

type roleEntry struct {
	role    string
	expires time.Time
}

func newRoleCache(ttl time.Duration, max int, now func() time.Time) *roleCache {
	if now == nil {
		now = time.Now
	}
	return &roleCache{ttl: ttl, max: max, now: now, data: map[string]roleEntry{}}
}

func (c *roleCache) get(user string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.data[user]
	if !ok || c.now().After(e.expires) {
		return "", false
	}
	return e.role, true
}

func (c *roleCache) put(user, role string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.data) >= c.max {
		c.data = map[string]roleEntry{}
	}
	c.data[user] = roleEntry{role: role, expires: c.now().Add(c.ttl)}
}

// background runs work detached from the inbound request but tracked for graceful shutdown.
func (s *Server) background(fn func(ctx context.Context), timeout time.Duration) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				s.log.Error("panic in background work", "panic", r)
			}
		}()
		ctx, cancel := context.WithTimeout(s.baseCtx, timeout)
		defer cancel()
		fn(ctx)
	}()
}

// Shutdown waits for running turns, then cancels whatever is left.
func (s *Server) Shutdown(ctx context.Context) {
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		s.log.Warn("shutdown timeout reached; cancelling running turns")
		s.cancel()
		<-done
	}
	s.cancel()
}
