package gateway

import "time"

const (
	defaultMaxBodyBytes       int64 = 256 << 10
	defaultMaxConcurrentTurns       = 256
	defaultMaxTurnsPerUser          = 3
)

// Options contains the server settings needed by the inbound HTTP adapter.
type Options struct {
	MaxBodyBytes       int64
	MaxConcurrentTurns int
	MaxTurnsPerUser    int
	Now                func() time.Time
}

// RouteOptions contains the route policy needed by the inbound adapter.
type RouteOptions struct {
	Name               string
	BotAppID           string
	AllowedTenants     []string
	AllowedUsers       []string
	DenyGuests         bool
	SessionScope       string
	Welcome            string
	RateLimitPerMinute float64
	RateLimitBurst     int
	TurnTimeout        time.Duration
}
