package llmapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
		err := newAPIError(http.StatusUnauthorized, []byte(`{"error":{"message":"bad key"}}`), "7")
		if got := err.Error(); got != "API error (401): bad key" {
			t.Errorf("Error() = %q, want the exact single message", got)
		}
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized || apiErr.ErrorInfo.Message != "bad key" {
			t.Errorf("errors.As did not find the *APIError: %+v", apiErr)
		}
		if apiErr.RetryAfter != "7" {
			t.Errorf("RetryAfter = %q, want the response header value %q", apiErr.RetryAfter, "7")
		}
	})
	t.Run("no message", func(t *testing.T) {
		err := newAPIError(http.StatusInternalServerError, []byte("not json"), "")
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

// Defends the contract a broken 200 reply fails at once, not after a real-time
// retry budget: the injected fake sleep records every retry wait, so a test
// that only asserted "an error came back" would pass while the client waited
// through MaxRetries x RetryDelay in real time. Asserting 0 sleeps, the exact
// final error text and one server hit keeps this test under 1s and makes a
// regression that waits in real time fail on the call-count assertion.
func TestLLMClient_Complete_InvalidJSON(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		_, _ = w.Write([]byte("not json"))
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	sleeps := 0
	client.sleep = func(_ context.Context, _ time.Duration) error {
		sleeps++
		return nil
	}

	_, err := client.Complete("Test prompt", 10*time.Second)
	if err == nil {
		t.Fatal("request succeeded, want failure for invalid JSON response")
	}
	if want := "failed to parse response: invalid character 'o' in literal null (expecting 'u')"; err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
	if sleeps != 0 {
		t.Errorf("retry wait ran %d times, want 0 (a broken 200 reply must not be retried)", sleeps)
	}
	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 1 {
		t.Errorf("server invoked %d times, want exactly 1", gotCalls)
	}
}

// Defends the same fail-at-once contract for a 200 reply with no choices: the
// final error text names the empty choices array, the injected fake sleep is
// never called, and the server sees exactly one request, so a regression that
// waits in real time or retries the reply fails this test's bounds.
func TestLLMClient_Complete_EmptyResponse(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		resp := ChatResponse{Choices: []Choice{}}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	sleeps := 0
	client.sleep = func(_ context.Context, _ time.Duration) error {
		sleeps++
		return nil
	}

	_, err := client.Complete("Test prompt", 10*time.Second)
	if err == nil {
		t.Fatal("request succeeded, want failure for empty choices")
	}
	if want := "no choices in response"; err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
	if sleeps != 0 {
		t.Errorf("retry wait ran %d times, want 0 (a broken 200 reply must not be retried)", sleeps)
	}
	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 1 {
		t.Errorf("server invoked %d times, want exactly 1", gotCalls)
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

type retryAfterWaitCase struct {
	name       string
	statusCode int
	header     string
	wantDelay  time.Duration
}

func retryAfterWaitCases(now time.Time) []retryAfterWaitCase {
	return []retryAfterWaitCase{
		{name: "delta seconds", statusCode: http.StatusTooManyRequests, header: "3", wantDelay: 3 * time.Second},
		{name: "future HTTP date", statusCode: http.StatusServiceUnavailable, header: now.Add(4 * time.Second).Format(http.TimeFormat), wantDelay: 4 * time.Second},
		{name: "past HTTP date uses fallback", statusCode: http.StatusTooManyRequests, header: now.Add(-time.Second).Format(http.TimeFormat), wantDelay: 2 * time.Second},
		{name: "missing header uses fallback", statusCode: http.StatusServiceUnavailable, wantDelay: 2 * time.Second},
		{name: "malformed header uses fallback", statusCode: http.StatusTooManyRequests, header: "soon", wantDelay: 2 * time.Second},
		{name: "negative delta uses fallback", statusCode: http.StatusServiceUnavailable, header: "-1", wantDelay: 2 * time.Second},
		{name: "exactly at cap", statusCode: http.StatusTooManyRequests, header: "30", wantDelay: 30 * time.Second},
	}
}

func runRetryAfterWaitCase(t *testing.T, streaming bool, tc retryAfterWaitCase, now time.Time) {
	t.Helper()
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			if tc.header != "" {
				w.Header().Set("Retry-After", tc.header)
			}
			w.WriteHeader(tc.statusCode)
			return
		}
		if streaming {
			flusher := sseHandler(t, w)
			_, _ = fmt.Fprint(w, sseChunkBody("recovered"))
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			flusher.Flush()
			return
		}
		_ = json.NewEncoder(w).Encode(ChatResponse{Choices: []Choice{{Message: Message{Content: "recovered"}}}})
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	client.now = func() time.Time { return now }
	var sleeps []time.Duration
	client.sleep = func(_ context.Context, delay time.Duration) error {
		sleeps = append(sleeps, delay)
		return nil
	}

	var result string
	var err error
	if streaming {
		result, err = client.CompleteMessagesStream(t.Context(), []Message{{Role: "user", Content: "hi"}}, time.Second)
	} else {
		result, err = client.CompleteMessages(t.Context(), []Message{{Role: "user", Content: "hi"}})
	}
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	if result != "recovered" {
		t.Errorf("result = %q, want %q", result, "recovered")
	}
	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 2 {
		t.Errorf("server invoked %d times, want 2", gotCalls)
	}
	if len(sleeps) != 1 || sleeps[0] != tc.wantDelay {
		t.Errorf("sleeps = %v, want [%s]", sleeps, tc.wantDelay)
	}
}

// Defends endpoint-directed waits and the legacy fallback schedule: only a
// valid 429/503 Retry-After replaces the fixed delay, with 30 seconds allowed.
func TestLLMClient_RetryAfterWait(t *testing.T) {
	now := time.Date(2026, time.December, 15, 12, 0, 0, 0, time.UTC)
	for _, tc := range retryAfterWaitCases(now) {
		t.Run(tc.name, func(t *testing.T) {
			runRetryAfterWaitCase(t, false, tc, now)
		})
	}
}

func runRetryAfterStopCase(t *testing.T, streaming bool, header string, timeLeft time.Duration, now time.Time) {
	t.Helper()
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		w.Header().Set("Retry-After", header)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()

	// The HTTP transport uses the real context clock, so anchor its deadline to
	// the same fixed instant supplied to the retry helper.
	ctx := t.Context()
	if timeLeft > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, now.Add(timeLeft))
		defer cancel()
	}
	client := NewLLMClient("test-key", server.URL, "test-model")
	client.now = func() time.Time { return now }
	var sleeps []time.Duration
	client.sleep = func(_ context.Context, delay time.Duration) error {
		sleeps = append(sleeps, delay)
		return nil
	}

	var err error
	if streaming {
		_, err = client.CompleteMessagesStream(ctx, []Message{{Role: "user", Content: "hi"}}, time.Second)
	} else {
		_, err = client.CompleteMessages(ctx, []Message{{Role: "user", Content: "hi"}})
	}
	if err == nil {
		t.Fatal("request succeeded, want immediate Retry-After failure")
	}
	if !strings.Contains(err.Error(), "429") || !strings.Contains(err.Error(), header) {
		t.Errorf("error = %q, want status 429 and exact Retry-After value %q", err, header)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.RetryAfter != header {
		t.Errorf("errors.As did not preserve the APIError and Retry-After: %v", err)
	}
	if timeLeft > 0 && !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want context.DeadlineExceeded in the chain", err)
	}
	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 1 {
		t.Errorf("server invoked %d times, want 1 (no retry may be sent)", gotCalls)
	}
	if len(sleeps) != 0 {
		t.Errorf("sleeps = %v, want none", sleeps)
	}
}

// Defends the fixed ceiling and whole-call timeout: an excessive wait fails
// before sleeping or re-sending, retaining both API and deadline causes.
func TestLLMClient_RetryAfterStopsRetries(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	t.Run("over cap delta", func(t *testing.T) {
		runRetryAfterStopCase(t, false, "31", 0, now)
	})
	t.Run("over cap HTTP date", func(t *testing.T) {
		runRetryAfterStopCase(t, false, now.Add(31*time.Second).Format(http.TimeFormat), 0, now)
	})
	t.Run("over cap long delta", func(t *testing.T) {
		runRetryAfterStopCase(t, false, "200000000000000000000000000000", 0, now)
	})
	t.Run("no room for retry", func(t *testing.T) {
		runRetryAfterStopCase(t, false, "10", 10*time.Second, now)
	})
}

type retriesExhaustedCase struct {
	name       string
	statusCode int
	header     string
	wantErr    string
}

func retriesExhaustedCases() []retriesExhaustedCase {
	return []retriesExhaustedCase{
		{
			name:       "429 with Retry-After",
			statusCode: http.StatusTooManyRequests,
			header:     "1",
			wantErr:    `max retries exceeded after 4 attempts (status 429, last Retry-After "1"): API error (429): status 429`,
		},
		{
			name:       "429 without Retry-After",
			statusCode: http.StatusTooManyRequests,
			wantErr:    `max retries exceeded after 4 attempts (status 429): API error (429): status 429`,
		},
		{
			name:       "503 with Retry-After",
			statusCode: http.StatusServiceUnavailable,
			header:     "2",
			wantErr:    `max retries exceeded after 4 attempts (status 503, last Retry-After "2"): API error (503): status 503`,
		},
		{
			name:       "503 without Retry-After",
			statusCode: http.StatusServiceUnavailable,
			wantErr:    `max retries exceeded after 4 attempts (status 503): API error (503): status 503`,
		},
	}
}

func runRetriesExhaustedCase(t *testing.T, streaming bool, tc retriesExhaustedCase) {
	t.Helper()
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		if tc.header != "" {
			w.Header().Set("Retry-After", tc.header)
		}
		w.WriteHeader(tc.statusCode)
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	client.sleep = func(_ context.Context, _ time.Duration) error { return nil }

	var err error
	if streaming {
		_, err = client.CompleteMessagesStream(t.Context(), []Message{{Role: "user", Content: "hi"}}, time.Second)
	} else {
		_, err = client.CompleteMessages(t.Context(), []Message{{Role: "user", Content: "hi"}})
	}
	if err == nil {
		t.Fatal("request succeeded, want failure after retries")
	}
	if err.Error() != tc.wantErr {
		t.Errorf("error = %q\nwant    %q", err.Error(), tc.wantErr)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != tc.statusCode {
		t.Errorf("errors.As did not find the *APIError with status %d: %v", tc.statusCode, err)
	}
	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 4 {
		t.Errorf("server invoked %d times, want 4", gotCalls)
	}
}

// Defends a failed run saying what happened: the final error names the
// status, how many requests were sent and the last Retry-After the endpoint
// gave (and omits that part when it gave none), not a bare "max retries
// exceeded", while errors.As still reaches the *APIError.
func TestLLMClient_RetriesExhaustedError(t *testing.T) {
	for _, tc := range retriesExhaustedCases() {
		t.Run(tc.name, func(t *testing.T) {
			runRetriesExhaustedCase(t, false, tc)
		})
	}
}

// runRetryAfterThenResetCase answers the first request 429 with Retry-After
// "2" and resets every later connection, so the final attempt is a transport
// error that carries no status.
func runRetryAfterThenResetCase(t *testing.T, streaming bool) {
	t.Helper()
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("server does not support hijacking")
			return
		}
		conn, _, _ := hj.Hijack()
		_ = conn.Close()
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	sleeps := 0
	client.sleep = func(_ context.Context, _ time.Duration) error {
		sleeps++
		return nil
	}

	var err error
	if streaming {
		_, err = client.CompleteMessagesStream(t.Context(), []Message{{Role: "user", Content: "hi"}}, time.Second)
	} else {
		_, err = client.CompleteMessages(t.Context(), []Message{{Role: "user", Content: "hi"}})
	}
	if err == nil {
		t.Fatal("request succeeded, want failure after retries")
	}

	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		t.Fatalf("errors.As did not find the final *url.Error: %v", err)
	}
	if !errors.Is(err, urlErr) {
		t.Errorf("errors.Is did not find the final cause %v in %v", urlErr, err)
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		t.Errorf("errors.As found an *APIError (status %d), but the final attempt was a transport error", apiErr.StatusCode)
	}
	want := `max retries exceeded after 4 attempts (last Retry-After "2"): request failed: ` + urlErr.Error()
	if err.Error() != want {
		t.Errorf("error = %q\nwant    %q", err.Error(), want)
	}

	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 4 || sleeps != 3 {
		t.Errorf("server invoked %d times with %d waits, want 4 and 3", gotCalls, sleeps)
	}
}

