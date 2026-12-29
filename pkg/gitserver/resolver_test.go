package gitserver

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	k8sErrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlClient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"

	"github.com/epam/edp-tekton/pkg/gitserver/signature"
)

const (
	testNamespace     = "krci"
	testWebhookSecret = "webhook-secret"
	// emptyObjectSignature is the HMAC-SHA256 of "{}" with testWebhookSecret.
	emptyObjectSignature = "sha256=38d7951cd02eab1b54d0e0e4257c279d640620961e1c438188bc252f3c6732db"
)

func newResolver(t *testing.T, objects ...ctrlClient.Object) *Resolver {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, codebaseApi.AddToScheme(scheme))

	return NewResolver(fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build(), nil)
}

func testCodebase() *codebaseApi.Codebase {
	return &codebaseApi.Codebase{
		ObjectMeta: metav1.ObjectMeta{Name: "my-app", Namespace: testNamespace},
		Spec:       codebaseApi.CodebaseSpec{GitServer: "github", GitUrlPath: "/Org/My-App"},
	}
}

func legacyGitServer() *codebaseApi.GitServer {
	return &codebaseApi.GitServer{
		ObjectMeta: metav1.ObjectMeta{Name: "github", Namespace: testNamespace},
		Spec: codebaseApi.GitServerSpec{
			GitHost:          "github.com",
			GitProvider:      codebaseApi.GitProviderGithub,
			GitUser:          "git",
			SshPort:          22,
			HttpsPort:        443,
			NameSshKeySecret: "ci-github",
		},
	}
}

func secretRefGitServer() *codebaseApi.GitServer {
	return &codebaseApi.GitServer{
		ObjectMeta: metav1.ObjectMeta{Name: "github", Namespace: testNamespace},
		Spec: codebaseApi.GitServerSpec{
			GitHost:     "github.com",
			GitProvider: codebaseApi.GitProviderGithub,
			GitUser:     "git",
			HttpsPort:   443,
			SecretRef:   &codebaseApi.GitServerSecretRef{Name: "ci-github-app"},
		},
	}
}

func tokenSecret(name, token string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
		Data:       map[string][]byte{"token": []byte(token), "secretString": []byte(testWebhookSecret)},
	}
}

func gitHubWebhook(body string) Webhook {
	return Webhook{
		Provider: codebaseApi.GitProviderGithub,
		Header:   http.Header{"X-Hub-Signature-256": {emptyObjectSignature}},
		Body:     []byte(body),
	}
}

func TestResolver_SecretField(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		gitServer *codebaseApi.GitServer
		secret    *corev1.Secret
		want      Info
	}{
		{
			name:      "nameSshKeySecret gives the SSH clone URL",
			gitServer: legacyGitServer(),
			secret:    tokenSecret("ci-github", "gh-token"),
			want: Info{
				Name:       "github",
				Provider:   codebaseApi.GitProviderGithub,
				Host:       "github.com",
				SecretName: "ci-github",
				CloneURL:   "ssh://git@github.com:22/Org/My-App",
				Token:      "gh-token",
			},
		},
		{
			name:      "secretRef gives the HTTPS clone URL",
			gitServer: secretRefGitServer(),
			secret:    tokenSecret("ci-github-app", "ghs-token"),
			want: Info{
				Name:       "github",
				Provider:   codebaseApi.GitProviderGithub,
				Host:       "github.com",
				SecretName: "ci-github-app",
				CloneURL:   "https://github.com/Org/My-App.git",
				Token:      "ghs-token",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			resolver := newResolver(t, testCodebase(), tt.gitServer, tt.secret)

			byCodebase, err := resolver.ResolveCodebase(context.Background(), testNamespace, "my-app")
			require.NoError(t, err)
			assert.Equal(t, "my-app", byCodebase.Codebase.Name)
			assert.Equal(t, &tt.want, byCodebase.GitServer)

			byRepository, err := resolver.ResolveRepository(
				context.Background(), testNamespace, "/org/my-app", gitHubWebhook("{}"),
			)
			require.NoError(t, err)
			assert.Equal(t, "my-app", byRepository.Codebase.Name)
			assert.Equal(t, &tt.want, byRepository.GitServer)
		})
	}
}

