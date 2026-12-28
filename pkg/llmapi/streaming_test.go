package llmapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// sseChunkBody builds one SSE data line carrying a delta content fragment.
func sseChunkBody(content string) string {
	b, _ := json.Marshal(map[string]interface{}{
		"choices": []map[string]interface{}{
			{"delta": map[string]string{"content": content}},
		},
	})
	return "data: " + string(b) + "\n\n"
}

// sseHandler writes SSE headers and returns a flusher.
func sseHandler(t *testing.T, w http.ResponseWriter) http.Flusher {
	t.Helper()
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher, ok := w.(http.Flusher)
	if !ok {
		t.Fatal("response writer does not support flushing")
	}
	return flusher
}

func TestLLMClient_Stream_Success(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req ChatRequest
		_ = json.Unmarshal(body, &req)
		if !req.Stream {
			t.Error("expected stream: true in request body")
		}

		flusher := sseHandler(t, w)
		for _, part := range []string{"Hello", ", ", "world"} {
			_, _ = fmt.Fprint(w, sseChunkBody(part))
			flusher.Flush()
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	result, err := client.CompleteMessagesStream(t.Context(), []Message{{Role: "user", Content: "hi"}}, 5*time.Second)

	if err != nil {
		t.Fatalf("CompleteMessagesStream failed: %v", err)
	}
	if result != "Hello, world" {
		t.Errorf("result = %q, want \"Hello, world\"", result)
	}
}

func TestLLMClient_Stream_MultiLineDataEventIsConcatenated(t *testing.T) {
	// Per the SSE spec an event may carry SEVERAL `data:` lines, and the
	// consumer joins them with "\n" before parsing. The reader decoded each
	// line on its own, so a spec-legal split payload failed to parse instead of
	// assembling. No provider in use emits this shape today, which is exactly
	// why nothing caught it.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher := sseHandler(t, w)
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":\n")
		_, _ = fmt.Fprint(w, "data: {\"content\":\"split\"}}]}\n")
		_, _ = fmt.Fprint(w, "\n")
		flusher.Flush()
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	result, err := client.CompleteMessagesStream(t.Context(), []Message{{Role: "user", Content: "hi"}}, 5*time.Second)

	if err != nil {
		t.Fatalf("a multi-line SSE data event is spec-legal: %v", err)
	}
	if result != "split" {
		t.Errorf("result = %q, want \"split\"", result)
	}
}

func TestLLMClient_Stream_TotalLongerThanIdleWindow(t *testing.T) {
	// Total stream duration (~600ms) exceeds the idle window (250ms), but
	// every inter-chunk gap stays inside it: the stream must complete. This
	// is the scaled equivalent of AC3's "streaming slowly past the old 120s
	// mark completes within the per-agent budget".
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher := sseHandler(t, w)
		for i := 0; i < 10; i++ {
			time.Sleep(60 * time.Millisecond)
			_, _ = fmt.Fprint(w, sseChunkBody("x"))
			flusher.Flush()
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	result, err := client.CompleteMessagesStream(t.Context(), []Message{{Role: "user", Content: "hi"}}, 250*time.Millisecond)

	if err != nil {
		t.Fatalf("CompleteMessagesStream failed: %v", err)
	}
	if result != strings.Repeat("x", 10) {
		t.Errorf("result = %q, want 10 x's", result)
	}
}

func TestIdleRemainingReArmsWhenActivityLanded(t *testing.T) {
	// The watchdog's AfterFunc could fire in the gap between bytes arriving and
	// the Read-driven Reset landing, cancelling a LIVE stream. The race itself
	// is not deterministically reproducible, so the decision it got wrong is
	// extracted here and tested directly: given the last activity time, does the
	// watchdog re-arm or declare the stream idle?
	now := time.Now()
	idle := 150 * time.Millisecond

	// Activity 40ms ago, inside the window: re-arm for the remaining 110ms.
	if got := idleRemaining(now.Add(-40*time.Millisecond), idle, now); got != 110*time.Millisecond {
		t.Errorf("idleRemaining(40ms ago) = %v, want 110ms (re-arm, not cancel)", got)
	}

	// Exactly at the edge, and past it: genuinely idle, so cancel.
	if got := idleRemaining(now.Add(-idle), idle, now); got != 0 {
		t.Errorf("idleRemaining(exactly idle) = %v, want 0 (cancel)", got)
	}
	if got := idleRemaining(now.Add(-300*time.Millisecond), idle, now); got != 0 {
		t.Errorf("idleRemaining(past idle) = %v, want 0 (cancel)", got)
	}
}

func TestLLMClient_Stream_IdleTimeout_KillsStalledStream(t *testing.T) {
	var mu sync.Mutex
	callCount := 0
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		callCount++
		mu.Unlock()
		flusher := sseHandler(t, w)
		_, _ = fmt.Fprint(w, sseChunkBody("partial"))
		flusher.Flush()
		<-done // stall forever
	}))
	defer server.Close()
	defer close(done)

	client := NewLLMClient("test-key", server.URL, "test-model")
	client.RetryDelay = 10 * time.Millisecond

	start := time.Now()
	_, err := client.CompleteMessagesStream(t.Context(), []Message{{Role: "user", Content: "hi"}}, 150*time.Millisecond)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected idle timeout error for stalled stream")
	}
	if !isTimeoutErr(err) {
		t.Errorf("error %v is not classified as a timeout", err)
	}
	if elapsed > 2*time.Second {
		t.Errorf("stalled stream took %v to fail, want ~150ms idle timeout", elapsed)
	}
	mu.Lock()
	got := callCount
	mu.Unlock()
	if got != 1 {
		t.Errorf("server invoked %d times, want exactly 1 (idle timeout must not be retried)", got)
	}
}

