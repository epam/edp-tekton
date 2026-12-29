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
	tests := map[string]struct{ apiURL, host string }{
		codebaseApi.GitProviderGithub:    {"https://git.example.com/api/v3", "git.example.com"},
		codebaseApi.GitProviderGitlab:    {"https://git.example.com", "git.example.com"},
		codebaseApi.GitProviderBitbucket: {"https://api.bitbucket.org/2.0", "api.bitbucket.org"},
	}

	for gitProvider, tt := range tests {
		t.Run(gitProvider, func(t *testing.T) {
			i := &EDPInterceptor{statusSetterFactory: provider.NewCommitStatusSetter}

			testtransport.AssertRefusesRedirectedWrite(t, tt.host, http.MethodPost, "[]", extensionTestToken, func() error {
				return i.postQueuedCommitStatus(context.Background(), zap.NewNop().Sugar(), &event_processor.EventInfo{
					RepoPath: "/org/repo",
					GitServer: &gitserver.Info{
						Provider: gitProvider, APIURL: tt.apiURL, Token: extensionTestToken,
					},
					PullRequest: &event_processor.PullRequest{HeadSha: "abc123"},
				})
			})
		})
	}
}
