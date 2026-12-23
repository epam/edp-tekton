package signature

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"
)

// Vectors of the provider documentation:
// https://docs.github.com/en/webhooks/using-webhooks/validating-webhook-deliveries
// https://support.atlassian.com/bitbucket-cloud/docs/manage-webhooks/
const (
	docSecret = "It's a Secret to Everybody"

	gitHubBody      = "Hello, World!"
	gitHubSignature = "sha256=757107ea0eb2509fc211221cce984b8a37570b6d7586c22c46f4379c8b043e17"
	// gitHubSHA1 is the HMAC-SHA1 of gitHubBody with docSecret.
	gitHubSHA1 = "sha1=01dc10d0c83e72ed246219cdd91669667fe2ca59"

	bitbucketBody      = "Hello World!"
	bitbucketSignature = "sha256=a4771c39fbe90f317c7824e83ddef3caae9cb3d976c214ace1f2937e133263c9"
)

func TestVerify(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		provider string
		header   map[string]string
		body     string
		secret   string
		wantErr  error
	}{
		{
			name:     "github valid",
			provider: codebaseApi.GitProviderGithub,
			header:   map[string]string{"X-Hub-Signature-256": gitHubSignature},
			body:     gitHubBody,
			secret:   docSecret,
		},
		{
			name:     "github changed body",
			provider: codebaseApi.GitProviderGithub,
			header:   map[string]string{"X-Hub-Signature-256": gitHubSignature},
			body:     gitHubBody + " ",
			secret:   docSecret,
			wantErr:  ErrMismatch,
		},
		{
			name:     "github other secret",
			provider: codebaseApi.GitProviderGithub,
			header:   map[string]string{"X-Hub-Signature-256": gitHubSignature},
			body:     gitHubBody,
			secret:   "other",
			wantErr:  ErrMismatch,
		},
		{
			name:     "github missing header",
			provider: codebaseApi.GitProviderGithub,
			body:     gitHubBody,
			secret:   docSecret,
			wantErr:  ErrMissingHeader,
		},
		{
			name:     "github empty header",
			provider: codebaseApi.GitProviderGithub,
			header:   map[string]string{"X-Hub-Signature-256": ""},
			body:     gitHubBody,
			secret:   docSecret,
			wantErr:  ErrMissingHeader,
		},
		{
			name:     "github SHA-1 header only",
			provider: codebaseApi.GitProviderGithub,
			header:   map[string]string{"X-Hub-Signature": gitHubSHA1},
			body:     gitHubBody,
			secret:   docSecret,
			wantErr:  ErrMissingHeader,
		},
		{
			name:     "github SHA-1 value in the SHA-256 header",
			provider: codebaseApi.GitProviderGithub,
			header:   map[string]string{"X-Hub-Signature-256": gitHubSHA1},
			body:     gitHubBody,
			secret:   docSecret,
			wantErr:  ErrMismatch,
		},
		{
			name:     "github truncated signature",
			provider: codebaseApi.GitProviderGithub,
			header:   map[string]string{"X-Hub-Signature-256": gitHubSignature[:len("sha256=")+8]},
			body:     gitHubBody,
			secret:   docSecret,
			wantErr:  ErrMismatch,
		},
		{
			name:     "github signature without a digest",
			provider: codebaseApi.GitProviderGithub,
			header:   map[string]string{"X-Hub-Signature-256": "sha256="},
			body:     gitHubBody,
			secret:   docSecret,
			wantErr:  ErrMismatch,
		},
		{
			name:     "github signature is not hex",
			provider: codebaseApi.GitProviderGithub,
			header:   map[string]string{"X-Hub-Signature-256": "sha256=zz"},
			body:     gitHubBody,
			secret:   docSecret,
			wantErr:  ErrMismatch,
		},
		{
			// HMAC-SHA256 of an empty body with an empty key.
			name:     "github empty secret with a matching signature",
			provider: codebaseApi.GitProviderGithub,
			header: map[string]string{
				"X-Hub-Signature-256": "sha256=b613679a0814d9ec772f95d778c35fc5ff1697c493715653c6c712144292c5ad",
			},
			wantErr: ErrEmptySecret,
		},
		{
			name:     "bitbucket valid",
			provider: codebaseApi.GitProviderBitbucket,
			header:   map[string]string{"X-Hub-Signature": bitbucketSignature},
			body:     bitbucketBody,
			secret:   docSecret,
		},
		{
			name:     "bitbucket changed body",
			provider: codebaseApi.GitProviderBitbucket,
			header:   map[string]string{"X-Hub-Signature": bitbucketSignature},
			body:     gitHubBody,
			secret:   docSecret,
			wantErr:  ErrMismatch,
		},
		{
			name:     "bitbucket SHA-1 signature",
			provider: codebaseApi.GitProviderBitbucket,
			header:   map[string]string{"X-Hub-Signature": gitHubSHA1},
			body:     gitHubBody,
			secret:   docSecret,
			wantErr:  ErrMismatch,
		},
		{
			name:     "bitbucket missing header",
			provider: codebaseApi.GitProviderBitbucket,
			body:     bitbucketBody,
			secret:   docSecret,
			wantErr:  ErrMissingHeader,
		},
		{
			name:     "bitbucket empty secret",
			provider: codebaseApi.GitProviderBitbucket,
			header:   map[string]string{"X-Hub-Signature": bitbucketSignature},
			body:     bitbucketBody,
			wantErr:  ErrEmptySecret,
		},
		{
			name:     "gitlab valid",
			provider: codebaseApi.GitProviderGitlab,
			header:   map[string]string{"X-Gitlab-Token": docSecret},
			body:     "{}",
			secret:   docSecret,
		},
		{
			name:     "gitlab other token",
			provider: codebaseApi.GitProviderGitlab,
			header:   map[string]string{"X-Gitlab-Token": "other"},
			body:     "{}",
			secret:   docSecret,
			wantErr:  ErrMismatch,
		},
		{
			name:     "gitlab token prefix",
			provider: codebaseApi.GitProviderGitlab,
			header:   map[string]string{"X-Gitlab-Token": docSecret[:5]},
			body:     "{}",
			secret:   docSecret,
			wantErr:  ErrMismatch,
		},
		{
			name:     "gitlab missing header",
			provider: codebaseApi.GitProviderGitlab,
			body:     "{}",
			secret:   docSecret,
			wantErr:  ErrMissingHeader,
		},
		{
			name:     "gitlab empty secret and empty header",
			provider: codebaseApi.GitProviderGitlab,
			header:   map[string]string{"X-Gitlab-Token": ""},
			body:     "{}",
			wantErr:  ErrEmptySecret,
		},
		{
			name:     "blank secret",
			provider: codebaseApi.GitProviderGitlab,
			header:   map[string]string{"X-Gitlab-Token": "\n"},
			body:     "{}",
			secret:   "\n",
			wantErr:  ErrEmptySecret,
		},
		{
			name:     "gerrit has no signature",
			provider: codebaseApi.GitProviderGerrit,
			body:     "{}",
			secret:   docSecret,
			wantErr:  ErrUnsupportedProvider,
		},
		{
			name:    "empty provider",
			body:    "{}",
			secret:  docSecret,
			wantErr: ErrUnsupportedProvider,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			header := http.Header{}
			for key, value := range tt.header {
				header.Set(key, value)
			}

			err := Verify(tt.provider, header, []byte(tt.body), []byte(tt.secret))
			require.ErrorIs(t, err, tt.wantErr)

			if err == nil {
				return
			}

			if tt.secret == docSecret {
				assert.NotContains(t, err.Error(), tt.secret)
			}

			for _, value := range tt.header {
				if value != "" && value != "\n" {
					assert.NotContains(t, err.Error(), value)
				}
			}
		})
	}
}

