package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/MuhFawad1/llm-gateway/internal/openai"
)

// Mock is a deterministic upstream for local demos and tests: it echoes the last user
// message, and can be told to fail its first N calls to exercise fallback paths.
type Mock struct {
	name      string
	failFirst atomic.Int64
	latency   time.Duration
}

// NewMock returns a mock that fails its first failFirst calls with a retryable 503.
func NewMock(name string, failFirst int64, latency time.Duration) *Mock {
	m := &Mock{name: name, latency: latency}
	m.failFirst.Store(failFirst)
	return m
}

func (m *Mock) answer(ctx context.Context, req Request) (string, openai.Usage, error) {
	if m.latency > 0 {
		select {
		case <-time.After(m.latency):
		case <-ctx.Done():
			return "", openai.Usage{}, ctx.Err()
		}
	}
	if m.failFirst.Add(-1) >= 0 {
		return "", openai.Usage{}, &Error{Status: http.StatusServiceUnavailable, Message: m.name + " is unavailable", Retryable: true}
	}
	last := ""
	for _, msg := range req.Chat.Messages {
		if msg.Role == "user" {
			last, _ = msg.Text()
		}
	}
	text := fmt.Sprintf("[%s/%s] %s", m.name, req.Model, last)
	prompt := req.Chat.EstimatePromptTokens()
	completion := int64(len(strings.Fields(text)))
	return text, openai.Usage{PromptTokens: prompt, CompletionTokens: completion, TotalTokens: prompt + completion}, nil
}

// Complete implements Provider.
func (m *Mock) Complete(ctx context.Context, req Request) (*Result, error) {
	text, usage, err := m.answer(ctx, req)
	if err != nil {
		return nil, err
	}
	finish := "stop"
	body, err := json.Marshal(openai.ChatResponse{
		ID: "chatcmpl-mock", Object: "chat.completion", Created: time.Now().Unix(), Model: req.Model,
		Choices: []openai.Choice{{Message: &openai.ResponseMessage{Role: "assistant", Content: &text}, FinishReason: &finish}},
		Usage:   &usage,
	})
	if err != nil {
		return nil, err
	}
	return &Result{Body: body, Usage: usage, Model: req.Model}, nil
}

// Stream implements Provider, sending the answer word by word.
func (m *Mock) Stream(ctx context.Context, req Request, w ChunkWriter) (*StreamResult, error) {
	text, usage, err := m.answer(ctx, req)
	if err != nil {
		return nil, err
	}
	send := func(choice *openai.Choice, u *openai.Usage) error {
		chunk := openai.ChatResponse{ID: "chatcmpl-mock", Object: "chat.completion.chunk", Created: time.Now().Unix(), Model: req.Model, Choices: []openai.Choice{}, Usage: u}
		if choice != nil {
			chunk.Choices = append(chunk.Choices, *choice)
		}
		data, err := json.Marshal(chunk)
		if err != nil {
			return err
		}
		return w.WriteChunk(data)
	}
	for i, word := range strings.Fields(text) {
		piece := word
		if i > 0 {
			piece = " " + word
		}
		if err := send(&openai.Choice{Delta: &openai.ResponseMessage{Content: &piece}}, nil); err != nil {
			return nil, err
		}
	}
	finish := "stop"
	if err := send(&openai.Choice{Delta: &openai.ResponseMessage{}, FinishReason: &finish}, nil); err != nil {
		return nil, err
	}
	if req.Chat.StreamOptions != nil && req.Chat.StreamOptions.IncludeUsage {
		if err := send(nil, &usage); err != nil {
			return nil, err
		}
	}
	return &StreamResult{Usage: usage, Model: req.Model}, nil
}
