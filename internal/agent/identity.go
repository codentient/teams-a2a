package agent

import "github.com/codentient/teams-a2a/internal/identity"

// identityField keeps the existing configuration names at the adapter boundary.
// The gateway supplies generic attributes such as teamsUserId; the stable principal
// fields cover the standard aadObjectId and userName mappings.
func identityField(user identity.User, name string) string {
	if value := user.Field(name); value != "" {
		return value
	}
	switch name {
	case "aadObjectId":
		return user.ID
	case "userName":
		return user.Name
	default:
		return ""
	}
}