// The task init-autotests has its own copy of the URL rule: test_init_autotests.py runs the same cases.
func TestResolver_CloneURL(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile("testdata/clone_url.json")
	require.NoError(t, err)

	var tests []struct {
		Name       string                    `json:"name"`
		GitServer  codebaseApi.GitServerSpec `json:"gitServer"`
		GitURLPath string                    `json:"gitUrlPath"`
		CloneURL   string                    `json:"cloneUrl"`
	}

	require.NoError(t, json.Unmarshal(data, &tests))
	require.NotEmpty(t, tests)

	for _, tt := range tests {
		t.Run(tt.Name, func(t *testing.T) {
			t.Parallel()

			codebase := testCodebase()
			codebase.Spec.GitUrlPath = tt.GitURLPath

			gitServer := legacyGitServer()
			gitServer.Spec = tt.GitServer

			resolution, err := newResolver(t, codebase, gitServer, tokenSecret("ci-git-server", "token")).
				ResolveCodebase(context.Background(), testNamespace, "my-app")
			require.NoError(t, err)
			assert.Equal(t, tt.CloneURL, resolution.GitServer.CloneURL)
		})
	}
}

func TestResolver_HostHasTheHTTPSPort(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		gitServer *codebaseApi.GitServer
		secret    string
		port      int32
		want      string
	}{
		{"no port", secretRefGitServer(), "ci-github-app", 0, "git.example.com"},
		{"default port", secretRefGitServer(), "ci-github-app", 443, "git.example.com"},
		{"custom port", secretRefGitServer(), "ci-github-app", 8443, "git.example.com:8443"},
		{"custom port with the SSH clone URL", legacyGitServer(), "ci-github", 8443, "git.example.com:8443"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tt.gitServer.Spec.GitHost = "git.example.com"
			tt.gitServer.Spec.HttpsPort = tt.port

			resolution, err := newResolver(t, testCodebase(), tt.gitServer, tokenSecret(tt.secret, "token")).
				ResolveCodebase(context.Background(), testNamespace, "my-app")
			require.NoError(t, err)
			assert.Equal(t, tt.want, resolution.GitServer.Host)
		})
	}
}

func TestResolver_GerritResolvesWithoutSecret(t *testing.T) {
	t.Parallel()

	codebase := testCodebase()
	codebase.Spec.GitServer = "gerrit"
	codebase.Spec.GitUrlPath = "/my-app"

	gitServer := &codebaseApi.GitServer{
		ObjectMeta: metav1.ObjectMeta{Name: "gerrit", Namespace: testNamespace},
		Spec: codebaseApi.GitServerSpec{
			GitHost:          "gerrit.example.com",
			GitProvider:      codebaseApi.GitProviderGerrit,
			GitUser:          "edp-ci",
			SshPort:          30020,
			NameSshKeySecret: "ci-gerrit",
		},
	}

	resolution, err := newResolver(t, codebase, gitServer).
		ResolveRepository(context.Background(), testNamespace, "/my-app", Webhook{Provider: codebaseApi.GitProviderGerrit})
	require.NoError(t, err)

	assert.Equal(t, &Info{
		Name:       "gerrit",
		Provider:   codebaseApi.GitProviderGerrit,
		Host:       "gerrit.example.com",
		SecretName: "ci-gerrit",
		CloneURL:   "ssh://edp-ci@gerrit.example.com:30020/my-app",
	}, resolution.GitServer)
}

