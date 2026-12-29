package interceptor

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	triggersv1 "github.com/tektoncd/triggers/pkg/apis/triggers/v1beta1"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc/codes"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"

	"github.com/epam/edp-tekton/pkg/gitserver/signature"
)

func webhookTestGitServer(provider string) *codebaseApi.GitServer {
	url := "https://git.example.com"
	if provider == codebaseApi.GitProviderBitbucket {
		url = "https://bitbucket.org"
	}

	return &codebaseApi.GitServer{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "git-server"},
		Spec: codebaseApi.GitServerSpec{
			GitProvider: provider,
			URL:         url,
			SecretRef:   &codebaseApi.GitServerSecretRef{Name: "ci-git-server"},
		},
	}
}

// A request without a provider header goes to the Gerrit processor, which has no signature.
func TestEDPInterceptor_Process_RejectsWebhookOfAnotherProvider(t *testing.T) {
	t.Parallel()

	const (
		gerritBody = `{"project": {"name": "org/repo"}, "change": {"branch": "master"}}`
		gitLabBody = `{"project": {"path_with_namespace": "org/repo"}, "object_attributes": {"target_branch": "master"}}`
	)

	tests := []struct {
		name     string
		provider string
		header   map[string][]string
		body     string
	}{
		{name: "gerrit event for github", provider: codebaseApi.GitProviderGithub, body: gerritBody},
		{name: "gerrit event for gitlab", provider: codebaseApi.GitProviderGitlab, body: gerritBody},
		{name: "gerrit event for bitbucket", provider: codebaseApi.GitProviderBitbucket, body: gerritBody},
		{
			name:     "gitlab event for github",
			provider: codebaseApi.GitProviderGithub,
			header: map[string][]string{
				"X-Gitlab-Event": {"Merge Request Hook"},
				"X-Gitlab-Token": {extensionTestWebhookSecret},
			},
			body: gitLabBody,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			objects := append(
				extensionTestObjects(webhookTestGitServer(tt.provider), "/org/repo"),
				extensionTestSecret("ci-git-server"),
			)

			resp := newInterceptorWithRealProcessors(t, zap.NewNop().Sugar(), "", objects...).
				Process(context.Background(), &triggersv1.InterceptorRequest{
					Body:    tt.body,
					Header:  tt.header,
					Context: &triggersv1.TriggerContext{TriggerID: "namespace/default/triggers/name"},
				})

			assert.False(t, resp.Continue)
			assert.Empty(t, resp.Extensions)
			assert.Equal(t, codes.InvalidArgument, resp.Status.Code)
			assert.Contains(t, resp.Status.Message, "does not match provider")
		})
	}
}

func TestEDPInterceptor_Execute_LogsNoWebhookSecret(t *testing.T) {
	t.Parallel()

	const (
		otherToken = "forged-token"
		digest     = "sha256=0123456789abcdef"
	)

	for _, token := range []string{extensionTestWebhookSecret, otherToken} {
		t.Run(token, func(t *testing.T) {
			t.Parallel()

			request, err := json.Marshal(&triggersv1.InterceptorRequest{
				Body: `{"project": {"path_with_namespace": "org/repo"}, "object_attributes": {"target_branch": "master"}}`,
				Header: map[string][]string{
					"X-Gitlab-Event":      {"Merge Request Hook"},
					"X-Gitlab-Token":      {token},
					"x-gitlab-token":      {token},
					"X-Hub-Signature":     {digest},
					"X-Hub-Signature-256": {digest},
					"Authorization":       {"Basic " + token},
				},
				Context: &triggersv1.TriggerContext{TriggerID: "namespace/default/triggers/name"},
			})
			require.NoError(t, err)

			core, logs := observer.New(zapcore.DebugLevel)

			objects := append(
				extensionTestObjects(webhookTestGitServer(codebaseApi.GitProviderGitlab), "/org/repo"),
				extensionTestSecret("ci-git-server"),
			)

			response, err := newInterceptorWithRealProcessors(t, zap.New(core).Sugar(), "", objects...).
				Execute(httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(request)))
			require.NoError(t, err)

			var resp triggersv1.InterceptorResponse

			require.NoError(t, json.Unmarshal(response, &resp))
			assert.Equal(t, token == extensionTestWebhookSecret, resp.Continue)
			assert.NotContains(t, string(response), token)

			dumped := false

			for _, entry := range logs.All() {
				line := entry.Message

				for _, value := range entry.ContextMap() {
					raw, err := json.Marshal(value)
					require.NoError(t, err)

					line += string(raw)
				}

				assert.NotContains(t, line, token)
				assert.NotContains(t, line, extensionTestToken)
				assert.NotContains(t, line, digest)

				dumped = dumped || bytes.Contains([]byte(line), []byte("Merge Request Hook"))
			}

			assert.True(t, dumped, "the request is logged at debug level")
		})
	}
}

func TestEDPInterceptor_Execute_RedactsEverySignatureHeader(t *testing.T) {
	t.Parallel()

	header := map[string][]string{"X-Other": {"value-other"}}
	for _, name := range signature.HeaderNames() {
		header[name] = []string{"value-" + name}
		header[strings.ToLower(name)] = []string{"value-" + name}
	}

	request, err := json.Marshal(&triggersv1.InterceptorRequest{
		Body:    `{}`,
		Header:  header,
		Context: &triggersv1.TriggerContext{TriggerID: "namespace/default/triggers/name"},
	})
	require.NoError(t, err)

	core, logs := observer.New(zapcore.DebugLevel)

	_, err = newInterceptorWithRealProcessors(t, zap.New(core).Sugar(), "").
		Execute(httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(request)))
	require.NoError(t, err)

	dumps := logs.FilterMessageSnippet("Interceptor request is").All()
	require.Len(t, dumps, 1)
	assert.Contains(t, dumps[0].Message, "value-other")

	for _, name := range signature.HeaderNames() {
		assert.Contains(t, dumps[0].Message, name)
		assert.NotContains(t, dumps[0].Message, "value-"+name)
	}
}

// A Trigger filters on the event header of its own provider. A second provider header would pass
// that filter with the signature of another provider.
func TestEDPInterceptor_Process_RejectsSeveralProviderHeaders(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		extra string
	}{
		{name: "github and gitlab", extra: "X-Github-Event"},
		{name: "bitbucket and gitlab", extra: "X-Event-Key"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			objects := append(
				extensionTestObjects(webhookTestGitServer(codebaseApi.GitProviderGitlab), "/org/repo"),
				extensionTestSecret("ci-git-server"),
			)

			// The GitLab part of the request is valid.
			resp := newInterceptorWithRealProcessors(t, zap.NewNop().Sugar(), "", objects...).
				Process(context.Background(), &triggersv1.InterceptorRequest{
					Body: `{"project": {"path_with_namespace": "org/repo"}, "object_attributes": {"target_branch": "master"}}`,
					Header: map[string][]string{
						"X-Gitlab-Event": {"Merge Request Hook"},
						"X-Gitlab-Token": {extensionTestWebhookSecret},
						tt.extra:         {"pull_request"},
					},
					Context: &triggersv1.TriggerContext{TriggerID: "namespace/default/triggers/name"},
				})

			assert.False(t, resp.Continue)
			assert.Empty(t, resp.Extensions)
			assert.Equal(t, codes.InvalidArgument, resp.Status.Code)
			assert.Contains(t, resp.Status.Message, "more than one git provider")
		})
	}
}
