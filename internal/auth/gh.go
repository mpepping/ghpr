package auth

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// tokenVariables make `gh auth token` return their value instead of the stored
// credential of the active account.
var tokenVariables = []string{
	"GH_TOKEN",
	"GITHUB_TOKEN",
	"GH_ENTERPRISE_TOKEN",
	"GITHUB_ENTERPRISE_TOKEN",
}

// tokenFromGH asks the GitHub CLI for the stored token of the active account on
// host. The CLI reads the system credential store and renews expiring tokens.
//
// The command deliberately has no timeout or context: renewing rotates the
// stored credential, and killing gh halfway can log the user out.
func tokenFromGH(host string) (string, error) {
	path, err := exec.LookPath("gh")
	if err != nil {
		return "", fmt.Errorf("find the gh executable: %w", err)
	}

	command := exec.Command(path, "auth", "token", "--hostname", host)
	command.Env = withoutTokenVariables(os.Environ())
	output, err := command.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			if message := strings.TrimSpace(string(exit.Stderr)); message != "" {
				return "", fmt.Errorf("gh auth token: %s", message)
			}
		}
		return "", fmt.Errorf("gh auth token: %w", err)
	}

	token := strings.TrimSpace(string(output))
	if token == "" {
		return "", errors.New("gh auth token returned no token")
	}
	return token, nil
}

func withoutTokenVariables(environ []string) []string {
	kept := make([]string, 0, len(environ))
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		if !isTokenVariable(name) {
			kept = append(kept, entry)
		}
	}
	return kept
}

func isTokenVariable(name string) bool {
	for _, variable := range tokenVariables {
		// Windows environment variable names are case-insensitive.
		if strings.EqualFold(name, variable) {
			return true
		}
	}
	return false
}
