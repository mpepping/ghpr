package auth

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeGH puts a shell script named gh first on PATH.
func fakeGH(t *testing.T, script string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake gh is a shell script")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	t.Setenv("PATH", dir)
}

func TestTokenFromGHIgnoresTokenVariables(t *testing.T) {
	fakeGH(t, `echo "warning: this token will expire" >&2
echo "$* [$GH_TOKEN$GITHUB_TOKEN$GH_ENTERPRISE_TOKEN$GITHUB_ENTERPRISE_TOKEN]"
`)
	for _, name := range tokenVariables {
		t.Setenv(name, "from-env")
	}

	token, err := tokenFromGH("github.example.com")
	if err != nil {
		t.Fatalf("tokenFromGH() error = %v", err)
	}
	if want := "auth token --hostname github.example.com []"; token != want {
		t.Fatalf("tokenFromGH() = %q, want %q", token, want)
	}
}

func TestTokenFromGHReportsFailure(t *testing.T) {
	fakeGH(t, "echo 'the token has expired' >&2\nexit 1\n")

	_, err := tokenFromGH(DefaultHost)
	if err == nil || !strings.Contains(err.Error(), "the token has expired") {
		t.Fatalf("tokenFromGH() error = %v, want the message gh printed", err)
	}
}

func TestTokenFromGHRequiresExecutable(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	if _, err := tokenFromGH(DefaultHost); err == nil {
		t.Fatal("tokenFromGH() error = nil, want a missing executable error")
	}
}
