package secret

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnvironmentResolverResolve(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "secret")
	if err := os.WriteFile(file, []byte(" \nfrom-file\t "), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SECRET_X", " \tfrom-env\n")

	var resolver Resolver = EnvironmentResolver{}
	for _, tc := range []struct {
		name string
		ref  Reference
		want string
	}{
		{name: "inline", ref: Reference{Value: "s3cr3t-val"}, want: "s3cr3t-val"},
		{name: "environment", ref: Reference{Env: "SECRET_X"}, want: "from-env"},
		{name: "file", ref: Reference{File: file}, want: "from-file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolver.Resolve(context.Background(), tc.ref)
			if err != nil || got != tc.want {
				t.Errorf("Resolve() = %q, %v; want %q, nil", got, err, tc.want)
			}
		})
	}
}

func TestEnvironmentResolverRereadsFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "secret")
	resolver := EnvironmentResolver{}
	ref := Reference{File: file}

	for _, want := range []string{"first", "second"} {
		if err := os.WriteFile(file, []byte(want+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := resolver.Resolve(context.Background(), ref)
		if err != nil || got != want {
			t.Errorf("Resolve() = %q, %v; want %q, nil", got, err, want)
		}
	}
}

func TestEnvironmentResolverErrors(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, []byte(" \n\t"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("SECRET_TEST_UNSET", "")
	if err := os.Unsetenv("SECRET_TEST_UNSET"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SECRET_TEST_EMPTY", "")
	t.Setenv("SECRET_TEST_BLANK", " \n\t")

	for _, tc := range []struct {
		name string
		ref  Reference
		want string
	}{
		{name: "not configured", ref: Reference{}, want: "secret not configured"},
		{name: "unset environment", ref: Reference{Env: "SECRET_TEST_UNSET"}, want: "environment variable SECRET_TEST_UNSET is empty or unset"},
		{name: "empty environment", ref: Reference{Env: "SECRET_TEST_EMPTY"}, want: "environment variable SECRET_TEST_EMPTY is empty or unset"},
		{name: "blank environment", ref: Reference{Env: "SECRET_TEST_BLANK"}, want: "environment variable SECRET_TEST_BLANK is empty or unset"},
		{name: "missing file", ref: Reference{File: missing}, want: "read secret file"},
		{name: "empty file", ref: Reference{File: empty}, want: "secret file " + empty + " is empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := (EnvironmentResolver{}).Resolve(context.Background(), tc.ref)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Resolve() error = %v, want error containing %q", err, tc.want)
			}
		})
	}
}