// Defends a failed run telling the truth about the endpoint: a 429 that sent
// Retry-After followed by connection resets still names that Retry-After,
// instead of dropping it because the last attempt had no status.
func TestLLMClient_RetriesExhausted_RetryAfterThenReset(t *testing.T) {
	runRetryAfterThenResetCase(t, false)
}

// Defends the attempt count against an off-by-one and the Retry-After part
// against reporting a stale value: the header is the last one seen across
// attempts even when the final response sent none, and a non-API final error
// carries no status part.
func TestRetriesExhaustedErrText(t *testing.T) {
	apiErr := newAPIError(http.StatusBadGateway, nil, "")
	if got, want := retriesExhaustedErr(2, apiErr, "5").Error(),
		`max retries exceeded after 2 attempts (status 502, last Retry-After "5"): API error (502): status 502`; got != want {
		t.Errorf("error = %q, want %q", got, want)
	}
	netErr := errors.New("request failed: connection refused")
	got := retriesExhaustedErr(4, netErr, "")
	if want := "max retries exceeded after 4 attempts: request failed: connection refused"; got.Error() != want {
		t.Errorf("error = %q, want %q", got, want)
	}
	if !errors.Is(got, netErr) {
		t.Errorf("error chain lost the last request error: %v", got)
	}
	got = retriesExhaustedErr(4, netErr, "2")
	if want := `max retries exceeded after 4 attempts (last Retry-After "2"): request failed: connection refused`; got.Error() != want {
		t.Errorf("error = %q, want %q", got, want)
	}
	if !errors.Is(got, netErr) {
		t.Errorf("error chain lost the last request error: %v", got)
	}
}

