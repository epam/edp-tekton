package interceptor

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	triggersv1 "github.com/tektoncd/triggers/pkg/apis/triggers/v1beta1"
	"go.uber.org/zap"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"

	"github.com/epam/edp-tekton/pkg/event_processor/github"
	"github.com/epam/edp-tekton/pkg/internal/testtransport"
	"github.com/epam/edp-tekton/pkg/reporter/provider/types"
)

func gitServerWithPort(provider string) *codebaseApi.GitServer {
	return &codebaseApi.GitServer{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "git-server"},
		Spec: codebaseApi.GitServerSpec{
			GitProvider: provider,
			GitHost:     "git.example.com",
			HttpsPort:   8443,
			SecretRef:   &codebaseApi.GitServerSecretRef{Name: "ci-git-server"},
		},
	}
}

func TestEDPInterceptor_Process_GitHubEnterpriseHostWithPort(t *testing.T) {
	recorder := testtransport.Install(t, func(path string) string {
		if strings.HasSuffix(path, "/commits") {
			return `[{"commit": {"message": "fix"}}]`
		}

		return `{}`
	})

	gitServer := gitServerWithPort(codebaseApi.GitProviderGithub)

	i := newInterceptorWithRealProcessors(
		t, zap.NewNop().Sugar(), "",
		append(extensionTestObjects(gitServer, "/org/repo"), extensionTestSecret("ci-git-server"))...,
	)
	i.gitHubProcessor = github.NewEventProcessor(i.client, nil)

	resp := i.Process(context.Background(), &triggersv1.InterceptorRequest{
		Body: `{"number": 1, "repository": {"full_name": "org/repo", "name": "repo", "owner": {"login": "org"}},
		"pull_request": {"base": {"ref": "master"}, "head": {"ref": "feature", "sha": "abc123"}}}`,
		Header:            map[string][]string{"X-Github-Event": {"pull_request"}},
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

	gitServer := gitServerWithPort(codebaseApi.GitProviderGitlab)

	i := newInterceptorWithRealProcessors(
		t, zap.NewNop().Sugar(), "",
		append(extensionTestObjects(gitServer, "/org/repo"), extensionTestSecret("ci-git-server"))...,
	)

	setter := &fakeStatusSetter{}

	var gotHost string

	i.statusSetterFactory = func(_, host, _ string) (types.CommitStatusSetter, error) {
		gotHost = host

		return setter, nil
	}

	resp := i.Process(context.Background(), &triggersv1.InterceptorRequest{
		Body: `{"project": {"path_with_namespace": "org/repo"},
			"object_attributes": {"target_branch": "master", "last_commit": {"id": "abc123"}}}`,
		Header:            map[string][]string{"X-Gitlab-Event": {"Merge Request Hook"}},
		Context:           &triggersv1.TriggerContext{TriggerID: "namespace/default/triggers/name"},
		InterceptorParams: map[string]any{queuedStatusReportingParam: true},
	})
	require.True(t, resp.Continue, "status: %+v", resp.Status)

	assert.Equal(t, 1, setter.calls)
	assert.Equal(t, "git.example.com:8443", gotHost)
}
