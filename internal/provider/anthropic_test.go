package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MuhFawad1/llm-gateway/internal/openai"
)

type captured struct {
	body   map[string]any
	header http.Header
}

// fakeMessagesAPI emulates POST /v1/messages for JSON and SSE responses.
func fakeMessagesAPI(t *testing.T, status int, reply string, got *captured) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/v1/messages") {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		if got != nil {
			got.header = r.Header.Clone()
			if err := json.Unmarshal(raw, &got.body); err != nil {
				t.Errorf("request is not JSON: %v", err)
			}
		}
		if strings.HasPrefix(reply, "event:") {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
}

const messageJSON = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5",
 "content":[{"type":"text","text":"Refund approved."}],"stop_reason":"end_turn","stop_sequence":null,
 "usage":{"input_tokens":40,"output_tokens":5,"cache_read_input_tokens":10,"cache_creation_input_tokens":0}}`

func newTestAnthropic(t *testing.T, url string, fallback bool) *Anthropic {
	t.Helper()
	p, err := NewAnthropic(context.Background(), AnthropicConfig{Platform: "api", APIKey: "test-key", BaseURL: url, RefusalFallback: fallback})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func chatRequest(t *testing.T, body string) *openai.ChatRequest {
	t.Helper()
	var chat openai.ChatRequest
	if err := json.Unmarshal([]byte(body), &chat); err != nil {
		t.Fatal(err)
	}
	return &chat
}

func TestAnthropicCompleteTranslatesBothWays(t *testing.T) {
	var got captured
	server := fakeMessagesAPI(t, http.StatusOK, messageJSON, &got)
	defer server.Close()
	p := newTestAnthropic(t, server.URL, true)
	chat := chatRequest(t, `{"model":"claude-opus","temperature":0.7,"reasoning_effort":"high","stop":"END",
		"max_completion_tokens":512,
		"messages":[{"role":"system","content":"Be brief."},{"role":"user","content":"Refund txn_1?"},
		{"role":"assistant","content":"Which card?"},{"role":"user","content":[{"type":"text","text":"Visa"}]}]}`)

	res, err := p.Complete(context.Background(), Request{Model: "claude-opus-5-5", Chat: chat})
	if err != nil {
		t.Fatal(err)
	}
	if got.body["model"] != "claude-opus-5-5" || got.body["max_tokens"] != float64(512) {
		t.Errorf("model/max_tokens not translated: %v", got.body)
	}
	if _, sent := got.body["temperature"]; sent {
		t.Error("temperature must not be forwarded to Claude")
	}
	if got.body["fallbacks"] != "default" || !strings.Contains(got.header.Get("Anthropic-Beta"), "server-side-fallback-2026-07-01") {
		t.Errorf("refusal fallback not requested: fallbacks=%v beta=%q", got.body["fallbacks"], got.header.Get("Anthropic-Beta"))
	}
	if effort := got.body["output_config"].(map[string]any)["effort"]; effort != "high" {
		t.Errorf("effort = %v", effort)
	}
	if system := got.body["system"].([]any)[0].(map[string]any)["text"]; system != "Be brief." {
		t.Errorf("system = %v", system)
	}
	if roles := len(got.body["messages"].([]any)); roles != 3 {
		t.Errorf("messages = %d, want 3", roles)
	}
	if stops := got.body["stop_sequences"].([]any); stops[0] != "END" {
		t.Errorf("stop = %v", stops)
	}

	var out openai.ChatResponse
	if err := json.Unmarshal(res.Body, &out); err != nil {
		t.Fatal(err)
	}
	if *out.Choices[0].Message.Content != "Refund approved." || *out.Choices[0].FinishReason != "stop" {
		t.Errorf("unexpected response %+v", out.Choices[0])
	}
	if res.Usage.PromptTokens != 50 || res.Usage.CompletionTokens != 5 {
		t.Errorf("usage = %+v (cache reads count as prompt tokens)", res.Usage)
	}
}

func TestAnthropicRefusalFallbackCanBeDisabled(t *testing.T) {
	var got captured
	server := fakeMessagesAPI(t, http.StatusOK, messageJSON, &got)
	defer server.Close()
	_, err := newTestAnthropic(t, server.URL, false).Complete(context.Background(),
		Request{Model: "claude-opus-5-5", Chat: chatRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, sent := got.body["fallbacks"]; sent {
		t.Error("fallbacks sent although disabled")
	}
}

func TestAnthropicErrorsAreClassified(t *testing.T) {
	for _, tc := range []struct {
		status    int
		retryable bool
	}{{529, true}, {429, true}, {400, false}, {401, false}} {
		server := fakeMessagesAPI(t, tc.status, `{"type":"error","error":{"type":"x","message":"boom"}}`, nil)
		_, err := newTestAnthropic(t, server.URL, true).Complete(context.Background(),
			Request{Model: "claude-opus-5-5", Chat: chatRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`)})
		server.Close()
		var upstream *Error
		if !errors.As(err, &upstream) || upstream.Status != tc.status || upstream.Retryable != tc.retryable {
			t.Errorf("status %d: got %v", tc.status, err)
		}
	}
}

func TestAnthropicRejectsWhatItCannotTranslate(t *testing.T) {
	p := newTestAnthropic(t, "http://127.0.0.1:1", true)
	for _, body := range []string{
		`{"model":"m","tools":[{"type":"function"}],"messages":[{"role":"user","content":"hi"}]}`,
		`{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"x"}}]}]}`,
		`{"model":"m","reasoning_effort":"extreme","messages":[{"role":"user","content":"hi"}]}`,
	} {
		_, err := p.Complete(context.Background(), Request{Model: "claude-opus-5-5", Chat: chatRequest(t, body)})
		if !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: got %v, want ErrUnsupported", body, err)
		}
	}
}

type recorder struct{ chunks []string }

func (r *recorder) WriteChunk(data []byte) error {
	r.chunks = append(r.chunks, string(data))
	return nil
}
func (r *recorder) Started() bool { return len(r.chunks) > 0 }

func sse(events ...string) string {
	var b strings.Builder
	for _, e := range events {
		var probe struct{ Type string }
		_ = json.Unmarshal([]byte(e), &probe)
		fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", probe.Type, e)
	}
	return b.String()
}

func TestAnthropicStreamBecomesOpenAIChunks(t *testing.T) {
	stream := sse(
		`{"type":"message_start","message":{"id":"msg_2","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":25,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":" there"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"max_tokens","stop_sequence":null},"usage":{"output_tokens":9}}`,
		`{"type":"message_stop"}`,
	)
	server := fakeMessagesAPI(t, http.StatusOK, stream, nil)
	defer server.Close()
	chat := chatRequest(t, `{"model":"m","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`)
	var out recorder
	res, err := newTestAnthropic(t, server.URL, false).Stream(context.Background(), Request{Model: "claude-opus-5-5", Chat: chat}, &out)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(out.chunks, "\n")
	for _, want := range []string{`"role":"assistant"`, `"content":"Hello"`, `"content":" there"`, `"finish_reason":"length"`, `"completion_tokens":9`} {
		if !strings.Contains(joined, want) {
			t.Errorf("stream missing %s:\n%s", want, joined)
		}
	}
	if res.Usage.PromptTokens != 25 || res.Usage.CompletionTokens != 9 || res.Model != "claude-opus-5-5" {
		t.Errorf("result = %+v", res)
	}
}
