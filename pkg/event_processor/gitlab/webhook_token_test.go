package gitlab

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"

	"github.com/epam/edp-tekton/pkg/event_processor"
)

func TestGitLabEventProcessor_Process_WebhookToken(t *testing.T) {
	t.Parallel()

	scheme := runtime.NewScheme()
	require.NoError(t, codebaseApi.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))

	events := []struct {
		name      string
		eventType string
		body      string
	}{
		{
			name:      "merge request",
			eventType: "Merge Request Hook",
			body: `{"project": {"path_with_namespace": "o/r"},
				"object_attributes": {"target_branch": "master", "last_commit": {"id": "abc"}}}`,
		},
		{
			name:      "note on a merge request",
			eventType: event_processor.GitLabEventTypeCommentAdded,
			body: `{"project": {"path_with_namespace": "o/r"}, "object_attributes": {"note": "/recheck"},
				"merge_request": {"target_branch": "master"}}`,
		},
		{
			name:      "note on an issue",
			eventType: event_processor.GitLabEventTypeCommentAdded,
			body:      `{"project": {"path_with_namespace": "o/r"}, "object_attributes": {"note": "/recheck"}}`,
		},
	}

	tests := []struct {
		name       string
		header     http.Header
		secretData map[string][]byte
		noSecret   bool
		wantErr    string
	}{
		{
			name:       "valid token",
			header:     http.Header{"X-Gitlab-Token": {testWebhookSecret}},
			secretData: map[string][]byte{"token": []byte("api-token"), "secretString": []byte(testWebhookSecret)},
		},
		{
			name:       "wrong token",
			header:     http.Header{"X-Gitlab-Token": {"other-secret"}},
			secretData: map[string][]byte{"token": []byte("api-token"), "secretString": []byte(testWebhookSecret)},
			wantErr:    "webhook signature does not match",
		},
		{
			name:       "missing header",
			secretData: map[string][]byte{"token": []byte("api-token"), "secretString": []byte(testWebhookSecret)},
			wantErr:    "webhook signature header is missing",
		},
		{
			name:     "missing secret",
			header:   http.Header{"X-Gitlab-Token": {testWebhookSecret}},
			noSecret: true,
			wantErr:  "failed to get GitServer secret",
		},
		{
			name:       "missing secretString",
			header:     http.Header{"X-Gitlab-Token": {testWebhookSecret}},
			secretData: map[string][]byte{"token": []byte("api-token")},
			wantErr:    "webhook secret is empty",
		},
		{
			name:       "empty secretString",
			header:     http.Header{"X-Gitlab-Token": {testWebhookSecret}},
			secretData: map[string][]byte{"token": []byte("api-token"), "secretString": {}},
			wantErr:    "webhook secret is empty",
		},
	}

	for _, event := range events {
		for _, tt := range tests {
			t.Run(event.name+"/"+tt.name, func(t *testing.T) {
				t.Parallel()

				var objects []client.Object

				for _, object := range withGitServer([]client.Object{createTestCodebase()}) {
					if secret, ok := object.(*corev1.Secret); ok {
						if tt.noSecret {
							continue
						}

						secret.Data = tt.secretData
					}

					objects = append(objects, object)
				}

				p := NewEventProcessor(
					fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build(), nil,
				)

				got, err := p.Process(context.Background(), tt.header, []byte(event.body), "default", event.eventType)

				if tt.wantErr == "" {
					require.NoError(t, err)
					assert.NotNil(t, got)

					return
				}

				require.ErrorContains(t, err, tt.wantErr)
				assert.Nil(t, got)
				assert.NotContains(t, err.Error(), testWebhookSecret)
				assert.NotContains(t, err.Error(), "api-token")
			})
		}
	}
}
