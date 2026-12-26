// Package testtransport records the requests that a test sends through http.DefaultTransport.
package testtransport

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

type Request struct {
	Method        string
	URL           string
	Authorization string
}

type Recorder struct {
	respond func(req *http.Request) (status int, location, body string)

	mu       sync.Mutex
	requests []Request
}

// Install replaces http.DefaultTransport until the end of the test. Each response has status 200 and the
// JSON body that respond returns for the URL path. The test must not call t.Parallel.
func Install(t *testing.T, respond func(path string) string) *Recorder {
	t.Helper()

	return install(t, func(req *http.Request) (int, string, string) {
		return http.StatusOK, "", respond(req.URL.Path)
	})
}

func install(t *testing.T, respond func(req *http.Request) (status int, location, body string)) *Recorder {
	t.Helper()

	// Fails the test when it is parallel.
	t.Setenv("TEST_TRANSPORT", "recorder")

	recorder := &Recorder{respond: respond}
	original := http.DefaultTransport
	http.DefaultTransport = recorder

	t.Cleanup(func() { http.DefaultTransport = original })

	return recorder
}

func (r *Recorder) Requests() []Request {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]Request(nil), r.requests...)
}

func (r *Recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.requests = append(r.requests, Request{
		Method:        req.Method,
		URL:           req.URL.String(),
		Authorization: req.Header.Get("Authorization"),
	})

	status, location, body := r.respond(req)

	header := http.Header{"Content-Type": {"application/json"}}
	if location != "" {
		header.Set("Location", location)
	}

	return &http.Response{
		StatusCode: status,
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}
