// Package githubapi builds the GitHub API client of a GitServer.
package githubapi

import (
	"fmt"
	"net/http"

	"github.com/google/go-github/v81/github"

	"github.com/epam/edp-tekton/pkg/redirect"
)

// NewClient takes the URL of GitServer.GetAPIURL. The task github-set-status has its own copy of that rule.
func NewClient(apiURL, token string) (*github.Client, error) {
	client, err := github.NewClient(&http.Client{Transport: &redirect.Guard{}}).
		WithAuthToken(token).
		WithEnterpriseURLs(apiURL, apiURL)
	if err != nil {
		return nil, fmt.Errorf("failed to configure the GitHub API URL: %w", err)
	}

	return client, nil
}
