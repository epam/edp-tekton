package redirect

import (
	"io"
	"net/http"
	"strings"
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
