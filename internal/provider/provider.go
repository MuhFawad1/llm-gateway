// Package provider adapts upstream model APIs to the gateway's OpenAI-shaped contract.
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"

	"github.com/MuhFawad1/llm-gateway/internal/openai"
)

// Request is one upstream call.
type Request struct {
	Model string                     // upstream model id
	Chat  *openai.ChatRequest        // typed view, after redaction
	Raw   map[string]json.RawMessage // full client body, for passthrough providers
}

// Result is a completed non-streaming call; Body is an OpenAI-format response.
type Result struct {
	Body             []byte
	Usage            openai.Usage
	Model            string
	ServedByFallback bool
}

// StreamResult summarises a streamed call.
type StreamResult struct {
	Usage            openai.Usage
	Model            string
	ServedByFallback bool
}

// ChunkWriter receives OpenAI-format chunk JSON. Started reports whether anything
// reached the client; after that, a failed call can no longer fall back.
type ChunkWriter interface {
	WriteChunk(data []byte) error
	Started() bool
}

// Provider is an upstream model API.
type Provider interface {
	Complete(ctx context.Context, req Request) (*Result, error)
	Stream(ctx context.Context, req Request, w ChunkWriter) (*StreamResult, error)
}

// Error is an upstream failure. Retryable errors may be retried or sent to the next target.
type Error struct {
	Status    int
	Message   string
	Retryable bool
}

func (e *Error) Error() string {
	return fmt.Sprintf("upstream %d: %s", e.Status, e.Message)
}

// ErrUnsupported marks a request this provider cannot serve (a client error, not retryable).
var ErrUnsupported = errors.New("unsupported request")

// RetryableStatus reports statuses worth retrying elsewhere: throttling, timeouts, 5xx.
func RetryableStatus(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusConflict ||
		status == http.StatusTooEarly || status == http.StatusTooManyRequests || status >= 500
}

// Classify turns transport failures into *Error. Cancellation by the client is final.
func Classify(err error) error {
	if err == nil {
		return nil
	}
	var upstream *Error
	if errors.As(err, &upstream) || errors.Is(err, ErrUnsupported) {
		return err
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) {
		return &Error{Status: http.StatusGatewayTimeout, Message: err.Error(), Retryable: true}
	}
	return &Error{Status: http.StatusBadGateway, Message: err.Error(), Retryable: true}
}

// FinishReason maps an Anthropic stop reason to OpenAI's finish_reason.
func FinishReason(stopReason string) string {
	switch stopReason {
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	case "refusal":
		return "content_filter"
	default:
		return "stop"
	}
}
