// Package agent wraps the A2A client for one configured agent: card discovery and
// refresh, origin pinning, credentials, identity propagation and extension negotiation.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2aclient/agentcard"
	"github.com/a2aproject/a2a-go/v2/a2acompat/a2av0"

	"github.com/codentient/teams-a2a/internal/domain"
	"github.com/codentient/teams-a2a/internal/httpx"
	"github.com/codentient/teams-a2a/internal/identity"
)

// HITLExtensionURI is kagent's human-in-the-loop A2A extension.
const HITLExtensionURI = "https://kagent.dev/extensions/hitl/v1"

// Agent is a long-lived handle on one remote A2A agent.
type Agent struct {
	cfg   Options
	creds Credentials
	hc    *http.Client
	now   func() time.Time

	mu        sync.Mutex
	card      *a2a.AgentCard
	fetchedAt time.Time
}

func New(cfg Options, creds Credentials, hc *http.Client) *Agent {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Agent{cfg: cfg, creds: creds, hc: httpx.NoRedirects(hc), now: now}
}

// cardParser accepts both A2A 1.0 cards and legacy 0.3 cards.
func cardParser(b []byte) (*a2a.AgentCard, error) {
	var probe struct {
		SupportedInterfaces json.RawMessage `json:"supportedInterfaces"`
		URL                 string          `json:"url"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		return nil, err
	}
	if len(probe.SupportedInterfaces) == 0 && probe.URL != "" {
		return a2av0.NewAgentCardParser()(b)
	}
	return agentcard.DefaultCardParser(b)
}

func sameOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if u.Scheme == "https" {
			return "443"
		}
		return "80"
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

// pinInterfaces applies the endpoint override or drops interfaces on a different origin
// than the card, so a tampered or misconfigured card cannot redirect our credentials.
func (a *Agent) pinInterfaces(card *a2a.AgentCard) (*a2a.AgentCard, error) {
	c := *card
	if ep := a.cfg.Endpoint; ep != nil {
		c.SupportedInterfaces = []*a2a.AgentInterface{{
			URL:             ep.URL,
			ProtocolBinding: a2a.TransportProtocol(ep.Binding),
			ProtocolVersion: a2a.ProtocolVersion(ep.ProtocolVersion),
		}}
		return &c, nil
	}
	if a.cfg.AllowCrossOriginInterfaces {
		return &c, nil
	}
	cardURL, err := url.Parse(a.cfg.CardURL)
	if err != nil {
		return nil, err
	}
	var kept []*a2a.AgentInterface
	for _, iface := range card.SupportedInterfaces {
		u, err := url.Parse(iface.URL)
		if err == nil && sameOrigin(u, cardURL) {
			kept = append(kept, iface)
		}
	}
	if len(kept) == 0 {
		return nil, fmt.Errorf("agent card at %s advertises no interface on the same origin; set agent.endpoint or allowCrossOriginInterfaces", a.cfg.CardURL)
	}
	c.SupportedInterfaces = kept
	return &c, nil
}

// getCard returns the cached card, refreshing it when its refresh interval elapsed.
func (a *Agent) getCard(ctx context.Context) (*a2a.AgentCard, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.card != nil && a.now().Sub(a.fetchedAt) < a.cfg.CardRefreshInterval {
		return a.card, nil
	}
	card, err := a.fetchCard(ctx)
	if err != nil {
		if a.card != nil {
			// Keep serving with the last good card; the agent itself may still be up.
			a.fetchedAt = a.now().Add(-a.cfg.CardRefreshInterval + 30*time.Second)
			return a.card, nil
		}
		return nil, err
	}
	a.card, a.fetchedAt = card, a.now()
	return card, nil
}

// get creates a call-scoped client. The interceptor belongs to this client so the
// explicit user cannot leak between concurrent turns through shared client state.
func (a *Agent) get(ctx context.Context, user identity.User, activateHITL bool) (*a2aclient.Client, *a2a.AgentCard, error) {
	client, card, _, err := a.getWithInputForms(ctx, user, activateHITL)
	return client, card, err
}

// getWithInputForms makes one negotiation decision from the same cached card
// used to construct the call. The returned offer is nil unless every prerequisite
// for input forms is satisfied.
func (a *Agent) getWithInputForms(ctx context.Context, user identity.User, activateHITL bool) (*a2aclient.Client, *a2a.AgentCard, *domain.InputOffer, error) {
	card, err := a.getCard(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	offer, inputForms := a.inputFormsOffer(ctx, card)
	client, err := a2aclient.NewFromCard(ctx, card,
		a2aclient.WithJSONRPCTransport(a.hc),
		a2aclient.WithRESTTransport(a.hc),
		a2av0.WithJSONRPCTransport(a2av0.JSONRPCTransportConfig{Client: a.hc}),
		a2aclient.WithCallInterceptors(&interceptor{agent: a, user: user, hitl: activateHITL && a.hitl(card), inputForms: inputForms}),
	)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("create a2a client: %w", err)
	}
	return client, card, offer, nil
}

func (a *Agent) fetchCard(ctx context.Context) (*a2a.AgentCard, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	resolver := &agentcard.Resolver{Client: a.hc, CardParser: cardParser}
	var opts []agentcard.ResolveOption
	for k, v := range a.cfg.Headers {
		opts = append(opts, agentcard.WithRequestHeader(k, v))
	}
	// Service credentials (not per-user ones) may be needed to read the card.
	if a.cfg.ServiceCredentials {
		authz, err := a.creds.Authorization(ctx, identity.User{})
		if err != nil {
			return nil, err
		}
		opts = append(opts, agentcard.WithRequestHeader("Authorization", authz))
	}
	card, err := resolver.Resolve(ctx, a.cfg.CardURL, opts...)
	if err != nil {
		return nil, fmt.Errorf("resolve agent card: %w", err)
	}
	return a.pinInterfaces(card)
}

func (a *Agent) neutralCard(card *a2a.AgentCard) *domain.AgentCard {
	if card == nil {
		return nil
	}
	return &domain.AgentCard{
		Name:       card.Name,
		Streaming:  card.Capabilities.Streaming,
		HITL:       a.hitl(card),
		InputForms: a.inputFormsAdvertised(card),
	}
}

// Card returns the current neutral agent card, fetching it if needed.
func (a *Agent) Card(ctx context.Context) (*domain.AgentCard, error) {
	card, err := a.getCard(ctx)
	if err != nil {
		return nil, err
	}
	return a.neutralCard(card), nil
}

func (a *Agent) hitlEnabled(advertised bool) bool {
	switch a.cfg.HITL {
	case "always":
		return true
	case "never":
		return false
	default:
		return advertised
	}
}

// HITL reports whether turns should request kagent's human-in-the-loop extension.
func (a *Agent) HITL(card *domain.AgentCard) bool {
	advertised := false
	if card != nil {
		advertised = card.HITL
	}
	return a.hitlEnabled(advertised)
}

func (a *Agent) hitl(card *a2a.AgentCard) bool {
	advertised := false
	if card != nil {
		advertised = slices.ContainsFunc(card.Capabilities.Extensions, func(e a2a.AgentExtension) bool {
			return e.URI == HITLExtensionURI
		})
	}
	return a.hitlEnabled(advertised)
}

// Stream sends a neutral message and yields neutral events. The SDK client also
// falls back to blocking SendMessage when the agent does not support streaming.
func (a *Agent) Stream(ctx context.Context, user identity.User, msg *domain.Message) iter.Seq2[domain.Event, error] {
	return func(yield func(domain.Event, error) bool) {
		wire, err := messageToA2A(msg)
		if err != nil {
			yield(nil, err)
			return
		}
		client, _, offer, err := a.getWithInputForms(ctx, user, true)
		if err != nil {
			yield(nil, err)
			return
		}
		defer func() { _ = client.Destroy() }()
		if err := applyInputFormsOutbound(wire, msg, offer); err != nil {
			yield(nil, err)
			return
		}
		for event, err := range client.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: wire}) {
			if err != nil {
				yield(nil, err)
				return
			}
			converted, err := eventFromA2A(event)
			if err != nil {
				yield(nil, err)
				return
			}
			annotateInputFormsEvent(converted, offer)
			if !yield(converted, nil) {
				return
			}
		}
	}
}

func (a *Agent) GetTask(ctx context.Context, user identity.User, id string) (*domain.Task, error) {
	client, _, offer, err := a.getWithInputForms(ctx, user, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Destroy() }()
	task, err := client.GetTask(ctx, &a2a.GetTaskRequest{ID: a2a.TaskID(id)})
	if err != nil {
		return nil, err
	}
	converted := taskFromA2A(task)
	annotateInputFormsTask(converted, offer)
	return converted, nil
}

func (a *Agent) Cancel(ctx context.Context, user identity.User, id string) error {
	client, _, err := a.get(ctx, user, false)
	if err != nil {
		return err
	}
	defer func() { _ = client.Destroy() }()
	_, err = client.CancelTask(ctx, &a2a.CancelTaskRequest{ID: a2a.TaskID(id)})
	return err
}

// interceptor attaches credentials, identity headers and extension activation to every call.
type interceptor struct {
	agent      *Agent
	user       identity.User
	hitl       bool
	inputForms bool
}

func (i *interceptor) Before(ctx context.Context, req *a2aclient.Request) (context.Context, any, error) {
	if req.ServiceParams == nil {
		req.ServiceParams = a2aclient.ServiceParams{}
	}
	authz, err := i.agent.creds.Authorization(ctx, i.user)
	if err != nil {
		return ctx, nil, fmt.Errorf("agent credentials: %w", err)
	}
	set := func(k, v string) { req.ServiceParams[strings.ToLower(k)] = []string{v} }
	for h, v := range i.agent.cfg.Headers {
		set(h, v)
	}
	for h, field := range i.agent.cfg.IdentityHeaders {
		// Always overwrite or clear, so a static header can never impersonate a user.
		if v := identityField(i.user, field); v != "" {
			set(h, v)
		} else {
			delete(req.ServiceParams, strings.ToLower(h))
		}
	}
	if authz != "" {
		set("Authorization", authz)
	}
	if i.hitl {
		req.ServiceParams.Append(a2a.SvcParamExtensions, HITLExtensionURI)
	}
	if i.inputForms {
		req.ServiceParams.Append(a2a.SvcParamExtensions, domain.InputFormsExtensionURI)
	} else {
		// A caller-supplied extension header must not activate forms when the
		// route, card, or chat offer did not qualify for negotiation.
		key := strings.ToLower(a2a.SvcParamExtensions)
		extensions := slices.DeleteFunc(req.ServiceParams[key], func(uri string) bool {
			return uri == domain.InputFormsExtensionURI
		})
		if len(extensions) == 0 {
			delete(req.ServiceParams, key)
		} else {
			req.ServiceParams[key] = extensions
		}
	}
	return ctx, nil, nil
}

func (i *interceptor) After(context.Context, *a2aclient.Response) error { return nil }

// ErrNotConfigured is returned when an agent handle is missing.
var ErrNotConfigured = errors.New("agent not configured")