func TestResolver_PassesAnnotationsThrough(t *testing.T) {
	t.Parallel()

	annotations := map[string]string{"app.edp.epam.com/example": "false"}

	gitServer := legacyGitServer()
	gitServer.Annotations = annotations

	resolution, err := newResolver(t, testCodebase(), gitServer, tokenSecret("ci-github", "gh-token")).
		ResolveCodebase(context.Background(), testNamespace, "my-app")
	require.NoError(t, err)
	assert.Equal(t, annotations, resolution.GitServer.Annotations)
}

func TestResolver_TrimsTheToken(t *testing.T) {
	t.Parallel()

	resolution, err := newResolver(
		t, testCodebase(), secretRefGitServer(), tokenSecret("ci-github-app", " api-token\r\n"),
	).ResolveCodebase(context.Background(), testNamespace, "my-app")

	require.NoError(t, err)
	assert.Equal(t, "api-token", resolution.GitServer.Token)
}

func TestResolver_Errors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		objects      []ctrlClient.Object
		wantErr      string
		wantNotFound bool
	}{
		{
			name:         "codebase not found",
			wantErr:      "failed to get Codebase my-app",
			wantNotFound: true,
		},
		{
			name:         "gitserver not found",
			objects:      []ctrlClient.Object{testCodebase()},
			wantErr:      "failed to get GitServer github",
			wantNotFound: true,
		},
		{
			name:         "nameSshKeySecret secret not found",
			objects:      []ctrlClient.Object{testCodebase(), legacyGitServer()},
			wantErr:      "failed to get GitServer secret ci-github:",
			wantNotFound: true,
		},
		{
			name:         "secretRef secret not found",
			objects:      []ctrlClient.Object{testCodebase(), secretRefGitServer()},
			wantErr:      "failed to get GitServer secret ci-github-app:",
			wantNotFound: true,
		},
		{
			name:    "empty token",
			objects: []ctrlClient.Object{testCodebase(), legacyGitServer(), tokenSecret("ci-github", "")},
			wantErr: "token is empty in GitServer secret ci-github",
		},
		{
			name:    "token of white space only",
			objects: []ctrlClient.Object{testCodebase(), legacyGitServer(), tokenSecret("ci-github", " \r\n")},
			wantErr: "token is empty in GitServer secret ci-github",
		},
		{
			name: "missing token key",
			objects: []ctrlClient.Object{
				testCodebase(),
				secretRefGitServer(),
				&corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: "ci-github-app", Namespace: testNamespace},
					Data:       map[string][]byte{"id_rsa": []byte("key")},
				},
			},
			wantErr: "token is empty in GitServer secret ci-github-app",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := newResolver(t, tt.objects...).ResolveCodebase(context.Background(), testNamespace, "my-app")
			require.ErrorContains(t, err, tt.wantErr)
			assert.Equal(t, tt.wantNotFound, k8sErrors.IsNotFound(err))
		})
	}
}

func TestResolver_ResolveRepositoryErrors(t *testing.T) {
	t.Parallel()

	t.Run("no codebase for the repository", func(t *testing.T) {
		t.Parallel()

		_, err := newResolver(t, testCodebase()).ResolveRepository(
			context.Background(), testNamespace, "/org/other", gitHubWebhook("{}"),
		)
		require.ErrorContains(t, err, "codebase with repository path /org/other not found")
	})

	t.Run("secret not found names the secret", func(t *testing.T) {
		t.Parallel()

		_, err := newResolver(t, testCodebase(), secretRefGitServer()).
			ResolveRepository(
				context.Background(), testNamespace, "/org/my-app", gitHubWebhook("{}"),
			)
		require.ErrorContains(t, err, "failed to get GitServer secret ci-github-app:")
	})
}

type countingReader struct {
	ctrlClient.Reader
	reads int
}

func (r *countingReader) Get(
	ctx context.Context, key ctrlClient.ObjectKey, obj ctrlClient.Object, opts ...ctrlClient.GetOption,
) error {
	r.reads++

	return r.Reader.Get(ctx, key, obj, opts...)
}

