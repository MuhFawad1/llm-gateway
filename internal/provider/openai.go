package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/MuhFawad1/llm-gateway/internal/openai"
)

// OpenAIConfig configures an OpenAI-compatible upstream.
type OpenAIConfig struct {
	BaseURL  string // e.g. https://<resource>.openai.azure.com/openai/v1
	AuthType string // none | bearer | api_key_header | google_adc
	Header   string // header name for api_key_header (Azure: api-key)
	Secret   string // key for bearer / api_key_header
}

// OpenAICompatible passes requests through to any OpenAI-compatible endpoint: OpenAI,
// Azure OpenAI, Vertex AI's OpenAI-compatible API (Google ADC) or vLLM. The client body
// is forwarded as-is (unknown fields included), with only the model and messages replaced.
type OpenAICompatible struct {
	baseURL string
	client  *http.Client
	auth    func(*http.Request) error
}

// NewOpenAICompatible builds the client and its authentication.
func NewOpenAICompatible(ctx context.Context, cfg OpenAIConfig, client *http.Client) (*OpenAICompatible, error) {
	if client == nil {
		client = &http.Client{}
	}
	p := &OpenAICompatible{baseURL: strings.TrimRight(cfg.BaseURL, "/"), client: client}
	switch cfg.AuthType {
	case "", "none":
		p.auth = func(*http.Request) error { return nil }
	case "bearer":
		p.auth = func(r *http.Request) error { r.Header.Set("Authorization", "Bearer "+cfg.Secret); return nil }
	case "api_key_header":
		header := cfg.Header
		if header == "" {
			header = "api-key"
		}
		p.auth = func(r *http.Request) error { r.Header.Set(header, cfg.Secret); return nil }
	case "google_adc":
		source, err := google.DefaultTokenSource(ctx, "https://www.googleapis.com/auth/cloud-platform")
		if err != nil {
			return nil, fmt.Errorf("google credentials: %w", err)
		}
		source = oauth2.ReuseTokenSource(nil, source)
		p.auth = func(r *http.Request) error {
			token, err := source.Token()
			if err != nil {
				return err
			}
			r.Header.Set("Authorization", "Bearer "+token.AccessToken)
			return nil
		}
	default:
		return nil, fmt.Errorf("unknown auth type %q", cfg.AuthType)
	}
	return p, nil
}

func (p *OpenAICompatible) body(req Request, stream bool) ([]byte, error) {
	out := make(map[string]json.RawMessage, len(req.Raw)+2)
	for k, v := range req.Raw {
		out[k] = v
	}
	model, err := json.Marshal(req.Model)
	if err != nil {
		return nil, err
	}
	messages, err := json.Marshal(req.Chat.Messages) // redacted copy
	if err != nil {
		return nil, err
	}
	out["model"], out["messages"] = model, messages
	if stream {
		out["stream"] = json.RawMessage("true")
		out["stream_options"] = json.RawMessage(`{"include_usage":true}`) // needed for accounting
	} else {
		delete(out, "stream")
		delete(out, "stream_options")
	}
	return json.Marshal(out)
}

func (p *OpenAICompatible) post(ctx context.Context, body []byte) (*http.Response, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if err := p.auth(httpReq); err != nil {
		return nil, &Error{Status: http.StatusBadGateway, Message: "upstream auth: " + err.Error(), Retryable: true}
	}
	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, Classify(err)
	}
	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, &Error{Status: resp.StatusCode, Message: strings.TrimSpace(string(detail)), Retryable: RetryableStatus(resp.StatusCode)}
	}
	return resp, nil
}

type accounting struct {
	Model string        `json:"model"`
	Usage *openai.Usage `json:"usage"`
}

// Complete forwards a non-streaming request and returns the upstream body unchanged.
func (p *OpenAICompatible) Complete(ctx context.Context, req Request) (*Result, error) {
	body, err := p.body(req, false)
	if err != nil {
		return nil, err
	}
	resp, err := p.post(ctx, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, Classify(err)
	}
	var acc accounting
	if err := json.Unmarshal(payload, &acc); err != nil {
		return nil, &Error{Status: http.StatusBadGateway, Message: "invalid upstream JSON", Retryable: true}
	}
	result := &Result{Body: payload, Model: acc.Model}
	if acc.Usage != nil {
		result.Usage = *acc.Usage
	}
	return result, nil
}

// Stream relays upstream SSE chunks to the client as they arrive.
func (p *OpenAICompatible) Stream(ctx context.Context, req Request, w ChunkWriter) (*StreamResult, error) {
	body, err := p.body(req, true)
	if err != nil {
		return nil, err
	}
	resp, err := p.post(ctx, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	result := &StreamResult{}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			break
		}
		var acc accounting
		if json.Unmarshal([]byte(data), &acc) == nil {
			if acc.Model != "" {
				result.Model = acc.Model
			}
			if acc.Usage != nil {
				result.Usage = *acc.Usage
			}
		}
		if err := w.WriteChunk([]byte(data)); err != nil {
			return nil, err
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, Classify(err)
	}
	return result, nil
}
