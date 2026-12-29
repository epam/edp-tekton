package interceptor

import (
	"context"
	"net/http"
	"testing"

	"go.uber.org/zap"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"

	"github.com/epam/edp-tekton/pkg/event_processor"
	"github.com/epam/edp-tekton/pkg/gitserver"
	"github.com/epam/edp-tekton/pkg/internal/testtransport"
	"github.com/epam/edp-tekton/pkg/reporter/provider"
)

func TestEDPInterceptor_PostQueuedCommitStatus_RedirectIsAnError(t *testing.T) {
	for gitProvider, apiHost := range map[string]string{
		codebaseApi.GitProviderGithub:    "git.example.com",
		codebaseApi.GitProviderGitlab:    "git.example.com",
		codebaseApi.GitProviderBitbucket: "api.bitbucket.org",
	} {
		t.Run(gitProvider, func(t *testing.T) {
			i := &EDPInterceptor{statusSetterFactory: provider.NewCommitStatusSetter}

			testtransport.AssertRefusesRedirectedWrite(t, apiHost, http.MethodPost, "[]", extensionTestToken, func() error {
				return i.postQueuedCommitStatus(context.Background(), zap.NewNop().Sugar(), &event_processor.EventInfo{
					RepoPath: "/org/repo",
					GitServer: &gitserver.Info{
						Provider: gitProvider, Host: "git.example.com", Token: extensionTestToken,
					},
					PullRequest: &event_processor.PullRequest{HeadSha: "abc123"},
				})
			})
		})
	}
}
