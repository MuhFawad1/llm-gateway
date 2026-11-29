package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenAICompatiblePassesThroughUnknownFields(t *testing.T) {
	var body map[string]any
	var apiKey string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiKey = r.Header.Get("api-key")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"my-deployment","choices":[],"usage":{"prompt_tokens":11,"completion_tokens":3,"total_tokens":14}}`)
	}))
	defer upstream.Close()

	p, err := NewOpenAICompatible(context.Background(), OpenAIConfig{BaseURL: upstream.URL + "/openai/v1/", AuthType: "api_key_header", Secret: "azure-key"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw := map[string]json.RawMessage{"model": json.RawMessage(`"alias"`), "seed": json.RawMessage(`7`), "stream": json.RawMessage(`false`)}
	chat := chatRequest(t, `{"model":"alias","messages":[{"role":"user","content":"[REDACTED:EMAIL] hi"}]}`)
	res, err := p.Complete(context.Background(), Request{Model: "my-deployment", Chat: chat, Raw: raw})
	if err != nil {
		t.Fatal(err)
	}
	if apiKey != "azure-key" {
		t.Errorf("api-key header = %q", apiKey)
	}
	if body["model"] != "my-deployment" || body["seed"] != float64(7) {
		t.Errorf("forwarded body = %v", body)
	}
	if !strings.Contains(body["messages"].([]any)[0].(map[string]any)["content"].(string), "[REDACTED:EMAIL]") {
		t.Error("redacted messages were not the ones forwarded")
	}
	if res.Usage.TotalTokens != 14 || res.Model != "my-deployment" {
		t.Errorf("result = %+v", res)
	}
}

func TestOpenAICompatibleStreamRelaysChunksAndUsage(t *testing.T) {
	var body map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"model\":\"m\",\"choices\":[{\"delta\":{\"content\":\"Hi\"}}]}\n\n"+
			": keep-alive\n\n"+
			"data: {\"model\":\"m\",\"choices\":[],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":1,\"total_tokens\":5}}\n\n"+
			"data: [DONE]\n\n")
	}))
	defer upstream.Close()
	p, err := NewOpenAICompatible(context.Background(), OpenAIConfig{BaseURL: upstream.URL, AuthType: "bearer", Secret: "k"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out recorder
	res, err := p.Stream(context.Background(), Request{Model: "m", Chat: chatRequest(t, `{"model":"a","messages":[{"role":"user","content":"x"}]}`)}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.chunks) != 2 || res.Usage.TotalTokens != 5 {
		t.Errorf("chunks=%d usage=%+v", len(out.chunks), res.Usage)
	}
	if body["stream"] != true || body["stream_options"].(map[string]any)["include_usage"] != true {
		t.Errorf("stream options not set: %v", body)
	}
}

func TestOpenAICompatibleErrorClassification(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"message":"slow down"}}`)
	}))
	defer upstream.Close()
	p, _ := NewOpenAICompatible(context.Background(), OpenAIConfig{BaseURL: upstream.URL}, nil)
	_, err := p.Complete(context.Background(), Request{Model: "m", Chat: chatRequest(t, `{"model":"a","messages":[{"role":"user","content":"x"}]}`)})
	var e *Error
	if !errors.As(err, &e) || e.Status != 429 || !e.Retryable || !strings.Contains(e.Message, "slow down") {
		t.Errorf("got %v", err)
	}
	if _, err := NewOpenAICompatible(context.Background(), OpenAIConfig{AuthType: "magic"}, nil); err == nil {
		t.Error("unknown auth type accepted")
	}
}

func TestMockFailsFirstCalls(t *testing.T) {
	m := NewMock("primary", 1, 0)
	chat := chatRequest(t, `{"model":"a","messages":[{"role":"user","content":"ping"}]}`)
	if _, err := m.Complete(context.Background(), Request{Model: "x", Chat: chat}); err == nil {
		t.Fatal("first call should fail")
	}
	res, err := m.Complete(context.Background(), Request{Model: "x", Chat: chat})
	if err != nil || !strings.Contains(string(res.Body), "[primary/x] ping") {
		t.Fatalf("second call: %v %s", err, res.Body)
	}
}

func TestClassify(t *testing.T) {
	if !errors.Is(Classify(context.Canceled), context.Canceled) {
		t.Error("cancellation must stay final")
	}
	var e *Error
	if !errors.As(Classify(context.DeadlineExceeded), &e) || e.Status != http.StatusGatewayTimeout || !e.Retryable {
		t.Error("deadline should be a retryable 504")
	}
	if FinishReason("refusal") != "content_filter" || FinishReason("end_turn") != "stop" {
		t.Error("finish reason mapping")
	}
}
