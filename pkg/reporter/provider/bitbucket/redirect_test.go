package bitbucket

import (
	"context"
	"net/http"
	"testing"

	"github.com/epam/edp-tekton/pkg/internal/testtransport"
	"github.com/epam/edp-tekton/pkg/reporter/provider/types"
)

func TestNew_Redirect(t *testing.T) {
	upsert := func(strategy types.CommentStrategy) func() error {
		return func() error {
			return New("api-token").UpsertComment(
				context.Background(),
				types.PullRequestRef{RepoFullName: "o/r", Number: 1},
				types.Comment{Strategy: strategy, Marker: "marker"},
			)
		}
	}

	t.Run("refused read", func(t *testing.T) {
		testtransport.AssertRefusesRedirects(
			t, "api.bitbucket.org", http.StatusFound, "api-token", upsert(types.CommentStrategyUpdate))
	})
	t.Run("refused write", func(t *testing.T) {
		testtransport.AssertRefusesRedirects(
			t, "api.bitbucket.org", http.StatusTemporaryRedirect, "api-token", upsert(types.CommentStrategyNew))
	})
	t.Run("refused change of a write to a read", func(t *testing.T) {
		testtransport.AssertProviderRefusesRedirectedWrites(
			t, New("api-token"), "api.bitbucket.org", http.MethodPut,
			`{"values": [{"id": 9, "content": {"raw": "marker"}}]}`, "api-token")
	})
	t.Run("followed on the same host", func(t *testing.T) {
		testtransport.AssertFollowsRedirect(
			t, "api.bitbucket.org", "Bearer api-token", `{}`, upsert(types.CommentStrategyUpdate))
	})
}