func TestLLMClient_Stream_PlainJSONFallback(t *testing.T) {
	// Some OpenAI-compatible gateways ignore stream:true and return a plain
	// JSON completion; the client must still extract the content.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(ChatResponse{
			Choices: []Choice{{Message: Message{Content: "non-streamed answer"}}},
		})
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	result, err := client.CompleteMessagesStream(t.Context(), []Message{{Role: "user", Content: "hi"}}, 5*time.Second)

	if err != nil {
		t.Fatalf("CompleteMessagesStream failed: %v", err)
	}
	if result != "non-streamed answer" {
		t.Errorf("result = %q, want \"non-streamed answer\"", result)
	}
}

func TestLLMClient_Stream_APIError_NonRetryable(t *testing.T) {
	var mu sync.Mutex
	callCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		callCount++
		mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"error": map[string]string{"message": "Invalid API key"},
		})
	}))
	defer server.Close()

	client := NewLLMClient("invalid-key", server.URL, "test-model")
	client.RetryDelay = 10 * time.Millisecond

	_, err := client.CompleteMessagesStream(t.Context(), []Message{{Role: "user", Content: "hi"}}, 5*time.Second)

	if err == nil {
		t.Fatal("expected error for 401 response")
	}
	if !strings.Contains(err.Error(), "Invalid API key") {
		t.Errorf("error %v does not name the actual cause", err)
	}
	mu.Lock()
	got := callCount
	mu.Unlock()
	if got != 1 {
		t.Errorf("server invoked %d times, want exactly 1 (401 is not retryable)", got)
	}
}

func TestLLMClient_Stream_RetryableStatusBeforeContent(t *testing.T) {
	var mu sync.Mutex
	callCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		callCount++
		n := callCount
		mu.Unlock()
		if n < 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		flusher := sseHandler(t, w)
		_, _ = fmt.Fprint(w, sseChunkBody("recovered"))
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	client.RetryDelay = 10 * time.Millisecond
	client.sleep = func(_ context.Context, _ time.Duration) error { return nil }

	result, err := client.CompleteMessagesStream(t.Context(), []Message{{Role: "user", Content: "hi"}}, 5*time.Second)

	if err != nil {
		t.Fatalf("CompleteMessagesStream failed: %v", err)
	}
	if result != "recovered" {
		t.Errorf("result = %q, want \"recovered\"", result)
	}
	mu.Lock()
	got := callCount
	mu.Unlock()
	if got < 2 {
		t.Errorf("server invoked %d times, want >= 2 (503 before content is retryable)", got)
	}
}

func TestLLMClient_Stream_DoneWithoutContent_Errors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher := sseHandler(t, w)
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	_, err := client.CompleteMessagesStream(t.Context(), []Message{{Role: "user", Content: "hi"}}, 5*time.Second)

	if err == nil {
		t.Fatal("expected error for [DONE] with zero content (silently-empty review must fail loudly)")
	}
	if !strings.Contains(err.Error(), "no content") {
		t.Errorf("error = %v, want \"no content in stream\"", err)
	}
}

