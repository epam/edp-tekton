package testtransport

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const movedPath = "/moved"

// AssertRefusesRedirects needs a host without a port. It replaces http.DefaultTransport: the test must not
// call t.Parallel.
func AssertRefusesRedirects(t *testing.T, host string, status int, secret string, call func() error) {
	t.Helper()

	for name, address := range map[string]string{
		"HTTP on the same host": "http://redirect-user:redirect-password@" + host,
		"HTTP on another host":  "http://redirect-user:redirect-password@other.example.com",
		"HTTPS on another host": "https://redirect-user:redirect-password@other.example.com",
		"HTTPS on another port": "https://redirect-user:redirect-password@" + host + ":8443",
	} {
		t.Run(name, func(t *testing.T) {
			recorder := install(t, func(req *http.Request) (int, string, string) {
				if req.URL.Path == movedPath {
					return http.StatusOK, "", "{}"
				}

				return status, address + movedPath + "?key=redirect-key", ""
			})

			err := call()

			assert.Len(t, recorder.Requests(), 1, "requests to the API and to the address of the redirect")
			require.ErrorContains(t, err, "refused the redirect from https://"+host+" to ")

			for _, text := range []string{secret, "redirect-user", "redirect-password", "redirect-key"} {
				assert.NotContains(t, err.Error(), text)
			}
		})
	}
}

// AssertFollowsRedirect replaces http.DefaultTransport: the test must not call t.Parallel.
func AssertFollowsRedirect(t *testing.T, host, authorization, body string, call func() error) {
	t.Helper()

	recorder := install(t, func(req *http.Request) (int, string, string) {
		switch {
		case req.URL.Path == movedPath:
			return http.StatusOK, "", body
		case req.Method == http.MethodGet:
			return http.StatusMovedPermanently, "https://" + host + movedPath, ""
		default:
			return http.StatusOK, "", "{}"
		}
	})

	require.NoError(t, call())
	assert.Contains(t, recorder.Requests(), Request{
		Method: http.MethodGet, URL: "https://" + host + movedPath, Authorization: authorization,
	})
}
