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
		host string
		want string
	}{
		{"", "https://api.github.com/repos/o/r"},
		{"github.com", "https://api.github.com/repos/o/r"},
		{"GitHub.com", "https://api.github.com/repos/o/r"},
		{"github.com:8443", "https://api.github.com/repos/o/r"},
		{"ssh.github.com", "https://api.github.com/repos/o/r"},
		{"ghe.example.com", "https://ghe.example.com/api/v3/repos/o/r"},
		{"ghe.example.com:8443", "https://ghe.example.com:8443/api/v3/repos/o/r"},
		{"api.ghe.example.com", "https://api.ghe.example.com/api/v3/repos/o/r"},
		{"github.com.example.com", "https://github.com.example.com/api/v3/repos/o/r"},
	}

	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			recorder := testtransport.Install(t, func(string) string { return `{}` })

			client, err := NewClient(tt.host, "api-token")
			require.NoError(t, err)

			_, _, err = client.Repositories.Get(context.Background(), "o", "r")
			require.NoError(t, err)

			assert.Equal(t, []testtransport.Request{
				{Method: "GET", URL: tt.want, Authorization: "Bearer api-token"},
			}, recorder.Requests())
		})
	}
}

func TestNewClient_InvalidHost(t *testing.T) {
	t.Parallel()

	_, err := NewClient("ghe.example.com:port", "api-token")

	require.ErrorContains(t, err, `host "ghe.example.com:port"`)
	assert.NotContains(t, err.Error(), "api-token")
}

func TestNewClient_Redirect(t *testing.T) {
	const token = "api-token"

	hosts := map[string]string{
		"github.com":      "api.github.com",
		"ghe.example.com": "ghe.example.com",
	}

	for host, apiHost := range hosts {
		read := func() error {
			client, err := NewClient(host, token)
			require.NoError(t, err)

			_, _, err = client.Repositories.Get(context.Background(), "o", "r")

			return err
		}
		write := func() error {
			client, err := NewClient(host, token)
			require.NoError(t, err)

			_, _, err = client.Issues.CreateComment(context.Background(), "o", "r", 1, &github.IssueComment{})

			return err
		}

		t.Run(host+"/refused read", func(t *testing.T) {
			testtransport.AssertRefusesRedirects(t, apiHost, http.StatusFound, token, read)
		})
		t.Run(host+"/refused write", func(t *testing.T) {
			testtransport.AssertRefusesRedirects(t, apiHost, http.StatusTemporaryRedirect, token, write)
		})
		t.Run(host+"/followed on the same host", func(t *testing.T) {
			testtransport.AssertFollowsRedirect(t, apiHost, "Bearer "+token, "{}", read)
		})
	}
}