// Defends the streamed path classing an unusable 200 reply as the plain path
// does: each of these came back as a plain error, so IsBadReply was false for a
// reply the endpoint did send. The request counts pin the retry behaviour, which
// the class must not change: only a stream that sent no bytes at all is re-sent.
func TestLLMClient_Stream_UnusableReplyIsBadReply(t *testing.T) {
	const maxRetries = 2
	cases := []struct {
		name      string
		sse       bool
		body      string
		wantErr   string
		wantCalls int
	}{
		{"plain invalid JSON", false, "{", "failed to parse response: unexpected end of JSON input", 1},
		{"plain empty choices", false, `{"choices":[]}`, "no choices in response", 1},
		{"stream without content, [DONE]", true, "data: [DONE]\n\n", "no content in stream", 1},
		{"stream without content, [DONE] without blank line", true, "data: [DONE]", "no content in stream", 1},
		{"stream without content, EOF", true, sseChunkBody(""), "no content in stream", 1},
		{"stream with zero bytes, EOF", true, "", "max retries exceeded after 3 attempts: no content in stream", maxRetries + 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls, err := streamFailure(t, maxRetries, tc.sse, tc.body)
			if err.Error() != tc.wantErr {
				t.Errorf("error = %q, want %q", err.Error(), tc.wantErr)
			}
			if !IsBadReply(err) {
				t.Errorf("IsBadReply(%v) = false, want true", err)
			}
			if calls != tc.wantCalls {
				t.Errorf("server invoked %d times, want %d", calls, tc.wantCalls)
			}
		})
	}
}

// Defends the bad-reply class staying off a chunk that does not parse: that
// stream broke partway, which is not the same as a reply with no usable body.
func TestLLMClient_Stream_UnparsedChunkIsNotBadReply(t *testing.T) {
	calls, err := streamFailure(t, 2, true, "data: {\n\n")
	if !strings.Contains(err.Error(), "failed to parse stream chunk") {
		t.Errorf("error = %v, want \"failed to parse stream chunk\"", err)
	}
	if IsBadReply(err) {
		t.Errorf("IsBadReply(%v) = true, want false", err)
	}
	if calls != 1 {
		t.Errorf("server invoked %d times, want exactly 1", calls)
	}
}

// streamFailure sends one streaming request to an endpoint that always answers
// 200 with body, and returns how many requests the endpoint saw and the error.
func streamFailure(t *testing.T, maxRetries int, sse bool, body string) (int, error) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if sse {
			sseHandler(t, w)
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	client.MaxRetries = maxRetries
	client.sleep = func(_ context.Context, _ time.Duration) error { return nil }

	_, err := client.CompleteMessagesStreamReply(t.Context(), []Message{{Role: "user", Content: "hi"}}, 5*time.Second)
	if err == nil {
		t.Fatal("request succeeded, want failure for an unusable reply")
	}
	return int(calls.Load()), err
}

