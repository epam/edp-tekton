package interceptor

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	gogithub "github.com/google/go-github/v81/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	triggersv1 "github.com/tektoncd/triggers/pkg/apis/triggers/v1beta1"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc/codes"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlClient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"

	"github.com/epam/edp-tekton/pkg/event_processor/bitbucket"
	"github.com/epam/edp-tekton/pkg/event_processor/gerrit"
	"github.com/epam/edp-tekton/pkg/event_processor/github"
	"github.com/epam/edp-tekton/pkg/event_processor/gitlab"
)

const (
	extensionTestToken         = "git-server-token"
	extensionTestWebhookSecret = "webhook-secret"
)

func gitHubSignature(body string) string {
	mac := hmac.New(sha256.New, []byte(extensionTestWebhookSecret))
	mac.Write([]byte(body))

	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func newInterceptorWithRealProcessors(
	t *testing.T,
	log *zap.SugaredLogger,
	gitHubAPI string,
	objects ...ctrlClient.Object,
) *EDPInterceptor {
	t.Helper()

	client := fake.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(objects...).Build()

	return NewEDPInterceptor(
		client,
		github.NewEventProcessor(client, &github.EventProcessorOptions{
			Logger: log,
			GitHubClient: func(string, string) (*gogithub.Client, error) {
				baseURL, err := url.Parse(gitHubAPI + "/")
				require.NoError(t, err)

				c := gogithub.NewClient(nil)
				c.BaseURL = baseURL

				return c, nil
			},
		}),
		gitlab.NewEventProcessor(client, log),
		gerrit.NewEventProcessor(client, log),
		bitbucket.NewEventProcessor(client, &bitbucket.EventProcessorOptions{Logger: log}),
		log,
	)
}

func extensionTestObjects(gitServer *codebaseApi.GitServer, gitURLPath string) []ctrlClient.Object {
	return []ctrlClient.Object{
		&codebaseApi.Codebase{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "demo"},
			Spec:       codebaseApi.CodebaseSpec{GitServer: gitServer.Name, GitUrlPath: gitURLPath},
		},
		&codebaseApi.CodebaseBranch{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "default",
				Name:      "demo-master",
				Labels:    map[string]string{codebaseApi.CodebaseLabel: "demo"},
			},
			Spec: codebaseApi.CodebaseBranchSpec{BranchName: "master"},
		},
		gitServer,
	}
}

func extensionTestSecret(name string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name},
		Data: map[string][]byte{
			"token":        []byte(extensionTestToken),
			"secretString": []byte(extensionTestWebhookSecret),
		},
	}
}

