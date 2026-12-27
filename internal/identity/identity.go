// Package identity describes the end user on whose behalf the gateway calls an agent.
package identity

// User is the channel-neutral principal behind a turn. ID, Name, and TenantID are
// stable principal fields; Attributes carries adapter-specific identity values.
type User struct {
	ID         string
	Name       string
	TenantID   string
	Attributes map[string]string
}

// Field returns a named identity attribute. The standard fields are available as
// id, name, and tenantId; all other names are looked up in Attributes.
func (u User) Field(name string) string {
	switch name {
	case "id":
		return u.ID
	case "name":
		return u.Name
	case "tenantId":
		return u.TenantID
	default:
		return u.Attributes[name]
	}
}
