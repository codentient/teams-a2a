// Package secret resolves secret references from the host environment and filesystem.
package secret

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
)

// Reference identifies an inline, environment, or file-backed secret.
type Reference struct {
	Value string
	Env   string
	File  string
}

// Resolver resolves a secret reference.
type Resolver interface {
	Resolve(ctx context.Context, ref Reference) (string, error)
}

// EnvironmentResolver resolves references using the host environment and filesystem.
type EnvironmentResolver struct{}

// Resolve returns the secret value with surrounding whitespace removed from
// environment and file values. Files are re-read on every call so mounted
// secrets can rotate without a restart.
func (EnvironmentResolver) Resolve(_ context.Context, ref Reference) (string, error) {
	switch {
	case ref.Value != "":
		return ref.Value, nil
	case ref.Env != "":
		v, ok := os.LookupEnv(ref.Env)
		if !ok || strings.TrimSpace(v) == "" {
			return "", fmt.Errorf("environment variable %s is empty or unset", ref.Env)
		}
		return strings.TrimSpace(v), nil
	case ref.File != "":
		b, err := os.ReadFile(ref.File)
		if err != nil {
			return "", fmt.Errorf("read secret file: %w", err)
		}
		v := strings.TrimSpace(string(b))
		if v == "" {
			return "", fmt.Errorf("secret file %s is empty", ref.File)
		}
		return v, nil
	}
	return "", errors.New("secret not configured")
}
