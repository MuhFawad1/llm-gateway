package server

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/MuhFawad1/llm-gateway/internal/openai"
)

// sseWriter streams chat.completion.chunk events. Headers go out with the first chunk,
// so until then the router may still fall back to another target.
type sseWriter struct {
	mu         sync.Mutex
	w          http.ResponseWriter
	flusher    http.Flusher
	started    bool
	firstChunk time.Time // when the first upstream chunk was written; zero until then
}

func newSSEWriter(w http.ResponseWriter) *sseWriter {
	flusher, _ := w.(http.Flusher)
	return &sseWriter{w: w, flusher: flusher}
}

func (s *sseWriter) begin() {
	if s.started {
		return
	}
	h := s.w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	s.w.WriteHeader(http.StatusOK)
	s.started = true
}

func (s *sseWriter) write(data []byte) error {
	s.begin()
	if _, err := s.w.Write([]byte("data: ")); err != nil {
		return err
	}
	if _, err := s.w.Write(data); err != nil {
		return err
	}
	if _, err := s.w.Write([]byte("\n\n")); err != nil {
		return err
	}
	if s.flusher != nil {
		s.flusher.Flush()
	}
	return nil
}

// WriteChunk implements provider.ChunkWriter.
func (s *sseWriter) WriteChunk(data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.firstChunk.IsZero() {
		s.firstChunk = time.Now()
	}
	return s.write(data)
}

// FirstChunkAt reports when the first chunk was written, if there was one.
func (s *sseWriter) FirstChunkAt() (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.firstChunk, !s.firstChunk.IsZero()
}

// Started implements provider.ChunkWriter.
func (s *sseWriter) Started() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.started
}

// WriteError reports a failure after the stream began (HTTP status is already 200).
func (s *sseWriter) WriteError(message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, _ := json.Marshal(openai.ErrorBody{Error: openai.ErrorDetail{Message: message, Type: "api_error", Code: "stream_interrupted"}})
	_ = s.write(data)
}

// Done ends the stream the way OpenAI clients expect.
func (s *sseWriter) Done() {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.write([]byte("[DONE]"))
}
