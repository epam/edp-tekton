// Package githubapi builds the GitHub API client of a GitServer.
package githubapi

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/google/go-github/v81/github"

	"github.com/epam/edp-tekton/pkg/redirect"
)

// NewClient returns a GitHub API client for host, authenticated with token.
//
//   - github.com, ssh.github.com, empty host: https://api.github.com. A port is ignored.
//   - Any other host[:port]: https://host[:port]/api/v3.
//
// The task github-set-status has the same host and path prefix rule.
func NewClient(host, token string) (*github.Client, error) {
	client := github.NewClient(&http.Client{Transport: &redirect.Guard{}}).WithAuthToken(token)

	if isPublic(host) {
		return client, nil
	}

	baseURL := fmt.Sprintf("https://%s/api/v3/", host)

	enterprise, err := client.WithEnterpriseURLs(baseURL, baseURL)
	if err != nil {
		return nil, fmt.Errorf("failed to configure GitHub Enterprise URL for host %q: %w", host, err)
	}

	return enterprise, nil
}

func isPublic(host string) bool {
	name, _, _ := strings.Cut(strings.ToLower(host), ":")

	return name == "" || name == "github.com" || name == "ssh.github.com"
}
