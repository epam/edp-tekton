package bitbucket

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"

	"github.com/epam/edp-tekton/pkg/event_processor"
)

func TestBitbucketEventProcessor_Process_WebhookSignature(t *testing.T) {
	t.Parallel()

	scheme := runtime.NewScheme()
	require.NoError(t, codebaseApi.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))

	events := []struct {
		name         string
		eventType    string
		body         string
		wantRequests int32
	}{
		{
			name:      "pull request",
			eventType: "pullrequest:created",
			body: `{"repository": {"full_name": "o/r"}, "comment": {"content": {"raw": "/recheck"}},
				"pullrequest": {"id": 1, "destination": {"branch": {"name": "master"}}}}`,
			wantRequests: 1,
		},
		{
			name:      "comment on a pull request",
			eventType: event_processor.BitbucketEventTypeCommentAdded,
			body: `{"repository": {"full_name": "o/r"}, "comment": {"content": {"raw": "/recheck"}},
				"pullrequest": {"id": 1, "destination": {"branch": {"name": "master"}}}}`,
			wantRequests: 1,
		},
	}

	tests := []struct {
		name       string
		header     func(body []byte) http.Header
		secretData map[string][]byte
		noSecret   bool
		wantErr    string
	}{
		{
			name:       "valid signature",
			header:     func(body []byte) http.Header { return signedHeader(body, testWebhookSecret) },
			secretData: map[string][]byte{"token": []byte("api-token"), "secretString": []byte(testWebhookSecret)},
		},
		{
			name:       "wrong signature",
			header:     func(body []byte) http.Header { return signedHeader(body, "other-secret") },
			secretData: map[string][]byte{"token": []byte("api-token"), "secretString": []byte(testWebhookSecret)},
			wantErr:    "webhook signature does not match",
		},
		{
			name:       "signature of another body",
			header:     func([]byte) http.Header { return signedHeader([]byte("{}"), testWebhookSecret) },
			secretData: map[string][]byte{"token": []byte("api-token"), "secretString": []byte(testWebhookSecret)},
			wantErr:    "webhook signature does not match",
		},
		{
			name:       "missing header",
			header:     func([]byte) http.Header { return nil },
			secretData: map[string][]byte{"token": []byte("api-token"), "secretString": []byte(testWebhookSecret)},
			wantErr:    "webhook signature header is missing",
		},
		{
			name:     "missing secret",
			header:   func(body []byte) http.Header { return signedHeader(body, testWebhookSecret) },
			noSecret: true,
			wantErr:  "failed to get GitServer secret",
		},
		{
			name:       "missing secretString",
			header:     func(body []byte) http.Header { return signedHeader(body, "") },
			secretData: map[string][]byte{"token": []byte("api-token")},
			wantErr:    "webhook secret is empty",
		},
		{
			name:       "empty secretString",
			header:     func(body []byte) http.Header { return signedHeader(body, "") },
			secretData: map[string][]byte{"token": []byte("api-token"), "secretString": {}},
			wantErr:    "webhook secret is empty",
		},
	}

	for _, event := range events {
		for _, tt := range tests {
			t.Run(event.name+"/"+tt.name, func(t *testing.T) {
				t.Parallel()

				var requests atomic.Int32

				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					assert.Equal(t, "Bearer api-token", r.Header.Get("Authorization"))
					w.Header().Set("Content-Type", "application/json")

					_, _ = w.Write([]byte(`{"values": [{"message": "fix"}]}`))
				}))
				t.Cleanup(server.Close)

				var objects []client.Object

				for _, object := range createTestKubeObjects() {
					if secret, ok := object.(*corev1.Secret); ok {
						if tt.noSecret {
							continue
						}

						secret.Data = tt.secretData
					}

					objects = append(objects, object)
				}

				p := NewEventProcessor(
					fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build(),
					&EventProcessorOptions{RestyClient: resty.New().SetBaseURL(server.URL)},
				)

				body := []byte(event.body)

				got, err := p.Process(context.Background(), tt.header(body), body, "default", event.eventType)

				if tt.wantErr == "" {
					require.NoError(t, err)
					assert.NotNil(t, got)
					assert.Equal(t, event.wantRequests, requests.Load(), "requests to the Git host")

					return
				}

				require.ErrorContains(t, err, tt.wantErr)
				assert.Nil(t, got)
				assert.Zero(t, requests.Load(), "requests to the Git host")
				assert.NotContains(t, err.Error(), testWebhookSecret)
				assert.NotContains(t, err.Error(), "api-token")
			})
		}
	}
}
