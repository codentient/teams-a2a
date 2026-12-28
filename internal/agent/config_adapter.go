package agent

import (
	"fmt"
	"net/http"
	"time"

	"github.com/codentient/teams-a2a/internal/httpx"
	"github.com/codentient/teams-a2a/internal/secret"
)

// NewCredentials constructs credential strategies from neutral adapter options.
func NewCredentials(cfg AuthOptions, resolver secret.Resolver, hc *http.Client) (Credentials, *UserJWTSigner, error) {
	hc = httpx.NoRedirects(hc)
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	switch cfg.Type {
	case "none":
		return noCredentials{}, nil, nil
	case "bearer":
		var ref secret.Reference
		if cfg.Token != nil {
			ref = *cfg.Token
		}
		return staticBearer{resolver: resolver, ref: ref}, nil, nil
	case "tokenFile":
		return &fileBearer{resolver: resolver, ref: secret.Reference{File: cfg.TokenFile}, now: now}, nil, nil
	case "oauth2ClientCredentials":
		if cfg.OAuth2 == nil {
			return nil, nil, fmt.Errorf("oauth2ClientCredentials requires oauth2 configuration")
		}
		return &clientCredentials{options: *cfg.OAuth2, resolver: resolver, hc: hc, now: now}, nil, nil
	case "userJWT":
		if cfg.UserJWT == nil {
			return nil, nil, fmt.Errorf("userJWT requires userJWT configuration")
		}
		options := *cfg.UserJWT
		if options.Now == nil {
			options.Now = now
		}
		s, err := NewUserJWTSigner(options)
		if err != nil {
			return nil, nil, err
		}
		return s, s, nil
	}
	return nil, nil, fmt.Errorf("unsupported agent auth type %q", cfg.Type)
}
