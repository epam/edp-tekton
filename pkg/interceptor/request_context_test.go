package interceptor

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/epam/edp-tekton/pkg/event_processor/mocks"
)

func TestEDPInterceptor_Execute_RequestWithoutContext(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"no context":   `{"body": "{}", "header": {"X-Event-Key": ["pullrequest:created"]}}`,
		"null context": `{"body": "{}", "context": null}`,
		"null request": `null`,
	}

	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			i := newInterceptor(t, &mocks.Processor{})

			resp, err := i.Execute(httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(body)))

			var httpErr HTTPError

			require.ErrorAs(t, err, &httpErr)
			assert.Equal(t, http.StatusBadRequest, httpErr.Status())
			assert.EqualError(t, err, "InterceptorRequest has no context")
			assert.Nil(t, resp)
		})
	}
}