func TestLLMClient_Stream_JSONFallback_SlowBodyIsLive(t *testing.T) {
	// A gateway that ignores stream:true and drip-feeds the JSON body: the
	// total download (~450ms) exceeds the idle window (200ms), but bytes
	// keep arriving — byte-level liveness must keep the watchdog at bay.
	payload, _ := json.Marshal(ChatResponse{
		Choices: []Choice{{Message: Message{Content: "slow but steady"}}},
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		for i := 0; i < len(payload); i += 16 {
			end := i + 16
			if end > len(payload) {
				end = len(payload)
			}
			_, _ = w.Write(payload[i:end])
			flusher.Flush()
			time.Sleep(50 * time.Millisecond)
		}
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	result, err := client.CompleteMessagesStream(t.Context(), []Message{{Role: "user", Content: "hi"}}, 200*time.Millisecond)

	if err != nil {
		t.Fatalf("CompleteMessagesStream failed: %v (actively-arriving bytes were mislabeled as idle)", err)
	}
	if result != "slow but steady" {
		t.Errorf("result = %q, want \"slow but steady\"", result)
	}
}

// Defends the streaming retry path against ignoring endpoint waits: all
// pre-content 429/503 cases use the same fake-clock behavior as plain calls.
func TestLLMClient_Stream_RetryAfterWait(t *testing.T) {
	now := time.Date(2026, time.December, 15, 12, 0, 0, 0, time.UTC)
	for _, tc := range retryAfterWaitCases(now) {
		t.Run(tc.name, func(t *testing.T) {
			runRetryAfterWaitCase(t, true, tc, now)
		})
	}
}

// Defends the streaming path against sending an unaffordable retry: excessive
// waits stop before sleep, preserving APIError and any context deadline cause.
func TestLLMClient_Stream_RetryAfterStopsRetries(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	t.Run("over cap delta", func(t *testing.T) {
		runRetryAfterStopCase(t, true, "31", 0, now)
	})
	t.Run("over cap HTTP date", func(t *testing.T) {
		runRetryAfterStopCase(t, true, now.Add(31*time.Second).Format(http.TimeFormat), 0, now)
	})
	t.Run("over cap long delta", func(t *testing.T) {
		runRetryAfterStopCase(t, true, "200000000000000000000000000000", 0, now)
	})
	t.Run("no room for retry", func(t *testing.T) {
		runRetryAfterStopCase(t, true, "10", 10*time.Second, now)
	})
}

// Defends the streaming loop failing the same way the plain loop does: the
// final error names the status, the attempts and the last Retry-After.
func TestLLMClient_Stream_RetriesExhaustedError(t *testing.T) {
	for _, tc := range retriesExhaustedCases() {
		t.Run(tc.name, func(t *testing.T) {
			runRetriesExhaustedCase(t, true, tc)
		})
	}
}

// Defends the streaming loop naming the last Retry-After the same way the
// plain loop does when the final attempt is a connection reset.
func TestLLMClient_Stream_RetriesExhausted_RetryAfterThenReset(t *testing.T) {
	runRetryAfterThenResetCase(t, true)
}

func TestCompleteMessagesStreamReplyReturnsFinishReason(t *testing.T) {
	// Defends the SSE path handing back the last non-empty finish_reason. The
	// reason arrives on the final content chunk, so a reader that kept only
	// deltas reported a cut-off stream as a finished one.
	for _, tc := range finishReasonCases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				flusher := sseHandler(t, w)
				_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"part one "},"finish_reason":null}]}`+"\n\n")
				_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"part two"}`+tc.field+`}]}`+"\n\n")
				_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
				flusher.Flush()
			}))
			defer server.Close()

			client := NewLLMClient("test-key", server.URL, "test-model")
			reply, err := client.CompleteMessagesStreamReply(t.Context(), []Message{{Role: "user", Content: "hi"}}, 5*time.Second)
			if err != nil {
				t.Fatalf("CompleteMessagesStreamReply failed: %v", err)
			}
			if reply.Content != "part one part two" {
				t.Errorf("Content = %q, want %q", reply.Content, "part one part two")
			}
			if reply.FinishReason != tc.want {
				t.Errorf("FinishReason = %q, want %q", reply.FinishReason, tc.want)
			}
		})
	}
}

func TestCompleteMessagesStreamReplyKeepsLastNonEmptyFinishReason(t *testing.T) {
	// Defends "last non-empty": some providers send the reason on its own
	// chunk and then a usage-only chunk with no choices or a null reason. A
	// reader that overwrote on every chunk lost "length" to that trailer, and
	// a stream that ends without [DONE] must keep it too.
	for _, done := range []bool{true, false} {
		t.Run(fmt.Sprintf("done=%v", done), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				flusher := sseHandler(t, w)
				_, _ = fmt.Fprint(w, sseChunkBody("cut"))
				_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{},"finish_reason":"length"}]}`+"\n\n")
				_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{},"finish_reason":null}]}`+"\n\n")
				_, _ = fmt.Fprint(w, `data: {"choices":[],"usage":{"completion_tokens":5}}`+"\n\n")
				if done {
					_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
				}
				flusher.Flush()
			}))
			defer server.Close()

			client := NewLLMClient("test-key", server.URL, "test-model")
			reply, err := client.CompleteMessagesStreamReply(t.Context(), []Message{{Role: "user", Content: "hi"}}, 5*time.Second)
			if err != nil {
				t.Fatalf("CompleteMessagesStreamReply failed: %v", err)
			}
			if reply.Content != "cut" || reply.FinishReason != "length" {
				t.Errorf("reply = %+v, want content \"cut\" and reason \"length\"", reply)
			}
		})
	}
}

