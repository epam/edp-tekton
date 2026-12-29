package interceptor

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	triggersv1 "github.com/tektoncd/triggers/pkg/apis/triggers/v1beta1"
	"go.uber.org/zap"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"

	"github.com/epam/edp-tekton/pkg/event_processor/github"
	"github.com/epam/edp-tekton/pkg/internal/testtransport"
	"github.com/epam/edp-tekton/pkg/reporter/provider/types"
)

func TestEDPInterceptor_Process_GitHubEnterpriseHostWithPort(t *testing.T) {
	recorder := testtransport.Install(t, func(path string) string {
		if strings.HasSuffix(path, "/commits") {
			return `[{"commit": {"message": "fix"}}]`
		}

		return `{}`
	})

	gitServer := webhookTestGitServer(codebaseApi.GitProviderGithub)
	gitServer.Spec.URL = "https://git.example.com:8443"

	i := newInterceptorWithRealProcessors(
		t, zap.NewNop().Sugar(), "",
		append(extensionTestObjects(gitServer, "/org/repo"), extensionTestSecret("ci-git-server"))...,
	)
	i.gitHubProcessor = github.NewEventProcessor(i.client, nil)

	body := `{"number": 1, "repository": {"full_name": "org/repo", "name": "repo", "owner": {"login": "org"}},
		"pull_request": {"base": {"ref": "master"}, "head": {"ref": "feature", "sha": "abc123"}}}`

	resp := i.Process(context.Background(), &triggersv1.InterceptorRequest{
		Body: body,
		Header: map[string][]string{
			"X-Github-Event":      {"pull_request"},
			"X-Hub-Signature-256": {gitHubSignature(body)},
		},
		Context:           &triggersv1.TriggerContext{TriggerID: "namespace/default/triggers/name"},
		InterceptorParams: map[string]any{queuedStatusReportingParam: true},
	})
	require.True(t, resp.Continue, "status: %+v", resp.Status)

	const api = "https://git.example.com:8443/api/v3/repos/org/repo"

	assert.Equal(t, []testtransport.Request{
		{Method: "GET", URL: api + "/pulls/1/commits", Authorization: "Bearer " + extensionTestToken},
		{Method: "POST", URL: api + "/statuses/abc123", Authorization: "Bearer " + extensionTestToken},
	}, recorder.Requests())
}

func TestEDPInterceptor_Process_QueuedStatusHostWithPort(t *testing.T) {
	t.Parallel()

	gitServer := webhookTestGitServer(codebaseApi.GitProviderGitlab)
	gitServer.Spec.URL = "https://git.example.com:8443"

	i := newInterceptorWithRealProcessors(
		t, zap.NewNop().Sugar(), "",
		append(extensionTestObjects(gitServer, "/org/repo"), extensionTestSecret("ci-git-server"))...,
	)

	setter := &fakeStatusSetter{}

	var gotAPIURL string

	i.statusSetterFactory = func(_, apiURL, _ string) (types.CommitStatusSetter, error) {
		gotAPIURL = apiURL

		return setter, nil
	}

	resp := i.Process(context.Background(), &triggersv1.InterceptorRequest{
		Body: `{"project": {"path_with_namespace": "org/repo"},
			"object_attributes": {"target_branch": "master", "last_commit": {"id": "abc123"}}}`,
		Header: map[string][]string{
			"X-Gitlab-Event": {"Merge Request Hook"},
			"X-Gitlab-Token": {extensionTestWebhookSecret},
		},
		Context:           &triggersv1.TriggerContext{TriggerID: "namespace/default/triggers/name"},
		InterceptorParams: map[string]any{queuedStatusReportingParam: true},
	})
	require.True(t, resp.Continue, "status: %+v", resp.Status)

	assert.Equal(t, 1, setter.calls)
	assert.Equal(t, "https://git.example.com:8443", gotAPIURL)
}
