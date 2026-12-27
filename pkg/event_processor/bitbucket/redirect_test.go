package bitbucket

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"

	"github.com/epam/edp-tekton/pkg/internal/testtransport"
)

func TestNewEventProcessor_Redirect(t *testing.T) {
	const apiHost = "api.bitbucket.org"

	scheme := runtime.NewScheme()
	require.NoError(t, codebaseApi.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))

	p := NewEventProcessor(
		fake.NewClientBuilder().WithScheme(scheme).WithObjects(createTestKubeObjects()...).Build(), nil)
	body := []byte(`{"repository": {"full_name": "o/r"},
		"pullrequest": {"id": 1, "destination": {"branch": {"name": "master"}}}}`)

	process := func() error {
		_, err := p.Process(
			context.Background(), signedHeader(body, testWebhookSecret), body, "default", "pullrequest:created")

		return err
	}

	t.Run("refused", func(t *testing.T) {
		testtransport.AssertRefusesRedirects(t, apiHost, http.StatusFound, "test-token", process)
	})
	t.Run("followed on the same host", func(t *testing.T) {
		testtransport.AssertFollowsRedirect(
			t, apiHost, "Bearer test-token", `{"values": [{"message": "fix"}]}`, process)
	})
}
