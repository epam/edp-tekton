package redirect

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roundTripper func(req *http.Request) *http.Response

func (f roundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req), nil
}

type body struct {
	io.Reader
	closed bool
}

func (b *body) Close() error {
	b.closed = true

	return nil
}

func TestGuard(t *testing.T) {
	t.Parallel()

	const (
		refusedPrefix = "refused the redirect from https://git.example.com to "
		rule          = ": the token goes only to HTTPS on the same host and port"
	)

	tests := map[string]struct {
		location  string
		wantHost  string
		wantError string
	}{
		"relative address": {
			location: "/moved",
			wantHost: "git.example.com",
		},
		"default port and user-info": {
			location: "https://usr:s3cret@GIT.example.com:443/moved",
			wantHost: "GIT.example.com:443",
		},
		"another HTTPS host": {
			location:  "https://usr:s3cret@other.example.com/moved?sig=s3cret",
			wantError: refusedPrefix + "https://other.example.com" + rule,
		},
		"another port": {
			location:  "https://git.example.com:8443/moved",
			wantError: refusedPrefix + "https://git.example.com:8443" + rule,
		},
		"HTTP on the default port": {
			location:  "http://usr:s3cret@git.example.com/moved?sig=s3cret",
			wantError: refusedPrefix + "http://git.example.com" + rule,
		},
		"HTTP on the same port": {
			location:  "http://git.example.com:443/moved",
			wantError: refusedPrefix + "http://git.example.com:443" + rule,
		},
		"address that is not valid": {
			location:  "https://usr:s3cret@git.example.com:port/moved",
			wantError: refusedPrefix + "an address that is not valid",
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			redirectBody := &body{Reader: strings.NewReader("")}
			guard := &Guard{Base: roundTripper(func(req *http.Request) *http.Response {
				if strings.HasPrefix(req.URL.Path, "/moved") {
					return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}
				}

				return &http.Response{
					StatusCode: http.StatusPermanentRedirect,
					Header:     http.Header{"Location": {tt.location}},
					Body:       redirectBody,
					Request:    req,
				}
			})}

			resp, err := (&http.Client{Transport: guard}).Get("https://git.example.com/o/app")

			assert.True(t, redirectBody.closed)

			if tt.wantError != "" {
				require.ErrorIs(t, err, ErrRefused)
				assert.Equal(t, `Get "https://git.example.com/o/app": `+tt.wantError, err.Error())

				return
			}

			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, tt.wantHost, resp.Request.URL.Host)
			assert.Nil(t, resp.Request.URL.User)
		})
	}
}

func TestGuard_RedirectWithoutAddress(t *testing.T) {
	t.Parallel()

	guard := &Guard{Base: roundTripper(func(req *http.Request) *http.Response {
		return &http.Response{StatusCode: http.StatusFound, Body: http.NoBody, Request: req}
	})}

	resp, err := (&http.Client{Transport: guard}).Get("https://git.example.com")

	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusFound, resp.StatusCode)
}

func TestGuard_RedirectOnTheSameHost(t *testing.T) {
	t.Parallel()

	tests := []struct {
		method  string
		status  int
		refused bool
	}{
		{method: http.MethodGet, status: http.StatusMovedPermanently},
		{method: http.MethodGet, status: http.StatusFound},
		{method: http.MethodGet, status: http.StatusSeeOther},
		{method: http.MethodHead, status: http.StatusFound},
		{method: http.MethodPost, status: http.StatusMovedPermanently, refused: true},
		{method: http.MethodPost, status: http.StatusFound, refused: true},
		{method: http.MethodPost, status: http.StatusSeeOther, refused: true},
		{method: http.MethodPut, status: http.StatusMovedPermanently, refused: true},
		{method: http.MethodPatch, status: http.StatusFound, refused: true},
		{method: http.MethodDelete, status: http.StatusSeeOther, refused: true},
		{method: http.MethodPost, status: http.StatusTemporaryRedirect},
		{method: http.MethodPut, status: http.StatusPermanentRedirect},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s %d", tt.method, tt.status), func(t *testing.T) {
			t.Parallel()

			var requests atomic.Int32

			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)

				if r.URL.Path == "/moved" {
					assert.Equal(t, tt.method, r.Method)

					return
				}

				http.Redirect(w, r, "/moved?sig=s3cret", tt.status)
			}))
			t.Cleanup(server.Close)

			req, err := http.NewRequest(tt.method, server.URL+"/o/app", http.NoBody)
			require.NoError(t, err)

			resp, err := (&http.Client{Transport: &Guard{Base: server.Client().Transport}}).Do(req)

			if !tt.refused {
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
				assert.Equal(t, http.StatusOK, resp.StatusCode)
				assert.EqualValues(t, 2, requests.Load())

				return
			}

			require.ErrorIs(t, err, ErrRefused)
			require.ErrorContains(t, err, fmt.Sprintf(
				"refused the redirect from %s: status %d changes the %s request to a GET", server.URL, tt.status, tt.method))
			assert.NotContains(t, err.Error(), "s3cret")
			assert.EqualValues(t, 1, requests.Load())
		})
	}
}
