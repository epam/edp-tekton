// Package signature checks that a webhook was sent by the Git host that holds the webhook secret.
package signature

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"
)

const sha256Prefix = "sha256="

type check struct {
	// Canonical form.
	header string
	match  func(value string, body, secret []byte) bool
}

var checks = map[string]check{
	codebaseApi.GitProviderGithub:    {header: "X-Hub-Signature-256", match: matchHMAC},
	codebaseApi.GitProviderBitbucket: {header: "X-Hub-Signature", match: matchHMAC},
	codebaseApi.GitProviderGitlab:    {header: "X-Gitlab-Token", match: matchToken},
}

var (
	ErrEmptySecret         = errors.New("webhook secret is empty")
	ErrMissingHeader       = errors.New("webhook signature header is missing")
	ErrMismatch            = errors.New("webhook signature does not match")
	ErrUnsupportedProvider = errors.New("webhook signature is not supported for the git provider")
)

// Verify returns nil only when the webhook is signed with secret.
//
//   - GitHub: X-Hub-Signature-256, HMAC-SHA256 of body.
//   - Bitbucket: X-Hub-Signature, HMAC-SHA256 of body.
//   - GitLab: X-Gitlab-Token, equal to secret. The body is not signed.
//
// SHA-1 signatures are rejected. A secret with only white space is empty.
// Errors hold no secret and no header value.
func Verify(provider string, header http.Header, body, secret []byte) error {
	if len(bytes.TrimSpace(secret)) == 0 {
		return ErrEmptySecret
	}

	if err := RequireHeader(provider, header); err != nil {
		return err
	}

	c := checks[provider]
	if !c.match(header.Get(c.header), body, secret) {
		return fmt.Errorf("%w: %s", ErrMismatch, c.header)
	}

	return nil
}

// RequireHeader returns ErrMissingHeader when the signature header of the provider is absent or empty,
// and ErrUnsupportedProvider for a provider without signatures, such as Gerrit.
// It does not check the signature.
func RequireHeader(provider string, header http.Header) error {
	c, ok := checks[provider]
	if !ok {
		return fmt.Errorf("%w: %q", ErrUnsupportedProvider, provider)
	}

	if header.Get(c.header) == "" {
		return fmt.Errorf("%w: %s", ErrMissingHeader, c.header)
	}

	return nil
}

// HeaderNames returns the headers that Verify reads, in canonical form. Their values are credentials:
// do not log them. X-Gitlab-Token is the webhook secret.
func HeaderNames() []string {
	names := make([]string, 0, len(checks))
	for _, c := range checks {
		names = append(names, c.header)
	}

	return names
}

func matchHMAC(value string, body, secret []byte) bool {
	digest, ok := strings.CutPrefix(value, sha256Prefix)
	if !ok {
		return false
	}

	got, err := hex.DecodeString(digest)
	if err != nil {
		return false
	}

	mac := hmac.New(sha256.New, secret)
	mac.Write(body)

	return hmac.Equal(got, mac.Sum(nil))
}

// matchToken compares digests: subtle.ConstantTimeCompare returns early on a length difference.
func matchToken(value string, _, secret []byte) bool {
	got, want := sha256.Sum256([]byte(value)), sha256.Sum256(secret)

	return subtle.ConstantTimeCompare(got[:], want[:]) == 1
}
