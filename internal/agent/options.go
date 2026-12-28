package agent

import (
	"time"

	"github.com/codentient/teams-a2a/internal/secret"
)

// Endpoint describes an agent interface without depending on configuration DTOs.
type Endpoint struct {
	URL             string
	Binding         string
	ProtocolVersion string
}

// Options contains the runtime settings needed by the agent adapter.
type Options struct {
	CardURL                    string
	Endpoint                   *Endpoint
	AllowCrossOriginInterfaces bool
	CardRefreshInterval        time.Duration
	Headers                    map[string]string
	IdentityHeaders            map[string]string
	HITL                       string
	InputForms                 bool
	ServiceCredentials         bool
	Now                        func() time.Time
}

// AuthOptions contains credential construction settings using neutral secret references.
type AuthOptions struct {
	Type      string
	Token     *secret.Reference
	TokenFile string
	OAuth2    *OAuth2Options
	UserJWT   *UserJWTOptions
	Now       func() time.Time
}

// OAuth2Options contains client-credentials settings and its client secret reference.
type OAuth2Options struct {
	TokenURL     string
	ClientID     string
	Scopes       []string
	ClientSecret secret.Reference
}

// UserJWTOptions contains settings for short-lived user tokens.
type UserJWTOptions struct {
	Issuer         string
	Audience       []string
	SigningKeyFile string
	TTL            time.Duration
	Subject        string
	Now            func() time.Time
}