func TestCompleteMessagesStreamReplyPlainJSONFallbackReturnsFinishReason(t *testing.T) {
	// Defends the plain-JSON fallback: a gateway that ignores stream:true
	// answers with a whole completion, and its finish_reason must come back
	// exactly as it would on the plain path.
	for _, tc := range finishReasonCases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, plainReplyBody("non-streamed", tc.field))
			}))
			defer server.Close()

			client := NewLLMClient("test-key", server.URL, "test-model")
			reply, err := client.CompleteMessagesStreamReply(t.Context(), []Message{{Role: "user", Content: "hi"}}, 5*time.Second)
			if err != nil {
				t.Fatalf("CompleteMessagesStreamReply failed: %v", err)
			}
			if reply.Content != "non-streamed" {
				t.Errorf("Content = %q, want %q", reply.Content, "non-streamed")
			}
			if reply.FinishReason != tc.want {
				t.Errorf("FinishReason = %q, want %q", reply.FinishReason, tc.want)
			}
		})
	}
}

func TestCompleteMessagesStreamReplyReturnsUsage(t *testing.T) {
	// Defends the SSE path handing back the usage of the stream's trailing
	// usage chunk (sent with no choices, after the finish reason), and
	// reporting a stream without a complete usage as unreported, not zero.
	for _, tc := range usageCases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				flusher := sseHandler(t, w)
				_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"part one "},"finish_reason":null}],"usage":null}`+"\n\n")
				_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"part two"},"finish_reason":"stop"}],"usage":null}`+"\n\n")
				_, _ = fmt.Fprint(w, `data: {"choices":[]`+tc.field+`}`+"\n\n")
				_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
				flusher.Flush()
			}))
			defer server.Close()

			client := NewLLMClient("test-key", server.URL, "test-model")
			reply, err := client.CompleteMessagesStreamReply(t.Context(), []Message{{Role: "user", Content: "hi"}}, 5*time.Second)
			if err != nil {
				t.Fatalf("CompleteMessagesStreamReply failed: %v", err)
			}
			if reply.Content != "part one part two" || reply.FinishReason != "stop" {
				t.Errorf("reply = %+v, want content %q and reason %q", reply, "part one part two", "stop")
			}
			checkUsage(t, reply.Usage, tc.want)
		})
	}
}

func TestCompleteMessagesStreamReplyUsageWithoutDone(t *testing.T) {
	// Defends the usage surviving a stream that closes without [DONE]: that
	// path assembles the reply separately and could drop it.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher := sseHandler(t, w)
		_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"cut"},"finish_reason":"length"}],"usage":{"prompt_tokens":7,"completion_tokens":9}}`+"\n\n")
		flusher.Flush()
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	reply, err := client.CompleteMessagesStreamReply(t.Context(), []Message{{Role: "user", Content: "hi"}}, 5*time.Second)
	if err != nil {
		t.Fatalf("CompleteMessagesStreamReply failed: %v", err)
	}
	checkUsage(t, reply.Usage, &Usage{PromptTokens: 7, CompletionTokens: 9})
}

func TestCompleteMessagesStreamReplyPlainJSONFallbackReturnsUsage(t *testing.T) {
	// Defends a gateway that ignores stream:true and answers with a whole
	// completion: its usage must come back the same as on the plain path.
	for _, tc := range usageCases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, plainUsageBody("non-streamed", tc.field))
			}))
			defer server.Close()

			client := NewLLMClient("test-key", server.URL, "test-model")
			reply, err := client.CompleteMessagesStreamReply(t.Context(), []Message{{Role: "user", Content: "hi"}}, 5*time.Second)
			if err != nil {
				t.Fatalf("CompleteMessagesStreamReply failed: %v", err)
			}
			if reply.Content != "non-streamed" {
				t.Errorf("Content = %q, want %q", reply.Content, "non-streamed")
			}
			checkUsage(t, reply.Usage, tc.want)
		})
	}
}

func TestCompleteMessagesStreamReplyKeepsUsageAfterLaterChunks(t *testing.T) {
	// Defends a measured usage surviving the chunks after it: a provider that
	// sends usage before a final chunk with usage null or absent must not
	// have the counts it reported dropped to unreported.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher := sseHandler(t, w)
		_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":9}}`+"\n\n")
		_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{},"finish_reason":null}],"usage":null}`+"\n\n")
		_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{},"finish_reason":null}]}`+"\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer server.Close()

	client := NewLLMClient("test-key", server.URL, "test-model")
	reply, err := client.CompleteMessagesStreamReply(t.Context(), []Message{{Role: "user", Content: "hi"}}, 5*time.Second)
	if err != nil {
		t.Fatalf("CompleteMessagesStreamReply failed: %v", err)
	}
	checkUsage(t, reply.Usage, &Usage{PromptTokens: 7, CompletionTokens: 9})
}