// Defends against a broken endpoint being billed four times for one call: a
// 200 reply that cannot be parsed, or that has no choices, is the endpoint's
// answer, not a network fault, so it fails at once with its own message and
// the endpoint sees exactly one request.
func TestLLMClient_BadReplyNotRetried(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		wantErr string
	}{
		{"invalid JSON", "{", "failed to parse response: unexpected end of JSON input"},
		{"empty choices", `{"choices":[]}`, "no choices in response"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				calls++
				mu.Unlock()
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			client := NewLLMClient("test-key", server.URL, "test-model")
			sleeps := 0
			client.sleep = func(_ context.Context, _ time.Duration) error {
				sleeps++
				return nil
			}

			_, err := client.CompleteMessages(t.Context(), []Message{{Role: "user", Content: "hi"}})
			if err == nil {
				t.Fatal("request succeeded, want failure for a broken reply")
			}
			if err.Error() != tc.wantErr {
				t.Errorf("error = %q, want %q", err.Error(), tc.wantErr)
			}
			mu.Lock()
			gotCalls := calls
			mu.Unlock()
			if gotCalls != 1 {
				t.Errorf("server invoked %d times, want exactly 1 (a broken 200 reply must not be retried)", gotCalls)
			}
			if sleeps != 0 {
				t.Errorf("retry wait ran %d times, want 0", sleeps)
			}
		})
	}
}