func (r *countingReader) List(ctx context.Context, list ctrlClient.ObjectList, opts ...ctrlClient.ListOption) error {
	r.reads++

	return r.Reader.List(ctx, list, opts...)
}

func TestResolver_ResolveRepositoryRejectsUnsignedWebhookWithoutReads(t *testing.T) {
	t.Parallel()

	for _, provider := range []string{
		codebaseApi.GitProviderGithub,
		codebaseApi.GitProviderGitlab,
		codebaseApi.GitProviderBitbucket,
	} {
		t.Run(provider, func(t *testing.T) {
			t.Parallel()

			gitServer := secretRefGitServer()
			gitServer.Spec.GitProvider = provider

			resolver := newResolver(t, testCodebase(), gitServer, tokenSecret("ci-github-app", "token"))
			reader := &countingReader{Reader: resolver.reader}
			resolver.reader = reader

			resolution, err := resolver.ResolveRepository(
				context.Background(), testNamespace, "/org/my-app", Webhook{Provider: provider, Body: []byte("{}")},
			)
			require.ErrorIs(t, err, signature.ErrMissingHeader)
			assert.Nil(t, resolution)
			assert.Zero(t, reader.reads, "Kubernetes API reads")
		})
	}
}

func TestResolver_ResolveRepositoryChecksWebhook(t *testing.T) {
	t.Parallel()

	withoutWebhookSecret := tokenSecret("ci-github-app", "ghs-token")
	delete(withoutWebhookSecret.Data, "secretString")

	emptyWebhookSecret := tokenSecret("ci-github-app", "ghs-token")
	emptyWebhookSecret.Data["secretString"] = nil

	gerritWebhook := gitHubWebhook("{}")
	gerritWebhook.Provider = codebaseApi.GitProviderGerrit

	noProvider := gitHubWebhook("{}")
	noProvider.Provider = ""

	tests := []struct {
		name    string
		webhook Webhook
		secret  *corev1.Secret
		wantErr string
	}{
		{
			name:    "wrong signature",
			webhook: gitHubWebhook("{} "),
			secret:  tokenSecret("ci-github-app", "ghs-token"),
			wantErr: "failed to check the webhook with key secretString of GitServer secret ci-github-app",
		},
		{
			name:    "missing header",
			webhook: Webhook{Provider: codebaseApi.GitProviderGithub, Body: []byte("{}")},
			secret:  tokenSecret("ci-github-app", "ghs-token"),
			wantErr: "webhook signature header is missing",
		},
		{
			name:    "missing secretString",
			webhook: gitHubWebhook("{}"),
			secret:  withoutWebhookSecret,
			wantErr: "webhook secret is empty",
		},
		{
			name:    "empty secretString",
			webhook: gitHubWebhook("{}"),
			secret:  emptyWebhookSecret,
			wantErr: "webhook secret is empty",
		},
		{
			name:    "webhook of another provider",
			webhook: gerritWebhook,
			secret:  tokenSecret("ci-github-app", "ghs-token"),
			wantErr: `webhook provider "gerrit" does not match provider "github" of GitServer github`,
		},
		{
			name:    "webhook without a provider",
			webhook: noProvider,
			secret:  tokenSecret("ci-github-app", "ghs-token"),
			wantErr: `webhook signature is not supported for the git provider: ""`,
		},
		{
			name:    "signature is checked before the token",
			webhook: gitHubWebhook("{} "),
			secret:  tokenSecret("ci-github-app", ""),
			wantErr: "webhook signature does not match",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			resolution, err := newResolver(t, testCodebase(), secretRefGitServer(), tt.secret).
				ResolveRepository(context.Background(), testNamespace, "/org/my-app", tt.webhook)
			require.ErrorContains(t, err, tt.wantErr)
			assert.Nil(t, resolution)
			assert.NotContains(t, err.Error(), testWebhookSecret)
			assert.NotContains(t, err.Error(), "ghs-token")
		})
	}
}
