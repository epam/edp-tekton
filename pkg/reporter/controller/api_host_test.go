package controller

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"

	"github.com/epam/edp-tekton/pkg/internal/testtransport"
	"github.com/epam/edp-tekton/pkg/reporter"
	"github.com/epam/edp-tekton/pkg/reporter/collector"
	"github.com/epam/edp-tekton/pkg/reporter/formatter"
	"github.com/epam/edp-tekton/pkg/reporter/provider"
	providerTypes "github.com/epam/edp-tekton/pkg/reporter/provider/types"
)

func reconcileWithGitServer(t *testing.T, gitProvider, token string, newProvider ProviderFactory) {
	t.Helper()

	objects := append(gitObjects(), newPipelineRun(), newTaskRun())
	for _, object := range objects {
		if gitServer, ok := object.(*codebaseApi.GitServer); ok {
			gitServer.Spec.GitProvider = gitProvider
			gitServer.Spec.GitHost = "git.example.com"
			gitServer.Spec.HttpsPort = 8443
		}

		if secret, ok := object.(*corev1.Secret); ok {
			secret.Data["token"] = []byte(token)
		}
	}

	client := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(objects...).Build()

	r := NewPipelineRunReconciler(
		client,
		client,
		collector.New(client, stubLogFetcher{}),
		formatter.New(formatter.PortalLinkBuilder{}),
		newProvider,
		&reporter.Config{TailLines: 100, CommentStrategy: reporter.CommentStrategyNew, LogsEnabled: true},
	)

	_, err := r.Reconcile(context.Background(), reconcileRequest())
	require.NoError(t, err)
}

func TestReconcileUsesGitHubEnterpriseHostWithPort(t *testing.T) {
	recorder := testtransport.Install(t, func(string) string { return `{}` })

	reconcileWithGitServer(t, codebaseApi.GitProviderGithub, "gh-token", provider.New)

	assert.Equal(t, []testtransport.Request{{
		Method:        "POST",
		URL:           "https://git.example.com:8443/api/v3/repos/org/my-app/issues/7/comments",
		Authorization: "Bearer gh-token",
	}}, recorder.Requests())
}

func TestReconcileUsesATokenWithANewline(t *testing.T) {
	for gitProvider, comments := range map[string]string{
		codebaseApi.GitProviderGithub:    "https://git.example.com:8443/api/v3/repos/org/my-app/issues/7/comments",
		codebaseApi.GitProviderGitlab:    "https://git.example.com:8443/api/v4/projects/org%2Fmy-app/merge_requests/7/notes",
		codebaseApi.GitProviderBitbucket: "https://api.bitbucket.org/2.0/repositories/org/my-app/pullrequests/7/comments",
	} {
		t.Run(gitProvider, func(t *testing.T) {
			recorder := testtransport.Install(t, func(string) string { return `{}` })

			reconcileWithGitServer(t, gitProvider, "gh-token\n", provider.New)

			assert.Equal(t, []testtransport.Request{
				{Method: "POST", URL: comments, Authorization: "Bearer gh-token"},
			}, recorder.Requests())
		})
	}
}

func TestReconcilePassesGitLabHostWithPort(t *testing.T) {
	t.Parallel()

	gitProvider := &fakeProvider{}

	var gotHost string

	newProvider := func(_, host, _ string) (providerTypes.Provider, error) {
		gotHost = host

		return gitProvider, nil
	}

	reconcileWithGitServer(t, codebaseApi.GitProviderGitlab, "gl-token", newProvider)

	assert.Len(t, gitProvider.comments, 1)
	assert.Equal(t, "git.example.com:8443", gotHost)
}
