// Package app assembles the gateway's concrete adapters and injects narrow ports
// into the inbound HTTP adapter.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/codentient/teams-a2a/internal/agent"
	"github.com/codentient/teams-a2a/internal/bridge"
	"github.com/codentient/teams-a2a/internal/config"
	"github.com/codentient/teams-a2a/internal/domain"
	"github.com/codentient/teams-a2a/internal/gateway"
	"github.com/codentient/teams-a2a/internal/metrics"
	prommetrics "github.com/codentient/teams-a2a/internal/metrics/prometheus"
	"github.com/codentient/teams-a2a/internal/secret"
	"github.com/codentient/teams-a2a/internal/store"
	"github.com/codentient/teams-a2a/internal/store/memory"
	redisadapter "github.com/codentient/teams-a2a/internal/store/redis"
	"github.com/codentient/teams-a2a/internal/teams"
)

// Options contains the process-level dependencies used by the composition root.
type Options struct {
	Logger          *slog.Logger
	HTTPClient      *http.Client
	AgentHTTPClient *http.Client
	Resolver        secret.Resolver
	Observer        metrics.Observer
	MetricsHandler  http.Handler
	Version         string
	Now             func() time.Time
}

// Application owns the composed gateway and its storage adapter.
type Application struct {
	Server *gateway.Server
	store  storage
}

// Close releases the storage adapter. The HTTP server and gateway background work
// are shut down separately by the process.
func (a *Application) Close() error {
	if a == nil || a.store == nil {
		return nil
	}
	return a.store.Close()
}

type storage interface {
	store.SessionRepository
	store.TurnLock
	store.DeliveryDedupe
	store.HealthChecker
	store.Closer
}

