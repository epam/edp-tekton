package testtransport

import (
	"net/http"
	"strings"
	"testing"

	"github.com/epam/edp-tekton/pkg/redirect"
	"github.com/epam/edp-tekton/pkg/reporter/provider/gitlab"
)

func TestAssertRedirects(t *testing.T) {
	const host = "git.example.com"

	client := &http.Client{Transport: &redirect.Guard{}}
	send := func(method string) func() error {
		return func() error {
			req, err := http.NewRequest(method, "https://"+host+"/o/app", strings.NewReader("{}"))
			if err != nil {
				return err
			}

			req.Header.Set("Authorization", "Bearer api-token")

			resp, err := client.Do(req)
			if err != nil {
				return err
			}

			return resp.Body.Close()
		}
	}

	t.Run("refused", func(t *testing.T) {
		AssertRefusesRedirects(t, host, http.StatusPermanentRedirect, "api-token", send(http.MethodPost))
	})
	t.Run("refused write", func(t *testing.T) {
		AssertRefusesRedirectedWrite(t, host, http.MethodPost, "{}", "api-token", send(http.MethodPost))
	})
	t.Run("followed", func(t *testing.T) {
		AssertFollowsRedirect(t, host, "Bearer api-token", "{}", func() error {
			if err := send(http.MethodGet)(); err != nil {
				return err
			}

			return send(http.MethodPost)()
		})
	})
}

func TestAssertProviderRefusesRedirectedWrites(t *testing.T) {
	AssertProviderRefusesRedirectedWrites(
		t, gitlab.New("https://git.example.com", "api-token"), "git.example.com", http.MethodPut,
		`[{"id": 9, "body": "marker"}]`, "api-token")
}
