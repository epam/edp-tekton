package github

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/epam/edp-tekton/pkg/internal/testtransport"
	"github.com/epam/edp-tekton/pkg/reporter/provider/types"
)

func TestSetCommitStatus_RefusedRedirectIsNotRetried(t *testing.T) {
	p, err := New("https://git.example.com/api/v3", "api-token")
	require.NoError(t, err)

	testtransport.AssertRefusesRedirects(t, "git.example.com", http.StatusTemporaryRedirect, "api-token",
		func() error {
			return p.SetCommitStatus(
				context.Background(),
				types.CommitRef{RepoFullName: "o/r", Sha: "abc123"},
				types.CommitStatus{State: types.CommitStatePending, Context: "Review Pipeline"},
			)
		})
}

func TestNew_RedirectOfAWriteIsRefused(t *testing.T) {
	p, err := New("https://git.example.com/api/v3", "api-token")
	require.NoError(t, err)

	testtransport.AssertProviderRefusesRedirectedWrites(
		t, p, "git.example.com", http.MethodPatch, `[{"id": 9, "body": "marker"}]`, "api-token")
}
