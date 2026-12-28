// Package metrics defines the application-facing metrics port.
package metrics

import "time"

// Observer records application events without exposing a metrics backend.
type Observer interface {
	Activity(route, activityType, result string)
	AuthFailure(status string)
	Turn(route, outcome string, total, firstOutput time.Duration)
	Connector(op string, status int, d time.Duration)
	InFlight(delta float64)
	HTTPRequest(code string, d time.Duration)
	BuildInfo(version string)
}

type noopObserver struct{}

// NewNoop returns an Observer that discards all observations.
func NewNoop() Observer {
	return noopObserver{}
}

func (noopObserver) Activity(route, activityType, result string) {}

func (noopObserver) AuthFailure(status string) {}

func (noopObserver) Turn(route, outcome string, total, firstOutput time.Duration) {}

func (noopObserver) Connector(op string, status int, d time.Duration) {}

func (noopObserver) InFlight(delta float64) {}

func (noopObserver) HTTPRequest(code string, d time.Duration) {}

func (noopObserver) BuildInfo(version string) {}
