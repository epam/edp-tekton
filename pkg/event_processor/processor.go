package event_processor

import (
	"context"
	"net/http"
)

// Processor is an interface for event processors.
//
//go:generate mockery --name Processor --filename event_processor_mock.go
type Processor interface {
	// header and body must be as received: the webhook signature is checked with them.
	Process(ctx context.Context, header http.Header, body []byte, ns, eventType string) (*EventInfo, error)
}
