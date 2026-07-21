package sim

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

type Runtime struct {
	Mode     string
	Model    string
	requests atomic.Uint64
}

func (s *Runtime) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /predict", s.predict)
	mux.HandleFunc("POST /v1/completions", s.completions)
	mux.HandleFunc("POST /v1/chat/completions", s.chatCompletions)
	mux.HandleFunc("GET /metrics", s.metrics)
	return mux
}

func (s *Runtime) predict(w http.ResponseWriter, r *http.Request) {
	s.requests.Add(1)
	var input any
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"model": s.Model, "predictions": []any{input}, "runtime": "forge-predictive-sim"})
}

func (s *Runtime) completions(w http.ResponseWriter, r *http.Request) {
	s.requests.Add(1)
	var request struct {
		Model     string `json:"model"`
		Prompt    string `json:"prompt"`
		MaxTokens int    `json:"max_tokens"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	model := request.Model
	if model == "" {
		model = s.Model
	}
	text := "simulated completion: " + request.Prompt
	writeJSON(w, http.StatusOK, map[string]any{"id": fmt.Sprintf("cmpl-%d", time.Now().UnixNano()), "object": "text_completion", "created": time.Now().Unix(), "model": model, "choices": []any{map[string]any{"index": 0, "text": text, "finish_reason": "stop"}}, "usage": usage(request.Prompt, text)})
}

func (s *Runtime) chatCompletions(w http.ResponseWriter, r *http.Request) {
	s.requests.Add(1)
	var request struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	model := request.Model
	if model == "" {
		model = s.Model
	}
	content := ""
	for i := len(request.Messages) - 1; i >= 0; i-- {
		if request.Messages[i].Role == "user" {
			content = request.Messages[i].Content
			break
		}
	}
	response := "simulated response: " + content
	writeJSON(w, http.StatusOK, map[string]any{"id": fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano()), "object": "chat.completion", "created": time.Now().Unix(), "model": model, "choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": response}, "finish_reason": "stop"}}, "usage": usage(content, response), "system_fingerprint": "forge-llmd-sim"})
}

func (s *Runtime) metrics(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	_, _ = fmt.Fprintf(w, "# HELP forge_sim_requests_total Requests served by the local inference simulator.\n# TYPE forge_sim_requests_total counter\nforge_sim_requests_total{mode=%q,model=%q} %d\n", s.Mode, s.Model, s.requests.Load())
}

func usage(prompt, response string) map[string]int {
	promptTokens := len(strings.Fields(prompt))
	completionTokens := len(strings.Fields(response))
	return map[string]int{"prompt_tokens": promptTokens, "completion_tokens": completionTokens, "total_tokens": promptTokens + completionTokens}
}

type ArtifactStore struct{ Root string }

func (s *ArtifactStore) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("PUT /artifacts/{path...}", s.put)
	mux.HandleFunc("GET /artifacts/{path...}", s.get)
	return mux
}

func (s *ArtifactStore) path(r *http.Request) (string, error) {
	relative := filepath.Clean(r.PathValue("path"))
	if relative == "." || strings.HasPrefix(relative, "..") || filepath.IsAbs(relative) {
		return "", fmt.Errorf("invalid artifact path")
	}
	root := s.Root
	if root == "" {
		root = "/data"
	}
	return filepath.Join(root, relative), nil
}

func (s *ArtifactStore) put(w http.ResponseWriter, r *http.Request) {
	path, err := s.path(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := os.WriteFile(path, data, 0o640); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"path": r.PathValue("path"), "size": len(data)})
}

func (s *ArtifactStore) get(w http.ResponseWriter, r *http.Request) {
	path, err := s.path(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "artifact not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func PublishArtifact(url, run string) error {
	payload, _ := json.Marshal(map[string]any{"run": run, "status": "succeeded", "createdAt": time.Now().UTC().Format(time.RFC3339Nano)})
	var lastErr error
	for attempt := 0; attempt < 10; attempt++ {
		request, _ := http.NewRequest(http.MethodPut, url, strings.NewReader(string(payload)))
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		if err == nil && response.StatusCode >= 200 && response.StatusCode < 300 {
			_ = response.Body.Close()
			return nil
		}
		if err == nil {
			body, _ := io.ReadAll(response.Body)
			_ = response.Body.Close()
			err = fmt.Errorf("artifact store returned %s: %s", response.Status, strings.TrimSpace(string(body)))
		}
		lastErr = err
		time.Sleep(time.Duration(attempt+1) * 250 * time.Millisecond)
	}
	return lastErr
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
