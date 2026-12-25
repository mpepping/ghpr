// Package auth resolves credentials used to access GitHub.
package auth

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"gopkg.in/yaml.v3"
)

// DefaultHost is the GitHub host used when none is configured.
const DefaultHost = "github.com"

// errNoStoredToken reports that hosts.yml knows the host but does not hold a
// plain-text token for it. The GitHub CLI does this when the token lives in the
// system credential store, or when it is an expiring token.
var errNoStoredToken = errors.New("no OAuth token found")

// Token returns the token for the active github.com account. See TokenForHost.
func Token() (string, error) {
	return TokenForHost(DefaultHost)
}

// TokenForHost returns the token for the active account on host. GitHub
// Enterprise Server instances are stored under their own key in hosts.yml, so
// the host must be selected explicitly.
//
// When hosts.yml lists the host without a plain-text token, the GitHub CLI is
// asked for it. Environment variables are consulted only when hosts.yml does
// not exist.
func TokenForHost(host string) (string, error) {
	host = normalizeHost(host)
	path, err := hostsPath(runtime.GOOS, os.Getenv, os.UserHomeDir)
	if err != nil {
		return "", err
	}
	return tokenFromPath(path, host, os.Getenv, tokenFromGH)
}

// normalizeHost accepts values such as "https://github.example.com/" and
// reduces them to the bare hostname used as the hosts.yml key.
func normalizeHost(host string) string {
	host = strings.TrimSpace(host)
	if host == "" {
		return DefaultHost
	}
	host = strings.TrimPrefix(host, "https://")
	host = strings.TrimPrefix(host, "http://")
	host = strings.Trim(host, "/")
	if host == "" {
		return DefaultHost
	}
	return strings.ToLower(host)
}

// hostsPath mirrors how the GitHub CLI locates its configuration directory.
func hostsPath(goos string, getenv func(string) string, userHomeDir func() (string, error)) (string, error) {
	if configDir := strings.TrimSpace(getenv("GH_CONFIG_DIR")); configDir != "" {
		return filepath.Join(configDir, "hosts.yml"), nil
	}
	if configHome := strings.TrimSpace(getenv("XDG_CONFIG_HOME")); configHome != "" {
		return filepath.Join(configHome, "gh", "hosts.yml"), nil
	}
	if goos == "windows" {
		if appData := strings.TrimSpace(getenv("AppData")); appData != "" {
			return filepath.Join(appData, "GitHub CLI", "hosts.yml"), nil
		}
	}

	home, err := userHomeDir()
	if err != nil {
		return "", fmt.Errorf("find home directory for GitHub authentication: %w", err)
	}
	return filepath.Join(home, ".config", "gh", "hosts.yml"), nil
}

func tokenFromPath(
	path, host string,
	getenv func(string) string,
	ghToken func(host string) (string, error),
) (string, error) {
	contents, err := os.ReadFile(path)
	if err == nil {
		token, parseErr := tokenFromHosts(contents, host)
		if errors.Is(parseErr, errNoStoredToken) {
			token, ghErr := ghToken(host)
			if ghErr != nil {
				return "", fmt.Errorf("%w in %s, and asking the GitHub CLI for it failed: %w", parseErr, path, ghErr)
			}
			return token, nil
		}
		if parseErr != nil {
			return "", fmt.Errorf("read GitHub token from %s: %w", path, parseErr)
		}
		return token, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read GitHub authentication file %s: %w", path, err)
	}

	if token := strings.TrimSpace(getenv("GH_TOKEN")); token != "" {
		return token, nil
	}
	if token := strings.TrimSpace(getenv("GITHUB_TOKEN")); token != "" {
		return token, nil
	}
	return "", fmt.Errorf("GitHub token not found; configure %s or set GH_TOKEN or GITHUB_TOKEN", path)
}

func tokenFromHosts(contents []byte, wanted string) (string, error) {
	var hosts map[string]hostConfig
	if err := yaml.Unmarshal(contents, &hosts); err != nil {
		return "", fmt.Errorf("parse hosts.yml: %w", err)
	}

	host, ok := hosts[wanted]
	if !ok {
		return "", fmt.Errorf("hosts.yml has no %s entry", wanted)
	}

	if host.User != "" {
		if user, exists := host.Users[host.User]; exists {
			if token := strings.TrimSpace(user.OAuthToken); token != "" {
				return token, nil
			}
		}
	}
	if token := strings.TrimSpace(host.OAuthToken); token != "" {
		return token, nil
	}
	if len(host.Users) == 1 {
		for _, user := range host.Users {
			if token := strings.TrimSpace(user.OAuthToken); token != "" {
				return token, nil
			}
		}
	}

	if host.User != "" {
		return "", fmt.Errorf("%w for active %s user %q", errNoStoredToken, wanted, host.User)
	}
	return "", fmt.Errorf("%w for %s", errNoStoredToken, wanted)
}

type hostConfig struct {
	User       string                `yaml:"user"`
	OAuthToken string                `yaml:"oauth_token"`
	Users      map[string]userConfig `yaml:"users"`
}

type userConfig struct {
	OAuthToken string `yaml:"oauth_token"`
}
