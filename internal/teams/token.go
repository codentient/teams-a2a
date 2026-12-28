package teams

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/codentient/teams-a2a/internal/httpx"
	"github.com/codentient/teams-a2a/internal/secret"
)

// TokenSource returns a bearer token for outbound Bot Connector calls.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

type tokenResponse struct {
	AccessToken string          `json:"access_token"`
	ExpiresIn   json.RawMessage `json:"expires_in"`
	ExpiresOn   json.RawMessage `json:"expires_on"`
	Error       string          `json:"error"`
	ErrorDesc   string          `json:"error_description"`
}

func (t *tokenResponse) lifetime(now time.Time) time.Duration {
	parse := func(raw json.RawMessage) int64 {
		s := strings.Trim(string(raw), `"`)
		var n int64
		_, _ = fmt.Sscan(s, &n)
		return n
	}
	if n := parse(t.ExpiresIn); n > 0 {
		return time.Duration(n) * time.Second
	}
	if n := parse(t.ExpiresOn); n > 0 {
		return time.Unix(n, 0).Sub(now)
	}
	return 5 * time.Minute
}

// cachingSource caches a token until shortly before it expires and collapses concurrent refreshes.
type cachingSource struct {
	fetch func(ctx context.Context) (string, time.Duration, error)
	now   func() time.Time

	mu     sync.Mutex
	token  string
	expiry time.Time
}

func (c *cachingSource) currentTime() time.Time {
	if c.now == nil {
		return time.Now()
	}
	return c.now()
}

func (c *cachingSource) Token(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && c.expiry.Sub(c.currentTime()) > 5*time.Minute {
		return c.token, nil
	}
	tok, ttl, err := c.fetch(ctx)
	if err != nil {
		if c.token != "" && c.expiry.Sub(c.currentTime()) > 30*time.Second {
			return c.token, nil // keep serving the still-valid token through an IdP blip
		}
		return "", err
	}
	c.token, c.expiry = tok, c.currentTime().Add(ttl)
	return tok, nil
}

func newCachingSource(fetch func(ctx context.Context) (string, time.Duration, error), now func() time.Time) *cachingSource {
	if now == nil {
		now = time.Now
	}
	return &cachingSource{fetch: fetch, now: now}
}

func postForm(ctx context.Context, hc *http.Client, endpoint string, form url.Values, now func() time.Time) (string, time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return doTokenRequest(hc, req, now)
}

func doTokenRequest(hc *http.Client, req *http.Request, now func() time.Time) (string, time.Duration, error) {
	if now == nil {
		now = time.Now
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	var tr tokenResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tr); err != nil {
		return "", 0, fmt.Errorf("token endpoint returned status %d with an unreadable body", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK || tr.AccessToken == "" {
		// error_description never contains the secret; it helps diagnose misconfiguration.
		return "", 0, fmt.Errorf("token endpoint status %d: %s %s", resp.StatusCode, tr.Error, tr.ErrorDesc)
	}
	return tr.AccessToken, tr.lifetime(now()), nil
}

// NewTokenSource builds the outbound credential for a bot according to its auth type.
func NewTokenSource(options TokenOptions, resolver secret.Resolver, hc *http.Client) (TokenSource, error) {
	hc = httpx.NoRedirects(hc)
	now := options.Now
	if now == nil {
		now = time.Now
	}
	tokenURL := strings.TrimRight(options.LoginAuthority, "/") + "/" + url.PathEscape(options.TenantID) + "/oauth2/v2.0/token"
	scope := options.ConnectorScope
	switch options.AuthType {
	case "clientSecret":
		if resolver == nil {
			return nil, errors.New("bot.auth.clientSecret: secret resolver is required")
		}
		ref := secret.Reference{}
		if options.ClientSecret != nil {
			ref = *options.ClientSecret
		}
		// Fail at startup on a missing env var or unmounted file; the value is re-read per fetch.
		if _, err := resolver.Resolve(context.Background(), ref); err != nil {
			return nil, fmt.Errorf("bot.auth.clientSecret: %w", err)
		}
		return newCachingSource(func(ctx context.Context) (string, time.Duration, error) {
			s, err := resolver.Resolve(ctx, ref)
			if err != nil {
				return "", 0, err
			}
			return postForm(ctx, hc, tokenURL, url.Values{
				"grant_type":    {"client_credentials"},
				"client_id":     {options.AppID},
				"client_secret": {s},
				"scope":         {scope},
			}, now)
		}, now), nil
	case "workloadIdentity":
		if resolver == nil {
			return nil, errors.New("workloadIdentity: secret resolver is required")
		}
		file := options.FederatedTokenFile
		if file == "" {
			return nil, errors.New("workloadIdentity needs bot.auth.federatedTokenFile")
		}
		return newCachingSource(func(ctx context.Context) (string, time.Duration, error) {
			assertion, err := resolver.Resolve(ctx, secret.Reference{File: file})
			if err != nil {
				return "", 0, fmt.Errorf("read federated token: %w", err)
			}
			return postForm(ctx, hc, tokenURL, url.Values{
				"grant_type":            {"client_credentials"},
				"client_id":             {options.AppID},
				"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"},
				"client_assertion":      {assertion},
				"scope":                 {scope},
			}, now)
		}, now), nil
	case "managedIdentity":
		clientID := options.ManagedIdentityClientID
		if clientID == "" {
			clientID = options.AppID
		}
		resource := strings.TrimSuffix(scope, "/.default")
		return newCachingSource(func(ctx context.Context) (string, time.Duration, error) {
			ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			q := url.Values{"api-version": {"2018-02-01"}, "resource": {resource}, "client_id": {clientID}}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet,
				"http://169.254.169.254/metadata/identity/oauth2/token?"+q.Encode(), nil)
			if err != nil {
				return "", 0, err
			}
			req.Header.Set("Metadata", "true")
			return doTokenRequest(hc, req, now)
		}, now), nil
	}
	return nil, fmt.Errorf("unsupported bot auth type %q", options.AuthType)
}
