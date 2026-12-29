package bitbucket

import (
	"bytes"
	"errors"
	"log"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHostOnly(t *testing.T) {
	t.Parallel()

	refused := errors.New("connection refused")

	for name, tt := range map[string]struct {
		err  error
		want string
	}{
		"request error": {
			err:  &url.Error{Op: "Get", URL: "https://user:password@api.example.com/path?key=secret", Err: refused},
			want: "Get https://api.example.com: connection refused",
		},
		"address that is not valid": {
			err:  &url.Error{Op: "Get", URL: "https://user:password@api.example.com:port/path", Err: refused},
			want: "connection refused",
		},
		"another error": {err: refused, want: "connection refused"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := hostOnly(tt.err)

			require.ErrorIs(t, err, refused)
			assert.EqualError(t, err, tt.want)
		})
	}
}

func TestHostOnlyLogger(t *testing.T) {
	// The test must not be parallel: it replaces the output of the standard logger.
	output := log.Writer()

	var logged bytes.Buffer

	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(output) })

	err := &url.Error{Op: "Get", URL: "https://api.example.com/path?key=secret", Err: errors.New("timeout")}

	hostOnlyLogger{}.Debugf("%v, Attempt %v", err, 1)
	hostOnlyLogger{}.Warnf("%v, Attempt %v", err, 2)
	hostOnlyLogger{}.Errorf("%v", err)

	assert.Contains(t, logged.String(), "DEBUG RESTY Get https://api.example.com: timeout, Attempt 1\n")
	assert.Contains(t, logged.String(), "WARN RESTY Get https://api.example.com: timeout, Attempt 2\n")
	assert.Contains(t, logged.String(), "ERROR RESTY Get https://api.example.com: timeout\n")
}
