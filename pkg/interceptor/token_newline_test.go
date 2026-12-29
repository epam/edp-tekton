package interceptor

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	triggersv1 "github.com/tektoncd/triggers/pkg/apis/triggers/v1beta1"
	"go.uber.org/zap"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"

	"github.com/epam/edp-tekton/pkg/event_processor/bitbucket"
	"github.com/epam/edp-tekton/pkg/event_processor/github"
	"github.com/epam/edp-tekton/pkg/internal/testtransport"
)

func TestEDPInterceptor_Process_TokenWithANewline(t *testing.T) {
	const (
		authorization = "Bearer " + extensionTestToken
		gitHubAPI     = "https://git.example.com/api/v3/repos/org/repo"
		gitLabAPI     = "https://git.example.com/api/v4/projects/org%2Frepo"
		bitbucketAPI  = "https://api.bitbucket.org/2.0/repositories/org/repo"
	)

	gitHubBody := `{"number": 1, "repository": {"full_name": "org/repo", "name": "repo", "owner": {"login": "org"}},
		"pull_request": {"base": {"ref": "master"}, "head": {"ref": "feature", "sha": "abc123"}}}`
	bitbucketBody := `{"repository": {"full_name": "org/repo"}, "pullrequest": {"id": 1,
		"destination": {"branch": {"name": "master"}}, "source": {"commit": {"hash": "abc123"}}}}`

	tests := map[string]struct {
		header map[string][]string
		body   string
		want   []testtransport.Request
	}{
		codebaseApi.GitProviderGithub: {
			header: map[string][]string{
				"X-Github-Event": {"pull_request"}, "X-Hub-Signature-256": {gitHubSignature(gitHubBody)},
			},
			body: gitHubBody,
			want: []testtransport.Request{
				{Method: http.MethodGet, URL: gitHubAPI + "/pulls/1/commits", Authorization: authorization},
				{Method: http.MethodPost, URL: gitHubAPI + "/statuses/abc123", Authorization: authorization},
			},
		},
		codebaseApi.GitProviderGitlab: {
			header: map[string][]string{
				"X-Gitlab-Event": {"Merge Request Hook"}, "X-Gitlab-Token": {extensionTestWebhookSecret},
			},
			body: `{"project": {"path_with_namespace": "org/repo"},
				"object_attributes": {"target_branch": "master", "last_commit": {"id": "abc123"}}}`,
			want: []testtransport.Request{
				{
					Method: http.MethodGet,
					URL: gitLabAPI + "/repository/commits/abc123/statuses" +
						"?name=Review+Pipeline&order_by=id&sort=desc",
					Authorization: authorization,
				},
				{Method: http.MethodPost, URL: gitLabAPI + "/statuses/abc123", Authorization: authorization},
			},
		},
		codebaseApi.GitProviderBitbucket: {
			header: map[string][]string{
				"X-Event-Key": {"pullrequest:created"}, "X-Hub-Signature": {gitHubSignature(bitbucketBody)},
			},
			body: bitbucketBody,
			want: []testtransport.Request{
				{
					Method:        http.MethodGet,
					URL:           bitbucketAPI + "/pullrequests/1/commits?fields=values.message&pagelen=1",
					Authorization: authorization,
				},
				{
					Method:        http.MethodPost,
					URL:           bitbucketAPI + "/commit/abc123/statuses/build",
					Authorization: authorization,
				},
			},
		},
	}

	for provider, tt := range tests {
		t.Run(provider, func(t *testing.T) {
			recorder := testtransport.Install(t, func(path string) string {
				switch {
				case !strings.HasSuffix(path, "/commits"):
					return `{}`
				case provider == codebaseApi.GitProviderGithub:
					return `[{"commit": {"message": "fix"}}]`
				default:
					return `{"values": [{"message": "fix"}]}`
				}
			})

			secret := extensionTestSecret("ci-git-server")
			secret.Data["token"] = []byte(extensionTestToken + "\n")

			i := newInterceptorWithRealProcessors(
				t, zap.NewNop().Sugar(), "",
				append(extensionTestObjects(webhookTestGitServer(provider), "/org/repo"), secret)...,
			)
			i.gitHubProcessor = github.NewEventProcessor(i.client, nil)
			i.bitbucketProcessor = bitbucket.NewEventProcessor(i.client, nil)

			resp := i.Process(context.Background(), &triggersv1.InterceptorRequest{
				Body:              tt.body,
				Header:            tt.header,
				Context:           &triggersv1.TriggerContext{TriggerID: "namespace/default/triggers/name"},
				InterceptorParams: map[string]any{queuedStatusReportingParam: true},
			})

			require.True(t, resp.Continue, "status: %+v", resp.Status)
			assert.Equal(t, tt.want, recorder.Requests())
		})
	}
}
