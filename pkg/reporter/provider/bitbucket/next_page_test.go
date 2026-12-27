package bitbucket

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/epam/edp-tekton/pkg/internal/testtransport"
	"github.com/epam/edp-tekton/pkg/reporter/provider/types"
)

func updateComment(p *Provider) error {
	return p.UpsertComment(
		context.Background(),
		types.PullRequestRef{RepoFullName: "o/r", Number: 1},
		types.Comment{Strategy: types.CommentStrategyUpdate, Marker: "marker"},
	)
}

func TestUpsertComment_NextPageOnAnotherServer(t *testing.T) {
	t.Parallel()

	for name, host := range map[string]string{
		"another port": "127.0.0.1",
		"another host": "localhost",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var requests atomic.Int32

			other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)

				_, _ = w.Write([]byte(`{}`))
			}))
			t.Cleanup(other.Close)

			nextPage := strings.Replace(other.URL, "127.0.0.1", host, 1)
			p := newTestProvider(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(commentsPage{Next: nextPage + "/comments?key=page-key"})
			}))

			err := updateComment(p)

			assert.Zero(t, requests.Load(), "requests to the other server")
			require.EqualError(t, err, "refused the next page of the Bitbucket comments on "+nextPage+
				": the token goes only to "+p.client.BaseURL)
		})
	}
}

func TestUpsertComment_NextPageOfTheCloudAPI(t *testing.T) {
	const (
		refused = "refused the next page of the Bitbucket comments on "
		rule    = ": the token goes only to https://api.bitbucket.org"
	)

	tests := map[string]struct {
		next    string
		wantErr string
	}{
		"default port": {
			next: "https://api.bitbucket.org:443/2.0/next",
		},
		"HTTP on the same host": {
			next:    "http://page-user:page-password@api.bitbucket.org/2.0/next?key=page-key",
			wantErr: refused + "http://api.bitbucket.org" + rule,
		},
		"HTTP on the HTTPS port": {
			next:    "http://api.bitbucket.org:443/2.0/next",
			wantErr: refused + "http://api.bitbucket.org:443" + rule,
		},
		"another port": {
			next:    "https://api.bitbucket.org:8443/2.0/next?key=page-key",
			wantErr: refused + "https://api.bitbucket.org:8443" + rule,
		},
		"API host in the user-info": {
			next:    "https://api.bitbucket.org@other.example.com/2.0/next?key=page-key",
			wantErr: refused + "https://other.example.com" + rule,
		},
		"address without a host": {
			next:    "/2.0/next?key=page-key",
			wantErr: refused + "an address that is not valid",
		},
		"address without a scheme": {
			next:    "//api.bitbucket.org/2.0/next",
			wantErr: refused + "an address that is not valid",
		},
		"address that is not valid": {
			next:    "https://page-user:page-password@api.bitbucket.org:port/2.0/next",
			wantErr: refused + "an address that is not valid",
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			recorder := testtransport.Install(t, func(path string) string {
				if path == "/2.0/repositories/o/r/pullrequests/1/comments" {
					return `{"next": "` + tt.next + `"}`
				}

				return `{"values": [{"id": 9, "content": {"raw": "marker"}}]}`
			})

			err := updateComment(New("api-token"))

			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				assert.Len(t, recorder.Requests(), 1)

				return
			}

			require.NoError(t, err)
			assert.Contains(t, recorder.Requests(), testtransport.Request{
				Method: http.MethodGet, URL: tt.next, Authorization: "Bearer api-token",
			})
		})
	}
}
