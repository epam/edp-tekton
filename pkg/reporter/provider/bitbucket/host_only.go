package bitbucket

import (
	"errors"
	"fmt"
	"log"
	"net/url"
)

// hostOnly removes the user-info, the path and the query of the request address from an error of
// http.Client: the address of a next page comes from the server and can hold a secret.
func hostOnly(err error) error {
	var requestErr *url.Error
	if !errors.As(err, &requestErr) {
		return err
	}

	address, parseErr := url.Parse(requestErr.URL)
	if parseErr != nil {
		return requestErr.Err
	}

	return fmt.Errorf("%s %s://%s: %w", requestErr.Op, address.Scheme, address.Host, requestErr.Err)
}

// hostOnlyLogger is necessary because resty logs the error of each failed attempt.
type hostOnlyLogger struct{}

func (hostOnlyLogger) Errorf(format string, v ...any) { logHostOnly("ERROR", format, v) }
func (hostOnlyLogger) Warnf(format string, v ...any)  { logHostOnly("WARN", format, v) }
func (hostOnlyLogger) Debugf(format string, v ...any) { logHostOnly("DEBUG", format, v) }

func logHostOnly(level, format string, values []any) {
	args := make([]any, len(values))

	for i, value := range values {
		if err, ok := value.(error); ok {
			value = hostOnly(err)
		}

		args[i] = value
	}

	log.Printf(level+" RESTY "+format, args...)
}
