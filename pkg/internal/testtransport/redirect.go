package testtransport

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/epam/edp-tekton/pkg/reporter/provider/types"
)

type ReporterProvider interface {
	types.Provider
	types.CommitStatusSetter
}

const (
	https     = "https://"
	movedPath = "/moved"
)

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
			require.ErrorContains(t, err, "refused the redirect from "+https+host+" to ")

			for _, text := range []string{secret, "redirect-user", "redirect-password", "redirect-key"} {
				assert.NotContains(t, err.Error(), text)
			}
		})
	}
}

// AssertRefusesRedirectedWrite redirects each request with the given method to an address on the same host.
// A GET gets readBody. It replaces http.DefaultTransport: the test must not call t.Parallel.
func AssertRefusesRedirectedWrite(t *testing.T, host, method, readBody, secret string, call func() error) {
	t.Helper()

	for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther} {
		t.Run(fmt.Sprintf("%s %d", method, status), func(t *testing.T) {
			recorder := install(t, func(req *http.Request) (int, string, string) {
				switch req.Method {
				case method:
					return status, https + host + movedPath + "?key=redirect-key", ""
				case http.MethodGet:
					return http.StatusOK, "", readBody
				default:
					return http.StatusOK, "", "{}"
				}
			})

			err := call()

			require.ErrorContains(t, err, fmt.Sprintf(
				"refused the redirect from https://%s: status %d changes the %s request to a GET", host, status, method))
			assert.NotContains(t, err.Error(), secret)
			assert.NotContains(t, err.Error(), "redirect-key")

			requests := recorder.Requests()
			writes := 0

			for _, request := range requests {
				if request.Method == method {
					writes++
				}
			}

			assert.Equal(t, 1, writes, "requests with the method %s", method)
			assert.Equal(t, method, requests[len(requests)-1].Method, "the last request")
		})
	}
}

// AssertProviderRefusesRedirectedWrites needs a provider that uses http.DefaultTransport. comments is the answer
// of its comment list, with the text "marker" in one comment. The test must not call t.Parallel.
func AssertProviderRefusesRedirectedWrites(
	t *testing.T, provider ReporterProvider, host, updateMethod, comments, secret string,
) {
	t.Helper()

	upsert := func(strategy types.CommentStrategy) func() error {
		return func() error {
			return provider.UpsertComment(
				context.Background(),
				types.PullRequestRef{RepoFullName: "o/r", Number: 1},
				types.Comment{Strategy: strategy, Marker: "marker"},
			)
		}
	}

	for name, write := range map[string]struct {
		method string
		call   func() error
	}{
		"create comment": {http.MethodPost, upsert(types.CommentStrategyNew)},
		"update comment": {updateMethod, upsert(types.CommentStrategyUpdate)},
		"delete comment": {http.MethodDelete, upsert(types.CommentStrategyRecreate)},
		"commit status": {http.MethodPost, func() error {
			return provider.SetCommitStatus(
				context.Background(),
				types.CommitRef{RepoFullName: "o/r", Sha: "abc123"},
				types.CommitStatus{State: types.CommitStatePending},
			)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			AssertRefusesRedirectedWrite(t, host, write.method, comments, secret, write.call)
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
			return http.StatusMovedPermanently, https + host + movedPath, ""
		default:
			return http.StatusOK, "", "{}"
		}
	})

	require.NoError(t, call())
	assert.Contains(t, recorder.Requests(), Request{
		Method: http.MethodGet, URL: https + host + movedPath, Authorization: authorization,
	})
}
