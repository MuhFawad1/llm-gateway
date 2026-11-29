package openai

import (
	"encoding/json"
	"errors"
	"testing"
)

func message(t *testing.T, content string) Message {
	t.Helper()
	return Message{Role: "user", Content: json.RawMessage(content)}
}

func TestTextAndMapText(t *testing.T) {
	m := message(t, `[{"type":"text","text":"a"},{"type":"text","text":"b"}]`)
	if text, err := m.Text(); err != nil || text != "ab" {
		t.Fatalf("Text = %q, %v", text, err)
	}
	if err := m.MapText(func(s string) string { return s + "!" }); err != nil {
		t.Fatal(err)
	}
	if text, _ := m.Text(); text != "a!b!" {
		t.Errorf("after MapText = %q", text)
	}

	mixed := message(t, `[{"type":"text","text":"x"},{"type":"image_url","image_url":{"url":"u"}}]`)
	if _, err := mixed.Text(); !errors.Is(err, ErrNonText) {
		t.Error("image parts must be reported")
	}
	_ = mixed.MapText(func(string) string { return "y" })
	if string(mixed.Content) != `[{"text":"y","type":"text"},{"image_url":{"url":"u"},"type":"image_url"}]` {
		t.Errorf("non-text parts must survive: %s", mixed.Content)
	}

	plain := message(t, `"hello"`)
	_ = plain.MapText(func(s string) string { return s + " world" })
	if text, _ := plain.Text(); text != "hello world" {
		t.Errorf("plain = %q", text)
	}
	empty := Message{Role: "assistant"}
	if text, err := empty.Text(); text != "" || err != nil {
		t.Error("null content is empty text")
	}
}

func TestRequestHelpers(t *testing.T) {
	var r ChatRequest
	if err := json.Unmarshal([]byte(`{"model":"m","max_tokens":10,"max_completion_tokens":20,"stop":["a","b"],"tools":[]}`), &r); err != nil {
		t.Fatal(err)
	}
	if n, ok := r.MaxOutputTokens(); !ok || n != 20 {
		t.Errorf("max tokens = %d", n)
	}
	if stops, err := r.StopSequences(); err != nil || len(stops) != 2 {
		t.Errorf("stops = %v %v", stops, err)
	}
	if r.HasTools() {
		t.Error("empty tools list is not tools")
	}
	r.Stop = json.RawMessage(`42`)
	if _, err := r.StopSequences(); err == nil {
		t.Error("numeric stop accepted")
	}
}
