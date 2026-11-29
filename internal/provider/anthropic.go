package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/bedrock"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/ssestream"
	"github.com/anthropics/anthropic-sdk-go/v2/vertex"

	"github.com/MuhFawad1/llm-gateway/internal/openai"
)

// betaMessages is the part of the SDK's beta messages service the gateway uses. The
// Claude API, Bedrock (Mantle) and Vertex AI clients all expose it.
type betaMessages interface {
	New(ctx context.Context, params anthropic.BetaMessageNewParams, opts ...option.RequestOption) (*anthropic.BetaMessage, error)
	NewStreaming(ctx context.Context, params anthropic.BetaMessageNewParams, opts ...option.RequestOption) *ssestream.Stream[anthropic.BetaRawMessageStreamEventUnion]
}

// AnthropicConfig selects the platform hosting Claude.
type AnthropicConfig struct {
	Platform         string // api | bedrock | vertex
	APIKey           string // api platform
	BaseURL          string // api platform override (tests, private endpoints)
	Region           string // bedrock / vertex
	Project          string // vertex
	RefusalFallback  bool   // Claude API only: server-side fallback on policy refusals
	DefaultMaxTokens int64
}

// Anthropic serves Claude through the Anthropic SDK on the Claude API, Amazon Bedrock or
// Vertex AI. The gateway owns retries and cross-provider fallback, so SDK retries are off.
type Anthropic struct {
	messages         betaMessages
	refusalFallback  bool
	defaultMaxTokens int64
}

// NewAnthropic builds the platform-specific SDK client.
func NewAnthropic(ctx context.Context, cfg AnthropicConfig) (*Anthropic, error) {
	opts := []option.RequestOption{option.WithMaxRetries(0)}
	var messages betaMessages
	switch cfg.Platform {
	case "bedrock":
		client, err := bedrock.NewMantleClient(ctx, bedrock.MantleClientConfig{AWSRegion: cfg.Region}, opts...)
		if err != nil {
			return nil, fmt.Errorf("bedrock client: %w", err)
		}
		messages = &client.Beta.Messages
	case "vertex":
		client := anthropic.NewClient(append(opts, vertex.WithGoogleAuth(ctx, cfg.Region, cfg.Project))...)
		messages = &client.Beta.Messages
	case "api", "":
		if cfg.APIKey != "" {
			opts = append(opts, option.WithAPIKey(cfg.APIKey))
		}
		if cfg.BaseURL != "" {
			opts = append(opts, option.WithBaseURL(cfg.BaseURL))
		}
		client := anthropic.NewClient(opts...)
		messages = &client.Beta.Messages
	default:
		return nil, fmt.Errorf("unknown anthropic platform %q", cfg.Platform)
	}
	maxTokens := cfg.DefaultMaxTokens
	if maxTokens <= 0 {
		maxTokens = 16000
	}
	return &Anthropic{
		messages:         messages,
		refusalFallback:  cfg.RefusalFallback && (cfg.Platform == "api" || cfg.Platform == ""),
		defaultMaxTokens: maxTokens,
	}, nil
}

var efforts = map[string]anthropic.BetaOutputConfigEffort{
	"minimal": anthropic.BetaOutputConfigEffortLow,
	"low":     anthropic.BetaOutputConfigEffortLow,
	"medium":  anthropic.BetaOutputConfigEffortMedium,
	"high":    anthropic.BetaOutputConfigEffortHigh,
	"xhigh":   anthropic.BetaOutputConfigEffortXhigh,
	"max":     anthropic.BetaOutputConfigEffortMax,
}

// params translates an OpenAI chat request into a Messages API request. Sampling
// parameters (temperature, top_p) are deliberately not forwarded: current Claude
// models reject them, and effort is the supported quality/cost control.
func (a *Anthropic) params(model string, chat *openai.ChatRequest) (anthropic.BetaMessageNewParams, error) {
	if chat.HasTools() {
		return anthropic.BetaMessageNewParams{}, fmt.Errorf("%w: tool calling is not translated for Claude yet; use an OpenAI-compatible target", ErrUnsupported)
	}
	var system []anthropic.BetaTextBlockParam
	var messages []anthropic.BetaMessageParam
	for _, m := range chat.Messages {
		text, err := m.Text()
		if err != nil {
			return anthropic.BetaMessageNewParams{}, fmt.Errorf("%w: %s message: %w", ErrUnsupported, m.Role, err)
		}
		switch m.Role {
		case "system", "developer":
			system = append(system, anthropic.BetaTextBlockParam{Text: text})
		case "user":
			messages = append(messages, anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(text)))
		case "assistant":
			messages = append(messages, anthropic.BetaMessageParam{OfAssistant: &anthropic.BetaAssistantMessageParam{
				Content: []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaTextBlock(text)},
			}})
		default:
			return anthropic.BetaMessageNewParams{}, fmt.Errorf("%w: role %q", ErrUnsupported, m.Role)
		}
	}
	maxTokens, ok := chat.MaxOutputTokens()
	if !ok || maxTokens <= 0 {
		maxTokens = a.defaultMaxTokens
	}
	stops, err := chat.StopSequences()
	if err != nil {
		return anthropic.BetaMessageNewParams{}, fmt.Errorf("%w: %w", ErrUnsupported, err)
	}
	params := anthropic.BetaMessageNewParams{
		Model:         model,
		MaxTokens:     maxTokens,
		Messages:      messages,
		System:        system,
		StopSequences: stops,
	}
	if chat.ReasoningEffort != "" {
		effort, known := efforts[chat.ReasoningEffort]
		if !known {
			return anthropic.BetaMessageNewParams{}, fmt.Errorf("%w: reasoning_effort %q", ErrUnsupported, chat.ReasoningEffort)
		}
		params.OutputConfig = anthropic.BetaOutputConfigParam{Effort: effort}
	}
	if a.refusalFallback {
		params.Fallbacks = anthropic.BetaFallbacksParamOfDefault()
		params.Betas = []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01}
	}
	return params, nil
}

