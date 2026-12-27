package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/codentient/teams-a2a/internal/config"
	"github.com/codentient/teams-a2a/internal/secret"
)

func TestRedisPasswordUsesFileSecretResolver(t *testing.T) {
	mr := miniredis.RunT(t)
	mr.RequireAuth("s3cret")
	path := filepath.Join(t.TempDir(), "redis-password")
	if err := os.WriteFile(path, []byte("s3cret\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Store: config.Store{
		Type: "redis",
		Redis: config.Redis{
			Address:  mr.Addr(),
			Password: &config.SecretRef{File: path},
		},
	}}
	st, err := newStore(cfg, secret.EnvironmentResolver{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := st.Ping(ctx); err != nil {
		t.Fatalf("Redis password was not resolved from the file reference: %v", err)
	}
}
