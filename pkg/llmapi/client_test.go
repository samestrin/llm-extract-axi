package llmapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLLMClient_Complete_Success(t *testing.T) {
	// Create mock server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Verify request
		if r.Method != "POST" {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			t.Errorf("expected path to end with /chat/completions, got %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("expected Authorization header 'Bearer test-key', got %s", r.Header.Get("Authorization"))
		}

		// Verify request body
		body, _ := io.ReadAll(r.Body)
		var req ChatRequest
		_ = json.Unmarshal(body, &req)
		if req.Model != "test-model" {
			t.Errorf("expected model 'test-model', got %s", req.Model)
		}

		// Return mock response
		resp := ChatResponse{
			Choices: []Choice{
				{
					Message: Message{
						Role:    "assistant",
						Content: "Test response content",
					},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	result, err := client.Complete("Test prompt", 10*time.Second)

	if err != nil {
		t.Fatalf("Complete failed: %v", err)
	}
	if result != "Test response content" {
		t.Errorf("expected 'Test response content', got %s", result)
	}
}

func TestLLMClient_Complete_APIError(t *testing.T) {
	// Create mock server that returns error
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"error": map[string]string{
				"message": "Invalid API key",
			},
		})
	}))
	defer server.Close()

	client := NewLLMClient("invalid-key", server.URL, "test-model")
	_, err := client.Complete("Test prompt", 10*time.Second)

	if err == nil {
		t.Error("expected error for 401 response")
	}
}

// Defends the API error text: newAPIError returns the populated *APIError
// itself, so Error() names the status and message exactly once (not doubled
// as a fmt.Errorf wrap around an APIError whose Error() repeated them), and
// errors.As still finds the *APIError for the retry logic.
func TestNewAPIErrorIsSingleAndAsable(t *testing.T) {
	t.Run("message", func(t *testing.T) {
		err := newAPIError(http.StatusUnauthorized, []byte(`{"error":{"message":"bad key"}}`))
		if got := err.Error(); got != "API error (401): bad key" {
			t.Errorf("Error() = %q, want the exact single message", got)
		}
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized || apiErr.ErrorInfo.Message != "bad key" {
			t.Errorf("errors.As did not find the *APIError: %+v", apiErr)
		}
	})
	t.Run("no message", func(t *testing.T) {
		err := newAPIError(http.StatusInternalServerError, []byte("not json"))
		if got := err.Error(); got != "API error (500): status 500" {
			t.Errorf("Error() = %q, want the status fallback", got)
		}
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusInternalServerError {
			t.Errorf("errors.As did not find the *APIError: %+v", apiErr)
		}
	})
}

func TestLLMClient_Complete_Timeout(t *testing.T) {
	// Create slow mock server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(ChatResponse{})
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	_, err := client.Complete("Test prompt", 50*time.Millisecond)

	if err == nil {
		t.Error("expected timeout error")
	}
}

func TestLLMClient_Complete_InvalidJSON(t *testing.T) {
	// Create mock server that returns invalid JSON
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	_, err := client.Complete("Test prompt", 10*time.Second)

	if err == nil {
		t.Error("expected error for invalid JSON response")
	}
}

func TestLLMClient_Complete_EmptyResponse(t *testing.T) {
	// Create mock server that returns empty choices
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := ChatResponse{Choices: []Choice{}}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	_, err := client.Complete("Test prompt", 10*time.Second)

	if err == nil {
		t.Error("expected error for empty choices")
	}
}

func TestNewLLMClient(t *testing.T) {
	client := NewLLMClient("api-key", "https://api.example.com", "model-1")

	if client.APIKey != "api-key" {
		t.Errorf("expected APIKey 'api-key', got %s", client.APIKey)
	}
	if client.BaseURL != "https://api.example.com" {
		t.Errorf("expected BaseURL 'https://api.example.com', got %s", client.BaseURL)
	}
	if client.Model != "model-1" {
		t.Errorf("expected Model 'model-1', got %s", client.Model)
	}
	if client.HTTPClient == nil {
		t.Error("expected HTTPClient to be initialized")
	}
}

func TestLLMClient_Timeout_NotRetried(t *testing.T) {
	var mu sync.Mutex
	callCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		callCount++
		mu.Unlock()
		time.Sleep(300 * time.Millisecond) // hang past the per-attempt timeout
		_ = json.NewEncoder(w).Encode(ChatResponse{Choices: []Choice{{Message: Message{Content: "late"}}}})
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	client.HTTPClient.Timeout = 50 * time.Millisecond
	client.RetryDelay = 10 * time.Millisecond

	_, err := client.Complete("Test prompt", 5*time.Second)

	if err == nil {
		t.Fatal("expected timeout error")
	}
	mu.Lock()
	got := callCount
	mu.Unlock()
	// A timed-out request re-sends the full prompt and forces the backend to
	// repeat the entire prefill — retrying it is deterministic waste.
	if got != 1 {
		t.Errorf("server invoked %d times, want exactly 1 (timeouts must not be retried)", got)
	}
}

func TestLLMClient_TransientNetworkError_StillRetried(t *testing.T) {
	var mu sync.Mutex
	callCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		callCount++
		n := callCount
		mu.Unlock()
		if n < 2 {
			// Abort the connection without a response: the client sees a
			// non-timeout network error (connection reset), which must
			// remain retryable.
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Fatal("server does not support hijacking")
			}
			conn, _, _ := hj.Hijack()
			_ = conn.Close()
			return
		}
		_ = json.NewEncoder(w).Encode(ChatResponse{Choices: []Choice{{Message: Message{Content: "recovered"}}}})
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	client.RetryDelay = 10 * time.Millisecond

	result, err := client.Complete("Test prompt", 5*time.Second)

	if err != nil {
		t.Fatalf("Complete failed: %v (transient network errors must stay retryable)", err)
	}
	if result != "recovered" {
		t.Errorf("result = %q, want \"recovered\"", result)
	}
	mu.Lock()
	got := callCount
	mu.Unlock()
	if got < 2 {
		t.Errorf("server invoked %d times, want >= 2 (retry after connection reset)", got)
	}
}

// Defends the structured request shape: CompleteMessagesWithFormat puts the
// response_format on the wire, and CompleteMessages leaves it off, so an
// endpoint that does not know the field is never sent it unasked.
func TestCompleteMessagesWithFormatSendsResponseFormat(t *testing.T) {
	var bodies []map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{}"}}]}`))
	}))
	defer srv.Close()
	c := NewLLMClient("k", srv.URL, "m")
	msgs := []Message{{Role: "user", Content: "hi"}}
	format := JSONSchemaFormat("extraction", json.RawMessage(`{"type":"object"}`))
	if _, err := c.CompleteMessagesWithFormat(context.Background(), msgs, format); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CompleteMessages(context.Background(), msgs); err != nil {
		t.Fatal(err)
	}
	want := `{"type":"json_schema","json_schema":{"name":"extraction","schema":{"type":"object"}}}`
	if got := string(bodies[0]["response_format"]); got != want {
		t.Errorf("response_format = %s, want %s", got, want)
	}
	if _, ok := bodies[1]["response_format"]; ok {
		t.Errorf("CompleteMessages sent response_format: %s", bodies[1]["response_format"])
	}
}
