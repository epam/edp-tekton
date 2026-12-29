// Package redirect keeps a credential from plain HTTP and from other hosts after an HTTP redirect.
package redirect

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

var ErrRefused = errors.New("refused the redirect")

// Guard permits a redirect only to HTTPS on the same host and port. It refuses a 301, 302 or 303 for a method
// other than GET and HEAD: http.Client sends that request again as a GET, and the answer looks like a completed
// write.
//
// It is a transport because http.Client.CheckRedirect cannot keep the user-info of the new address
// out of the error: net/http puts the address there.
type Guard struct {
	Base http.RoundTripper
}

func (g *Guard) RoundTrip(req *http.Request) (*http.Response, error) {
	base := g.Base
	if base == nil {
		base = http.DefaultTransport
	}

	resp, err := base.RoundTrip(req)
	if err != nil {
		return nil, err
	}

	if err := check(req, resp); err != nil {
		if resp.Body != nil {
			_ = resp.Body.Close()
		}

		return nil, err
	}

	return resp, nil
}

// The server can put a secret into the path and the query of the new address: the errors leave them out.
func check(req *http.Request, resp *http.Response) error {
	from := req.URL

	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther:
		if req.Method != "" && req.Method != http.MethodGet && req.Method != http.MethodHead {
			return fmt.Errorf(
				"%w from %s://%s: status %d changes the %s request to a GET",
				ErrRefused, from.Scheme, from.Host, resp.StatusCode, req.Method,
			)
		}
	case http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return nil
	}

	location := resp.Header.Get("Location")
	if location == "" {
		return nil
	}

	to, err := from.Parse(location)
	if err != nil {
		return fmt.Errorf("%w from %s://%s to an address that is not valid", ErrRefused, from.Scheme, from.Host)
	}

	if to.Scheme != "https" || !SameHostPort(from, to) {
		return fmt.Errorf(
			"%w from %s://%s to %s://%s: the token goes only to HTTPS on the same host and port",
			ErrRefused, from.Scheme, from.Host, to.Scheme, to.Host,
		)
	}

	if to.User != nil {
		to.User = nil
		resp.Header.Set("Location", to.String())
	}

	return nil
}

func SameHostPort(a, b *url.URL) bool {
	return strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

func port(u *url.URL) string {
	if u.Port() == "" && u.Scheme == "https" {
		return "443"
	}

	return u.Port()
}
