package github

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"

	"github.com/epam/edp-tekton/pkg/event_processor"
	"github.com/epam/edp-tekton/pkg/internal/testtransport"
)

func TestGitHubEventProcessor_Process_APIHost(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, codebaseApi.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))

	hosts := []struct {
		name      string
		gitHost   string
		httpsPort int32
		wantAPI   string
	}{
		{"github.com", "github.com", 443, "https://api.github.com"},
		{"GitHub Enterprise Server", "ghe.example.com", 443, "https://ghe.example.com/api/v3"},
		{"GitHub Enterprise Server with a port", "ghe.example.com", 8443, "https://ghe.example.com:8443/api/v3"},
	}

	events := []struct {
		name      string
		eventType string
		body      string
		wantPaths []string
	}{
		{
			name:      "pull request",
			eventType: "pull_request",
			body: `{"number": 1, "repository": {"full_name": "o/r", "name": "r", "owner": {"login": "o"}},
				"pull_request": {"base": {"ref": "master"}, "head": {"ref": "feature"}}}`,
			wantPaths: []string{"/repos/o/r/pulls/1/commits"},
		},
		{
			name:      "comment",
			eventType: event_processor.GitHubEventTypeCommentAdded,
			body: `{"action": "created", "issue": {"number": 1, "pull_request": {"url": "u"}},
				"comment": {"body": "/recheck"},
				"repository": {"full_name": "o/r", "name": "r", "owner": {"login": "o"}}}`,
			wantPaths: []string{"/repos/o/r/pulls/1", "/repos/o/r/pulls/1/commits"},
		},
	}

	for _, host := range hosts {
		for _, event := range events {
			t.Run(host.name+" "+event.name, func(t *testing.T) {
				recorder := testtransport.Install(t, func(path string) string {
					if strings.HasSuffix(path, "/commits") {
						return `[{"commit": {"message": "fix"}}]`
					}

					return `{"number": 1, "base": {"ref": "master"}, "head": {"ref": "feature"}}`
				})

				objects := createTestKubeObjects()
				for _, object := range objects {
					if gitServer, ok := object.(*codebaseApi.GitServer); ok {
						gitServer.Spec.GitHost = host.gitHost
						gitServer.Spec.HttpsPort = host.httpsPort
					}
				}

				p := NewEventProcessor(fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build(), nil)
				body := []byte(event.body)

				_, err := p.Process(
					context.Background(), signedHeader(body, testWebhookSecret), body, "default", event.eventType,
				)
				require.NoError(t, err)

				want := make([]testtransport.Request, 0, len(event.wantPaths))
				for _, path := range event.wantPaths {
					want = append(want, testtransport.Request{
						Method: "GET", URL: host.wantAPI + path, Authorization: "Bearer ssh-privatekey",
					})
				}

				assert.Equal(t, want, recorder.Requests())
			})
		}
	}
}