func TestEDPInterceptor_Process_GitServerExtensions(t *testing.T) {
	t.Parallel()

	gitHubAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/Org/My-App/pulls/1/commits" {
			http.NotFound(w, r)

			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"commit": {"message": "fix"}}]`))
	}))
	t.Cleanup(gitHubAPI.Close)

	tests := []struct {
		name       string
		header     map[string][]string
		body       string
		gitURLPath string
		gitServer  *codebaseApi.GitServer
		secret     *corev1.Secret
		want       map[string]string
	}{
		{
			name:   "github with secretRef",
			header: map[string][]string{"X-Github-Event": {"pull_request"}},
			body: `{"number": 1,
				"repository": {"full_name": "Org/My-App", "name": "My-App", "owner": {"login": "Org"},
					"clone_url": "https://payload.example.com/payload/repo.git"},
				"pull_request": {"base": {"ref": "master"}, "head": {"ref": "feature", "sha": "abc"}}}`,
			gitURLPath: "/Org/My-App",
			gitServer: &codebaseApi.GitServer{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "github-app"},
				Spec: codebaseApi.GitServerSpec{
					GitProvider: codebaseApi.GitProviderGithub,
					URL:         "https://github.com",
					SecretRef:   &codebaseApi.GitServerSecretRef{Name: "ci-github-app"},
				},
			},
			secret: extensionTestSecret("ci-github-app"),
			want: map[string]string{
				"name":       "github-app",
				"secretName": "ci-github-app",
				"cloneUrl":   "https://github.com/Org/My-App.git",
			},
		},
		{
			name: "gitlab with secretRef and another port",
			header: map[string][]string{
				"X-Gitlab-Event": {"Merge Request Hook"},
				"X-Gitlab-Token": {extensionTestWebhookSecret},
			},
			body: `{"project": {"path_with_namespace": "group/repo",
					"git_http_url": "https://payload.example.com/payload/repo.git"},
				"object_attributes": {"target_branch": "master", "last_commit": {"id": "abc"}}}`,
			gitURLPath: "/group/repo",
			gitServer: &codebaseApi.GitServer{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "gitlab"},
				Spec: codebaseApi.GitServerSpec{
					GitProvider: codebaseApi.GitProviderGitlab,
					URL:         "https://gitlab.example.com:8443",
					SecretRef:   &codebaseApi.GitServerSecretRef{Name: "ci-gitlab"},
				},
			},
			secret: extensionTestSecret("ci-gitlab"),
			want: map[string]string{
				"name":       "gitlab",
				"secretName": "ci-gitlab",
				"cloneUrl":   "https://gitlab.example.com:8443/group/repo.git",
			},
		},
		{
			name:       "gerrit with secretRef that has no secret",
			body:       `{"project": {"name": "team/demo"}, "change": {"branch": "master", "number": 7}}`,
			gitURLPath: "/team/demo",
			gitServer: &codebaseApi.GitServer{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "gerrit"},
				Spec: codebaseApi.GitServerSpec{
					GitProvider: codebaseApi.GitProviderGerrit,
					URL:         "https://gerrit.example.com",
					SecretRef:   &codebaseApi.GitServerSecretRef{Name: "ci-gerrit"},
				},
			},
			want: map[string]string{
				"name":       "gerrit",
				"secretName": "ci-gerrit",
				"cloneUrl":   "https://gerrit.example.com/team/demo.git",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			objects := extensionTestObjects(tt.gitServer, tt.gitURLPath)
			if tt.secret != nil {
				objects = append(objects, tt.secret)
			}

			i := newInterceptorWithRealProcessors(t, zap.NewNop().Sugar(), gitHubAPI.URL, objects...)

			if _, ok := tt.header["X-Github-Event"]; ok {
				tt.header["X-Hub-Signature-256"] = []string{gitHubSignature(tt.body)}
			}

			resp := i.Process(context.Background(), &triggersv1.InterceptorRequest{
				Body:    tt.body,
				Header:  tt.header,
				Context: &triggersv1.TriggerContext{TriggerID: "namespace/default/triggers/name"},
			})

			require.True(t, resp.Continue, "status: %+v", resp.Status)

			raw, err := json.Marshal(resp)
			require.NoError(t, err)
			assert.NotContains(t, string(raw), extensionTestToken)
			assert.NotContains(t, string(raw), extensionTestWebhookSecret)

			var wire struct {
				Extensions map[string]json.RawMessage `json:"extensions"`
			}

			require.NoError(t, json.Unmarshal(raw, &wire))

			var gitServer map[string]string

			require.NoError(t, json.Unmarshal(wire.Extensions["gitServer"], &gitServer))
			assert.Equal(t, tt.want, gitServer)

			keys := make([]string, 0, len(wire.Extensions))
			for key := range wire.Extensions {
				keys = append(keys, key)
			}

			assert.ElementsMatch(t, []string{
				"spec", "codebase", "targetBranch", "pullRequest", "codebasebranch", "pipelines", "serviceAccounts",
				"gitServer",
			}, keys)
		})
	}
}

func TestEDPInterceptor_Process_LogsUnreadableGitServerSecret(t *testing.T) {
	t.Parallel()

	gitServer := &codebaseApi.GitServer{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "gitlab"},
		Spec: codebaseApi.GitServerSpec{
			GitProvider: codebaseApi.GitProviderGitlab,
			URL:         "https://gitlab.example.com",
			SecretRef:   &codebaseApi.GitServerSecretRef{Name: "ci-gitlab-https"},
		},
	}

	core, logs := observer.New(zapcore.InfoLevel)

	i := newInterceptorWithRealProcessors(
		t, zap.New(core).Sugar(), "", extensionTestObjects(gitServer, "/group/repo")...,
	)

	resp := i.Process(context.Background(), &triggersv1.InterceptorRequest{
		Body: `{"project": {"path_with_namespace": "group/repo"},
			"object_attributes": {"target_branch": "master"}}`,
		Header: map[string][]string{
			"X-Gitlab-Event": {"Merge Request Hook"},
			"X-Gitlab-Token": {extensionTestWebhookSecret},
		},
		Context: &triggersv1.TriggerContext{TriggerID: "namespace/default/triggers/name"},
	})

	assert.False(t, resp.Continue)
	assert.Equal(t, codes.InvalidArgument, resp.Status.Code)

	entries := logs.FilterLevelExact(zapcore.ErrorLevel).All()
	require.Len(t, entries, 1)
	assert.Contains(t, entries[0].ContextMap()["error"], "failed to get GitServer secret ci-gitlab-https")
}

func TestEDPInterceptor_Process_RefusesGitServer(t *testing.T) {
	t.Parallel()

	const gitLabBody = `{"project": {"path_with_namespace": "group/repo"},
		"object_attributes": {"target_branch": "master", "last_commit": {"id": "abc"}}}`

	gitLabHeader := map[string][]string{
		"X-Gitlab-Event": {"Merge Request Hook"},
		"X-Gitlab-Token": {extensionTestWebhookSecret},
	}

	tests := []struct {
		name    string
		spec    codebaseApi.GitServerSpec
		header  map[string][]string
		body    string
		wantErr string
	}{
		{
			name:    "gitlab without secretRef",
			spec:    codebaseApi.GitServerSpec{GitProvider: codebaseApi.GitProviderGitlab, URL: "https://git.example.com"},
			header:  gitLabHeader,
			body:    gitLabBody,
			wantErr: "GitServer my-git has no secretRef",
		},
		{
			name: "gitlab without url",
			spec: codebaseApi.GitServerSpec{
				GitProvider: codebaseApi.GitProviderGitlab,
				SecretRef:   &codebaseApi.GitServerSecretRef{Name: "ci-git"},
			},
			header:  gitLabHeader,
			body:    gitLabBody,
			wantErr: "GitServer my-git has no url",
		},
		{
			name: "gerrit with a refused url",
			spec: codebaseApi.GitServerSpec{
				GitProvider: codebaseApi.GitProviderGerrit,
				URL:         "https://git.example.com/gerrit",
				SecretRef:   &codebaseApi.GitServerSecretRef{Name: "ci-git"},
			},
			body:    `{"project": {"name": "group/repo"}, "change": {"branch": "master", "number": 7}}`,
			wantErr: "GitServer my-git: spec.url must be",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			gitServer := &codebaseApi.GitServer{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "my-git"},
				Spec:       tt.spec,
			}

			core, logs := observer.New(zapcore.InfoLevel)

			i := newInterceptorWithRealProcessors(t, zap.New(core).Sugar(), "",
				append(extensionTestObjects(gitServer, "/group/repo"), extensionTestSecret("ci-git"))...)

			resp := i.Process(context.Background(), &triggersv1.InterceptorRequest{
				Body:    tt.body,
				Header:  tt.header,
				Context: &triggersv1.TriggerContext{TriggerID: "namespace/default/triggers/name"},
			})

			assert.False(t, resp.Continue)
			assert.Empty(t, resp.Extensions)

			entries := logs.FilterLevelExact(zapcore.ErrorLevel).All()
			require.Len(t, entries, 1)
			assert.Contains(t, entries[0].ContextMap()["error"], tt.wantErr)
		})
	}
}