func TestRequireHeader(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		provider string
		header   http.Header
		wantErr  error
	}{
		{
			name:     "github",
			provider: codebaseApi.GitProviderGithub,
			header:   http.Header{"X-Hub-Signature-256": {"unchecked"}},
		},
		{
			name:     "bitbucket",
			provider: codebaseApi.GitProviderBitbucket,
			header:   http.Header{"X-Hub-Signature": {"unchecked"}},
		},
		{
			name:     "gitlab",
			provider: codebaseApi.GitProviderGitlab,
			header:   http.Header{"X-Gitlab-Token": {"unchecked"}},
		},
		{
			name:     "nil header",
			provider: codebaseApi.GitProviderGithub,
			wantErr:  ErrMissingHeader,
		},
		{
			name:     "empty value",
			provider: codebaseApi.GitProviderGitlab,
			header:   http.Header{"X-Gitlab-Token": {""}},
			wantErr:  ErrMissingHeader,
		},
		{
			name:     "header of another provider",
			provider: codebaseApi.GitProviderGithub,
			header:   http.Header{"X-Hub-Signature": {"unchecked"}, "X-Gitlab-Token": {"unchecked"}},
			wantErr:  ErrMissingHeader,
		},
		{
			name:     "gerrit",
			provider: codebaseApi.GitProviderGerrit,
			header:   http.Header{"X-Hub-Signature-256": {"unchecked"}},
			wantErr:  ErrUnsupportedProvider,
		},
		{
			name:    "empty provider",
			wantErr: ErrUnsupportedProvider,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			require.ErrorIs(t, RequireHeader(tt.provider, tt.header), tt.wantErr)
		})
	}
}

func TestHeaderNames(t *testing.T) {
	t.Parallel()

	assert.ElementsMatch(t, []string{"X-Hub-Signature-256", "X-Hub-Signature", "X-Gitlab-Token"}, HeaderNames())
}