// Defends the parse error's cause surviving the no-retry marker: a caller
// can still reach the *json.SyntaxError behind "failed to parse response".
func TestLLMClient_BadReplyKeepsCause(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	client.sleep = func(_ context.Context, _ time.Duration) error { return nil }

	_, err := client.CompleteMessages(t.Context(), []Message{{Role: "user", Content: "hi"}})
	var syntaxErr *json.SyntaxError
	if !errors.As(err, &syntaxErr) {
		t.Errorf("errors.As did not find the *json.SyntaxError: %v", err)
	}
}

// finishReasonCases are the finish_reason shapes an endpoint can send: the two
// that matter downstream, and the absent, empty and null forms that must all
// read as no reason rather than as a made-up one.
var finishReasonCases = []struct {
	name  string
	field string // the raw `"finish_reason":...` member, or "" for none
	want  string
}{
	{"length", `,"finish_reason":"length"`, "length"},
	{"stop", `,"finish_reason":"stop"`, "stop"},
	{"absent", ``, ""},
	{"empty", `,"finish_reason":""`, ""},
	{"null", `,"finish_reason":null`, ""},
}

// plainReplyBody is a raw chat completion body whose one choice carries field.
func plainReplyBody(content, field string) string {
	return `{"choices":[{"index":0,"message":{"role":"assistant","content":"` + content + `"}` + field + `}]}`
}

func TestCompleteMessagesReplyReturnsFinishReason(t *testing.T) {
	// Defends the plain path handing back the reply's finish_reason. Before it
	// did, a reply the model cut at its output limit ("length") came back as
	// bare content, indistinguishable from a finished ("stop") answer.
	for _, tc := range finishReasonCases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, plainReplyBody("the answer", tc.field))
			}))
			defer server.Close()

			client := NewLLMClient("test-key", server.URL, "test-model")
			reply, err := client.CompleteMessagesReply(t.Context(), []Message{{Role: "user", Content: "hi"}}, nil)
			if err != nil {
				t.Fatalf("CompleteMessagesReply failed: %v", err)
			}
			if reply.Content != "the answer" {
				t.Errorf("Content = %q, want %q", reply.Content, "the answer")
			}
			if reply.FinishReason != tc.want {
				t.Errorf("FinishReason = %q, want %q", reply.FinishReason, tc.want)
			}
		})
	}
}

