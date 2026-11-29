// Package openai holds the subset of the OpenAI Chat Completions wire format the
// gateway speaks to clients. Unknown request fields are preserved for passthrough
// providers by the server, which keeps the raw body alongside this typed view.
package openai

import (
	"encoding/json"
	"errors"
	"strings"
)

// ChatRequest is the typed view of a /v1/chat/completions request.
type ChatRequest struct {
	Model               string          `json:"model"`
	Messages            []Message       `json:"messages"`
	Stream              bool            `json:"stream,omitempty"`
	MaxTokens           *int64          `json:"max_tokens,omitempty"`
	MaxCompletionTokens *int64          `json:"max_completion_tokens,omitempty"`
	Temperature         *float64        `json:"temperature,omitempty"`
	Stop                json.RawMessage `json:"stop,omitempty"`
	Tools               json.RawMessage `json:"tools,omitempty"`
	ReasoningEffort     string          `json:"reasoning_effort,omitempty"`
	StreamOptions       *StreamOptions  `json:"stream_options,omitempty"`
}

// StreamOptions controls usage reporting on streamed responses.
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// Message is one chat message. Content is a string, an array of parts, or null.
type Message struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content,omitempty"`
	Name       string          `json:"name,omitempty"`
	ToolCalls  json.RawMessage `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
}

// ErrNonText reports content that is not plain text (for example, images).
var ErrNonText = errors.New("message content is not text")

func isNull(raw json.RawMessage) bool {
	return len(raw) == 0 || string(raw) == "null"
}

// Text returns the message text, joining text parts. Non-text parts are an error.
func (m Message) Text() (string, error) {
	if isNull(m.Content) {
		return "", nil
	}
	var s string
	if err := json.Unmarshal(m.Content, &s); err == nil {
		return s, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(m.Content, &parts); err != nil {
		return "", ErrNonText
	}
	var b strings.Builder
	for _, p := range parts {
		if p.Type != "text" {
			return "", ErrNonText
		}
		b.WriteString(p.Text)
	}
	return b.String(), nil
}

// MapText rewrites every text segment with fn and leaves other parts untouched.
func (m *Message) MapText(fn func(string) string) error {
	if isNull(m.Content) {
		return nil
	}
	var s string
	if err := json.Unmarshal(m.Content, &s); err == nil {
		out, err := json.Marshal(fn(s))
		if err != nil {
			return err
		}
		m.Content = out
		return nil
	}
	var parts []map[string]json.RawMessage
	if err := json.Unmarshal(m.Content, &parts); err != nil {
		return nil // unknown shape: forwarded unchanged
	}
	for _, part := range parts {
		var typ, text string
		if json.Unmarshal(part["type"], &typ) != nil || typ != "text" {
			continue
		}
		if json.Unmarshal(part["text"], &text) != nil {
			continue
		}
		encoded, err := json.Marshal(fn(text))
		if err != nil {
			return err
		}
		part["text"] = encoded
	}
	out, err := json.Marshal(parts)
	if err != nil {
		return err
	}
	m.Content = out
	return nil
}

// StopSequences accepts "stop" as a string or an array of strings.
func (r *ChatRequest) StopSequences() ([]string, error) {
	if isNull(r.Stop) {
		return nil, nil
	}
	var one string
	if err := json.Unmarshal(r.Stop, &one); err == nil {
		return []string{one}, nil
	}
	var many []string
	if err := json.Unmarshal(r.Stop, &many); err != nil {
		return nil, errors.New("stop must be a string or an array of strings")
	}
	return many, nil
}

// MaxOutputTokens prefers max_completion_tokens over the legacy max_tokens.
func (r *ChatRequest) MaxOutputTokens() (int64, bool) {
	switch {
	case r.MaxCompletionTokens != nil:
		return *r.MaxCompletionTokens, true
	case r.MaxTokens != nil:
		return *r.MaxTokens, true
	}
	return 0, false
}

// HasTools reports whether the request declares tools.
func (r *ChatRequest) HasTools() bool {
	return !isNull(r.Tools) && string(r.Tools) != "[]"
}

// EstimatePromptTokens is a cheap pre-flight estimate (about 4 characters per token),
// used for routing and budget checks before the provider reports exact usage.
func (r *ChatRequest) EstimatePromptTokens() int64 {
	var chars int
	for _, m := range r.Messages {
		chars += len(m.Content) + len(m.Role)
	}
	return int64(chars/4 + 1)
}

// ChatResponse is a non-streaming response, or one streamed chunk.
type ChatResponse struct {
	ID      string   `json:"id"`
	Object  string   `json:"object"`
	Created int64    `json:"created"`
	Model   string   `json:"model"`
	Choices []Choice `json:"choices"`
	Usage   *Usage   `json:"usage,omitempty"`
}

// Choice holds a full message (responses) or a delta (chunks).
type Choice struct {
	Index        int              `json:"index"`
	Message      *ResponseMessage `json:"message,omitempty"`
	Delta        *ResponseMessage `json:"delta,omitempty"`
	FinishReason *string          `json:"finish_reason"`
}

// ResponseMessage is the assistant message in a response or chunk.
type ResponseMessage struct {
	Role    string  `json:"role,omitempty"`
	Content *string `json:"content,omitempty"`
	Refusal *string `json:"refusal,omitempty"`
}

// Usage is token accounting in OpenAI terms.
type Usage struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
}

// ErrorBody is the OpenAI-style error envelope returned to clients.
type ErrorBody struct {
	Error ErrorDetail `json:"error"`
}

// ErrorDetail describes an error.
type ErrorDetail struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code,omitempty"`
}
