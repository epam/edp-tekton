package githubapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/go-github/v81/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/epam/edp-tekton/pkg/internal/testtransport"
)

func TestNewClient(t *testing.T) {
	tests := []struct {
		apiURL string
		want   string
	}{
		{"https://api.github.com", "https://api.github.com/repos/o/r"},
		{"https://ghe.example.com/api/v3", "https://ghe.example.com/api/v3/repos/o/r"},
		{"https://ghe.example.com:8443/api/v3", "https://ghe.example.com:8443/api/v3/repos/o/r"},
		{"https://api.ghe.example.com/api/v3", "https://api.ghe.example.com/api/v3/repos/o/r"},
	}

	for _, tt := range tests {
		t.Run(tt.apiURL, func(t *testing.T) {
			recorder := testtransport.Install(t, func(string) string { return `{}` })

			client, err := NewClient(tt.apiURL, "api-token")
			require.NoError(t, err)

			_, _, err = client.Repositories.Get(context.Background(), "o", "r")
			require.NoError(t, err)

			assert.Equal(t, []testtransport.Request{
				{Method: "GET", URL: tt.want, Authorization: "Bearer api-token"},
			}, recorder.Requests())
		})
	}
}

func TestNewClient_InvalidURL(t *testing.T) {
	t.Parallel()

	_, err := NewClient("https://ghe.example.com:port/api/v3", "api-token")

	require.ErrorContains(t, err, "failed to configure the GitHub API URL")
	assert.NotContains(t, err.Error(), "api-token")
}

func TestNewClient_Redirect(t *testing.T) {
	const token = "api-token"

	apiURLs := map[string]string{
		"api.github.com":  "https://api.github.com",
		"ghe.example.com": "https://ghe.example.com/api/v3",
	}

	for apiHost, apiURL := range apiURLs {
		read := func() error {
			client, err := NewClient(apiURL, token)
			require.NoError(t, err)

			_, _, err = client.Repositories.Get(context.Background(), "o", "r")

			return err
		}
		write := func() error {
			client, err := NewClient(apiURL, token)
			require.NoError(t, err)

			_, _, err = client.Issues.CreateComment(context.Background(), "o", "r", 1, &github.IssueComment{})

			return err
		}

		t.Run(apiHost+"/refused read", func(t *testing.T) {
			testtransport.AssertRefusesRedirects(t, apiHost, http.StatusFound, token, read)
		})
		t.Run(apiHost+"/refused write", func(t *testing.T) {
			testtransport.AssertRefusesRedirects(t, apiHost, http.StatusTemporaryRedirect, token, write)
		})
		t.Run(apiHost+"/followed on the same host", func(t *testing.T) {
			testtransport.AssertFollowsRedirect(t, apiHost, "Bearer "+token, "{}", read)
		})
	}
}