// New constructs all route infrastructure and passes prebuilt routes to gateway.
// Secret references are resolved through one resolver, including the Redis password;
// file-backed references remain live for the adapters' normal refresh cycles.
func New(cfg *config.Config, o Options) (*Application, error) {
	if cfg == nil {
		return nil, fmt.Errorf("app: config is required")
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.HTTPClient == nil {
		o.HTTPClient = http.DefaultClient
	}
	if o.AgentHTTPClient == nil {
		o.AgentHTTPClient = o.HTTPClient
	}
	if o.Resolver == nil {
		o.Resolver = secret.EnvironmentResolver{}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Observer == nil && o.MetricsHandler == nil {
		adapter := prommetrics.New()
		o.Observer = adapter
		o.MetricsHandler = adapter.Handler()
	}
	if o.Observer == nil {
		o.Observer = metrics.NewNoop()
	}
	if o.MetricsHandler == nil {
		o.MetricsHandler = http.NotFoundHandler()
	}

	st, err := newStore(cfg, o.Resolver, o.Now)
	if err != nil {
		return nil, err
	}
	closeOnError := func(err error) (*Application, error) {
		_ = st.Close()
		return nil, err
	}

	appIDs := make([]string, 0, len(cfg.Routes))
	for _, rc := range cfg.Routes {
		appIDs = append(appIDs, rc.Bot.AppID)
	}
	validator := teams.NewValidator(cfg.Teams.OpenIDMetadataURL, cfg.Teams.Issuer, appIDs, cfg.Teams.AllowedChannels, o.HTTPClient, o.Now)
	policy := teams.ServiceURLPolicy{Allowlist: cfg.Teams.ServiceURLAllowlist, AllowInsecure: cfg.Teams.AllowInsecureServiceURLs}
	routes := make([]gateway.Route, 0, len(cfg.Routes))
	var signers []gateway.JWKS
	for _, configured := range cfg.Routes {
		rc := configured
		tokens, err := teams.NewTokenSource(teamsTokenOptions(cfg.Teams, rc.Bot, o.Now), o.Resolver, o.HTTPClient)
		if err != nil {
			return closeOnError(fmt.Errorf("route %s: %w", rc.Name, err))
		}
		creds, signer, err := agent.NewCredentials(agentAuthOptions(rc.Agent.Auth, o.Now), o.Resolver, o.HTTPClient)
		if err != nil {
			return closeOnError(fmt.Errorf("route %s: %w", rc.Name, err))
		}
		if signer != nil {
			signers = append(signers, signer)
		}
		conn := teams.NewConnector(tokens, policy, o.HTTPClient, o.Now)
		conn.Observe = o.Observer.Connector
		ag := agent.New(agentOptions(rc.Agent, o.Now), creds, agentClient(o.AgentHTTPClient, rc.Agent.ResponseHeaderTimeout.Duration))
		br := bridge.New(bridge.Options{
			Sessions:         st,
			Locks:            st,
			Agent:            ag,
			TurnTimeout:      rc.TurnTimeout.Duration,
			Now:              o.Now,
			ShowToolActivity: rc.ToolActivityEnabled(),
			ApprovalPolicy:   rc.ApprovalPolicy,
			ApprovalTTL:      rc.ApprovalTTL.Duration,
			ForwardMetadata:  rc.Agent.ForwardMetadataEnabled(),
			Logger:           o.Logger.With("route", rc.Name),
			ObserveTurn: func(outcome string, total, firstOutput time.Duration) {
				o.Observer.Turn(rc.Name, outcome, total, firstOutput)
			},
		})
		routeLogger := o.Logger.With("route", rc.Name)
		routes = append(routes, gateway.Route{
			Config: gateway.RouteOptions{
				Name: rc.Name, BotAppID: rc.Bot.AppID, AllowedTenants: rc.AllowedTenants, AllowedUsers: rc.AllowedUsers,
				DenyGuests: rc.DenyGuests, SessionScope: rc.SessionScope, Welcome: rc.Welcome,
				RateLimitPerMinute: rc.RateLimit.PerMinute, RateLimitBurst: rc.RateLimit.Burst, TurnTimeout: rc.TurnTimeout.Duration,
			},
			Handler:   br,
			Discovery: ag,
			Connector: conn,
			NewSink: func(ctx context.Context, act *teams.Activity) domain.Sink {
				return teams.NewSink(ctx, teams.SinkOptions{
					Connector:      conn,
					ServiceURL:     act.ServiceURL,
					ConversationID: act.Conversation.ID,
					ReplyToID:      act.ID,
					Stream:         rc.StreamingEnabled() && act.IsPersonal(),
					Interval:       rc.StreamInterval.Duration,
					Now:            o.Now,
					AILabel:        rc.AILabelEnabled(),
					RequesterOnly:  rc.ApprovalPolicy == "requester" && !act.IsPersonal(),
					Cards:          teams.CardPolicy{Enabled: rc.Agent.Cards.Enabled, AllowedHosts: rc.Agent.Cards.AllowedHosts},
					InputForms:     rc.Agent.InputForms,
					Logger:         routeLogger,
				})
			},
		})
	}

	srv, err := gateway.New(gateway.Options{
		MaxBodyBytes: cfg.Server.MaxBodyBytes, MaxConcurrentTurns: cfg.Server.MaxConcurrentTurns,
		MaxTurnsPerUser: cfg.Server.MaxTurnsPerUser, Now: o.Now,
	}, gateway.Deps{
		Routes:         routes,
		Validator:      validator,
		Dedupe:         st,
		Health:         st,
		Metrics:        o.Observer,
		MetricsHandler: o.MetricsHandler,
		Signers:        signers,
		Logger:         o.Logger,
		Version:        o.Version,
	})
	if err != nil {
		return closeOnError(err)
	}
	return &Application{Server: srv, store: st}, nil
}

func newStore(cfg *config.Config, resolver secret.Resolver, clock ...func() time.Time) (storage, error) {
	if cfg.Store.Type != "redis" {
		return memory.NewMemory(cfg.Store.SessionTTL.Duration, cfg.Store.MaxSessions, clock...), nil
	}
	password := ""
	if cfg.Store.Redis.Password.IsSet() {
		value, err := resolver.Resolve(context.Background(), secretReference(cfg.Store.Redis.Password))
		if err != nil {
			return nil, fmt.Errorf("redis password: %w", err)
		}
		password = value
	}
	return redisadapter.NewRedis(redisadapter.RedisOptions{
		Address: cfg.Store.Redis.Address, Username: cfg.Store.Redis.Username, Password: password,
		DB: cfg.Store.Redis.DB, TLS: cfg.Store.Redis.TLS, KeyPrefix: cfg.Store.Redis.KeyPrefix,
		SessionTTL: cfg.Store.SessionTTL.Duration,
	}, clock...), nil
}

func secretReference(ref *config.SecretRef) secret.Reference {
	if ref == nil {
		return secret.Reference{}
	}
	return secret.Reference{Value: ref.Value, Env: ref.Env, File: ref.File}
}

func secretReferencePtr(ref *config.SecretRef) *secret.Reference {
	if ref == nil {
		return nil
	}
	value := secretReference(ref)
	return &value
}

func teamsTokenOptions(teamsCfg config.Teams, bot config.Bot, now func() time.Time) teams.TokenOptions {
	federatedTokenFile := bot.Auth.FederatedTokenFile
	if federatedTokenFile == "" {
		federatedTokenFile = os.Getenv("AZURE_FEDERATED_TOKEN_FILE")
	}
	return teams.TokenOptions{
		LoginAuthority: teamsCfg.LoginAuthority, ConnectorScope: teamsCfg.ConnectorScope,
		AppID: bot.AppID, TenantID: bot.TenantID, AuthType: bot.Auth.Type,
		ClientSecret: secretReferencePtr(bot.Auth.ClientSecret), FederatedTokenFile: federatedTokenFile,
		ManagedIdentityClientID: bot.Auth.ManagedIdentityClientID, Now: now,
	}
}

func agentOptions(cfg config.Agent, now func() time.Time) agent.Options {
	var endpoint *agent.Endpoint
	if cfg.Endpoint != nil {
		endpoint = &agent.Endpoint{URL: cfg.Endpoint.URL, Binding: cfg.Endpoint.Binding, ProtocolVersion: cfg.Endpoint.ProtocolVersion}
	}
	return agent.Options{
		CardURL: cfg.CardURL, Endpoint: endpoint, AllowCrossOriginInterfaces: cfg.AllowCrossOriginInterfaces,
		CardRefreshInterval: cfg.CardRefreshInterval.Duration, Headers: cfg.Headers, IdentityHeaders: cfg.IdentityHeaders,
		HITL: cfg.HITL, InputForms: cfg.InputForms, ServiceCredentials: cfg.Auth.Type == "bearer" || cfg.Auth.Type == "tokenFile" || cfg.Auth.Type == "oauth2ClientCredentials", Now: now,
	}
}

func agentAuthOptions(cfg config.AgentAuth, now func() time.Time) agent.AuthOptions {
	var oauth *agent.OAuth2Options
	if cfg.OAuth2 != nil {
		oauth = &agent.OAuth2Options{TokenURL: cfg.OAuth2.TokenURL, ClientID: cfg.OAuth2.ClientID, Scopes: cfg.OAuth2.Scopes, ClientSecret: secretReference(cfg.OAuth2.ClientSecret)}
	}
	var userJWT *agent.UserJWTOptions
	if cfg.UserJWT != nil {
		userJWT = &agent.UserJWTOptions{Issuer: cfg.UserJWT.Issuer, Audience: cfg.UserJWT.Audience, SigningKeyFile: cfg.UserJWT.SigningKeyFile, TTL: cfg.UserJWT.TTL.Duration, Subject: cfg.UserJWT.Subject, Now: now}
	}
	return agent.AuthOptions{Type: cfg.Type, Token: secretReferencePtr(cfg.Token), TokenFile: cfg.TokenFile, OAuth2: oauth, UserJWT: userJWT, Now: now}
}

// agentClient returns hc, or a copy whose transport waits up to timeout for the
// agent's first response byte, for agents that answer synchronously.
func agentClient(hc *http.Client, timeout time.Duration) *http.Client {
	if timeout <= 0 {
		return hc
	}
	if hc == nil {
		hc = http.DefaultClient
	}
	base, ok := hc.Transport.(*http.Transport)
	if hc.Transport == nil {
		base, ok = http.DefaultTransport.(*http.Transport)
	}
	if !ok {
		return hc
	}
	t := base.Clone()
	t.ResponseHeaderTimeout = timeout
	c := *hc
	c.Transport = t
	return &c
}
