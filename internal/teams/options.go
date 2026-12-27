package teams

import (
	"time"

	"github.com/codentient/teams-a2a/internal/secret"
)

// TokenOptions contains the runtime settings needed to construct a Bot token source.
type TokenOptions struct {
	LoginAuthority          string
	ConnectorScope          string
	AppID                   string
	TenantID                string
	AuthType                string
	ClientSecret            *secret.Reference
	FederatedTokenFile      string
	ManagedIdentityClientID string
	Now                     func() time.Time
}