func usageOf(u anthropic.BetaUsage) openai.Usage {
	prompt := u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
	return openai.Usage{PromptTokens: prompt, CompletionTokens: u.OutputTokens, TotalTokens: prompt + u.OutputTokens}
}

func servedByFallback(u anthropic.BetaUsage) bool {
	for _, iteration := range u.Iterations {
		if iteration.Type == "fallback_message" {
			return true
		}
	}
	return false
}

func textOf(msg *anthropic.BetaMessage) string {
	var b strings.Builder
	for _, block := range msg.Content {
		if text, ok := block.AsAny().(anthropic.BetaTextBlock); ok {
			b.WriteString(text.Text)
		}
	}
	return b.String()
}

func classifyAnthropic(err error) error {
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		return &Error{Status: apiErr.StatusCode, Message: apiErr.Error(), Retryable: RetryableStatus(apiErr.StatusCode)}
	}
	return Classify(err)
}

// Complete performs a non-streaming call.
func (a *Anthropic) Complete(ctx context.Context, req Request) (*Result, error) {
	params, err := a.params(req.Model, req.Chat)
	if err != nil {
		return nil, err
	}
	msg, err := a.messages.New(ctx, params)
	if err != nil {
		return nil, classifyAnthropic(err)
	}
	text := textOf(msg)
	finish := FinishReason(string(msg.StopReason))
	usage := usageOf(msg.Usage)
	body, err := json.Marshal(openai.ChatResponse{
		ID:      "chatcmpl-" + msg.ID,
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   msg.Model,
		Choices: []openai.Choice{{
			Message:      &openai.ResponseMessage{Role: "assistant", Content: &text},
			FinishReason: &finish,
		}},
		Usage: &usage,
	})
	if err != nil {
		return nil, err
	}
	return &Result{Body: body, Usage: usage, Model: msg.Model, ServedByFallback: servedByFallback(msg.Usage)}, nil
}

// Stream translates Messages API stream events into OpenAI chat.completion.chunk events.
func (a *Anthropic) Stream(ctx context.Context, req Request, w ChunkWriter) (*StreamResult, error) {
	params, err := a.params(req.Model, req.Chat)
	if err != nil {
		return nil, err
	}
	stream := a.messages.NewStreaming(ctx, params)
	defer stream.Close()

	var msg anthropic.BetaMessage
	id := fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	created := time.Now().Unix()
	emit := func(delta *openai.ResponseMessage, finish *string, usage *openai.Usage) error {
		choices := []openai.Choice{}
		if delta != nil {
			choices = append(choices, openai.Choice{Delta: delta, FinishReason: finish})
		}
		chunk, err := json.Marshal(openai.ChatResponse{
			ID: id, Object: "chat.completion.chunk", Created: created, Model: msg.Model,
			Choices: choices, Usage: usage,
		})
		if err != nil {
			return err
		}
		return w.WriteChunk(chunk)
	}

	for stream.Next() {
		event := stream.Current()
		if err := msg.Accumulate(event); err != nil {
			return nil, &Error{Status: http.StatusBadGateway, Message: err.Error()}
		}
		switch e := event.AsAny().(type) {
		case anthropic.BetaRawMessageStartEvent:
			if err := emit(&openai.ResponseMessage{Role: "assistant"}, nil, nil); err != nil {
				return nil, err
			}
		case anthropic.BetaRawContentBlockDeltaEvent:
			if delta, ok := e.Delta.AsAny().(anthropic.BetaTextDelta); ok && delta.Text != "" {
				text := delta.Text
				if err := emit(&openai.ResponseMessage{Content: &text}, nil, nil); err != nil {
					return nil, err
				}
			}
		}
	}
	if err := stream.Err(); err != nil {
		return nil, classifyAnthropic(err)
	}
	finish := FinishReason(string(msg.StopReason))
	if err := emit(&openai.ResponseMessage{}, &finish, nil); err != nil {
		return nil, err
	}
	usage := usageOf(msg.Usage)
	if req.Chat.StreamOptions != nil && req.Chat.StreamOptions.IncludeUsage {
		if err := emit(nil, nil, &usage); err != nil {
			return nil, err
		}
	}
	return &StreamResult{Usage: usage, Model: msg.Model, ServedByFallback: servedByFallback(msg.Usage)}, nil
}