func TestCompleteMessagesReplySendsResponseFormat(t *testing.T) {
	// Defends the reply method sending the same request as
	// CompleteMessagesWithFormat: a format dropped on the new path would let a
	// --schema run silently ask for free text.
	var got ChatRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		_, _ = io.WriteString(w, plainReplyBody("{}", `,"finish_reason":"stop"`))
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	format := JSONSchemaFormat("answer", json.RawMessage(`{"type":"object"}`))
	if _, err := client.CompleteMessagesReply(t.Context(), []Message{{Role: "user", Content: "hi"}}, format); err != nil {
		t.Fatalf("CompleteMessagesReply failed: %v", err)
	}
	if got.ResponseFormat == nil || got.ResponseFormat.Type != "json_schema" || got.Stream {
		t.Errorf("request = %+v, want a non-streaming json_schema request", got)
	}
}

// usageCases are the usage shapes an endpoint can send. Only a usage carrying
// both counts is measured: decoding a missing or null count as zero would
// understate what a run cost.
var usageCases = []struct {
	name  string
	field string // the raw `"usage":...` member, or "" for none
	want  *Usage
}{
	{"both", `,"usage":{"prompt_tokens":12,"completion_tokens":34,"total_tokens":46}`, &Usage{PromptTokens: 12, CompletionTokens: 34}},
	{"explicit zero", `,"usage":{"prompt_tokens":0,"completion_tokens":0}`, &Usage{}},
	{"absent", ``, nil},
	{"null", `,"usage":null`, nil},
	{"empty object", `,"usage":{}`, nil},
	{"only prompt", `,"usage":{"prompt_tokens":12}`, nil},
	{"only completion", `,"usage":{"completion_tokens":34}`, nil},
	{"null prompt", `,"usage":{"prompt_tokens":null,"completion_tokens":34}`, nil},
	{"null completion", `,"usage":{"prompt_tokens":12,"completion_tokens":null}`, nil},
	// A count sent in a shape the client does not expect must not fail a
	// reply the run was already billed for: a whole float or a numeric string
	// still reads, and anything else is unreported.
	{"whole float", `,"usage":{"prompt_tokens":12.0,"completion_tokens":34}`, &Usage{PromptTokens: 12, CompletionTokens: 34}},
	{"numeric string", `,"usage":{"prompt_tokens":"12","completion_tokens":34}`, &Usage{PromptTokens: 12, CompletionTokens: 34}},
	{"fractional", `,"usage":{"prompt_tokens":12.5,"completion_tokens":34}`, nil},
	{"negative", `,"usage":{"prompt_tokens":-1,"completion_tokens":34}`, nil},
	{"text count", `,"usage":{"prompt_tokens":"many","completion_tokens":34}`, nil},
	{"bool count", `,"usage":{"prompt_tokens":true,"completion_tokens":34}`, nil},
	{"not an object", `,"usage":"n/a"`, nil},
}

// plainUsageBody is a raw chat completion body with one choice and field.
func plainUsageBody(content, field string) string {
	return `{"choices":[{"index":0,"message":{"role":"assistant","content":"` + content + `"},"finish_reason":"stop"}]` + field + `}`
}

// checkUsage fails t unless got is the same report as want: both unreported,
// or both measured with equal counts.
func checkUsage(t *testing.T, got, want *Usage) {
	t.Helper()
	switch {
	case want == nil && got != nil:
		t.Errorf("Usage = %+v, want unreported (nil)", *got)
	case want != nil && got == nil:
		t.Errorf("Usage = nil, want %+v", *want)
	case want != nil && *got != *want:
		t.Errorf("Usage = %+v, want %+v", *got, *want)
	}
}

func TestCompleteMessagesReplyReturnsUsage(t *testing.T) {
	// Defends the plain path handing back the reply's token usage, and
	// reporting it as unreported rather than as zero when either count is
	// missing or null: a zero would understate the cost of the run.
	for _, tc := range usageCases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, plainUsageBody("the answer", tc.field))
			}))
			defer server.Close()

			client := NewLLMClient("test-key", server.URL, "test-model")
			reply, err := client.CompleteMessagesReply(t.Context(), []Message{{Role: "user", Content: "hi"}}, nil)
			if err != nil {
				t.Fatalf("CompleteMessagesReply failed: %v", err)
			}
			if reply.Content != "the answer" || reply.FinishReason != "stop" {
				t.Errorf("reply = %+v, want content %q and reason %q", reply, "the answer", "stop")
			}
			checkUsage(t, reply.Usage, tc.want)
		})
	}
}
