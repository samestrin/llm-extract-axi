// Package llmapi provides an OpenAI-compatible API client with retry logic,
// system message support, and concurrent request handling.
package llmapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"time"
)

// LLMClient is an OpenAI-compatible API client with retry support.
type LLMClient struct {
	APIKey     string
	BaseURL    string
	Model      string
	HTTPClient *http.Client

	// Generation parameters
	Temperature float64 // Temperature for generation (default: 0.7)

	// Retry configuration
	MaxRetries   int
	RetryDelay   time.Duration
	RetryBackoff float64 // Multiplier for exponential backoff

	now   func() time.Time
	sleep func(context.Context, time.Duration) error
}

// NewLLMClient creates a new LLM client with the given configuration.
func NewLLMClient(apiKey, baseURL, model string) *LLMClient {
	return &LLMClient{
		APIKey:  apiKey,
		BaseURL: baseURL,
		Model:   model,
		HTTPClient: &http.Client{
			Timeout: 120 * time.Second,
		},
		Temperature:  0.7,
		MaxRetries:   3,
		RetryDelay:   2 * time.Second,
		RetryBackoff: 2.0,
	}
}

// NewLLMClientFromConfig creates a new LLM client from APIConfig.
func NewLLMClientFromConfig(config *APIConfig) *LLMClient {
	return NewLLMClient(config.APIKey, config.BaseURL, config.Model)
}

// Message represents a chat message.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ChatRequest represents a chat completion request.
type ChatRequest struct {
	Model       string    `json:"model"`
	Messages    []Message `json:"messages"`
	Temperature float64   `json:"temperature,omitempty"`
	MaxTokens   int       `json:"max_tokens,omitempty"`
	Stream      bool      `json:"stream,omitempty"`
	// ResponseFormat asks an OpenAI-compatible endpoint for structured
	// output. Nil sends no field, so an endpoint that does not know it is
	// never sent one.
	ResponseFormat *ResponseFormat `json:"response_format,omitempty"`
}

// ResponseFormat is the OpenAI-compatible response_format request field.
type ResponseFormat struct {
	Type       string          `json:"type"`
	JSONSchema *JSONSchemaSpec `json:"json_schema,omitempty"`
}

// JSONSchemaSpec names a JSON Schema the answer must follow.
type JSONSchemaSpec struct {
	Name   string          `json:"name"`
	Schema json.RawMessage `json:"schema"`
}

// JSONSchemaFormat is the response_format of type json_schema for schema.
func JSONSchemaFormat(name string, schema json.RawMessage) *ResponseFormat {
	return &ResponseFormat{Type: "json_schema", JSONSchema: &JSONSchemaSpec{Name: name, Schema: schema}}
}

// Choice represents a response choice.
type Choice struct {
	Index        int     `json:"index"`
	Message      Message `json:"message"`
	FinishReason string  `json:"finish_reason"`
}

// reply is the choice's content and finish reason.
func (ch Choice) reply() Reply {
	return Reply{Content: ch.Message.Content, FinishReason: ch.FinishReason}
}

// ChatResponse represents a chat completion response.
type ChatResponse struct {
	ID      string   `json:"id"`
	Object  string   `json:"object"`
	Created int64    `json:"created"`
	Model   string   `json:"model"`
	Choices []Choice `json:"choices"`
	// Usage is the usage member as the endpoint sent it, read by parseUsage.
	// It stays raw so a shape the client does not expect cannot fail a reply
	// the run was already billed for.
	Usage json.RawMessage `json:"usage"`
}

// parseUsage is the usage in raw, or nil when it does not hold both counts:
// a count missing, null or unreadable decoded as zero would understate the
// cost.
func parseUsage(raw json.RawMessage) *Usage {
	var counts struct {
		PromptTokens     json.RawMessage `json:"prompt_tokens"`
		CompletionTokens json.RawMessage `json:"completion_tokens"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &counts) != nil {
		return nil
	}
	prompt, ok := parseCount(counts.PromptTokens)
	if !ok {
		return nil
	}
	completion, ok := parseCount(counts.CompletionTokens)
	if !ok {
		return nil
	}
	return &Usage{PromptTokens: prompt, CompletionTokens: completion}
}

// parseCount reads a token count sent as a whole non-negative number, or as a
// string holding one. ok is false for anything else, null and absent included.
func parseCount(raw json.RawMessage) (count int, ok bool) {
	var n json.Number
	if len(raw) == 0 || string(raw) == "null" || json.Unmarshal(raw, &n) != nil {
		return 0, false
	}
	f, err := n.Float64()
	if err != nil || f < 0 || f != math.Trunc(f) || f > math.MaxInt32 {
		return 0, false
	}
	return int(f), true
}

// reply is the first choice's content and finish reason, with the usage.
func (r ChatResponse) reply() Reply {
	reply := r.Choices[0].reply()
	reply.Usage = parseUsage(r.Usage)
	return reply
}

// APIError represents an API error response.
type APIError struct {
	ErrorInfo struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    string `json:"code"`
	} `json:"error"`
	StatusCode int    `json:"-"` // HTTP status code
	RetryAfter string `json:"-"` // Retry-After response header
}

// Complete sends a chat completion request and returns the response content.
// This is a convenience method that uses only a user message.
func (c *LLMClient) Complete(prompt string, timeout time.Duration) (string, error) {
	return c.CompleteWithSystem("", prompt, timeout)
}

// CompleteWithSystem sends a chat completion request with both system and user messages.
func (c *LLMClient) CompleteWithSystem(systemPrompt, userPrompt string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return c.CompleteWithContext(ctx, systemPrompt, userPrompt)
}

// CompleteWithContext sends a chat completion request using the provided context.
func (c *LLMClient) CompleteWithContext(ctx context.Context, systemPrompt, userPrompt string) (string, error) {
	// Build messages
	var messages []Message
	if systemPrompt != "" {
		messages = append(messages, Message{Role: "system", Content: systemPrompt})
	}
	messages = append(messages, Message{Role: "user", Content: userPrompt})

	return c.CompleteMessages(ctx, messages)
}

// CompleteMessages sends a chat completion request with custom messages.
func (c *LLMClient) CompleteMessages(ctx context.Context, messages []Message) (string, error) {
	return c.CompleteMessagesWithFormat(ctx, messages, nil)
}

// CompleteMessagesWithFormat sends a chat completion request with custom
// messages and, when format is not nil, a response_format.
func (c *LLMClient) CompleteMessagesWithFormat(ctx context.Context, messages []Message, format *ResponseFormat) (string, error) {
	reply, err := c.CompleteMessagesReply(ctx, messages, format)
	return reply.Content, err
}

// Reply is a model's answer and the finish_reason the endpoint gave for it.
// FinishReason "length" means the model stopped at its output limit, so
// Content is cut off; an endpoint that sends no reason leaves it empty. Usage
// is the reply's token counts, nil when the endpoint did not report both.
type Reply struct {
	Content      string
	FinishReason string
	Usage        *Usage
}

// Usage is the token counts an endpoint reported for one reply. An explicit
// zero is a measured zero.
type Usage struct {
	PromptTokens     int
	CompletionTokens int
}

// CompleteMessagesReply is CompleteMessagesWithFormat returning the reply's
// finish reason beside its content.
func (c *LLMClient) CompleteMessagesReply(ctx context.Context, messages []Message, format *ResponseFormat) (Reply, error) {
	req := ChatRequest{
		Model:          c.Model,
		Messages:       messages,
		Temperature:    c.Temperature,
		ResponseFormat: format,
	}

	return c.doRequestWithRetry(ctx, req)
}

// doRequestWithRetry executes the API request with retry logic for transient errors.
func (c *LLMClient) doRequestWithRetry(ctx context.Context, req ChatRequest) (Reply, error) {
	var lastErr error
	var lastRetryAfter string

	for attempt := 0; attempt <= c.MaxRetries; attempt++ {
		result, err := c.doRequest(ctx, req)
		if err == nil {
			return result, nil
		}

		var apiErr *APIError
		var badReply *badReplyError
		if errors.As(err, &apiErr) {
			if !isRetryable(apiErr.StatusCode) {
				return Reply{}, err
			}
		} else if errors.As(err, &badReply) {
			// A 200 reply that cannot be read is the endpoint's answer, not a
			// network fault: re-sending bills the same broken reply again.
			return Reply{}, err
		} else {
			// A timed-out attempt is never retried: for a given prompt the timeout
			// is deterministic, and re-sending forces the backend to repeat the
			// entire prefill for zero benefit.
			if isTimeoutErr(err) {
				return Reply{}, err
			}
			// Other network errors (connection refused/reset, DNS) are retryable.
		}

		lastErr = err
		if apiErr != nil && apiErr.RetryAfter != "" {
			lastRetryAfter = apiErr.RetryAfter
		}
		if attempt == c.MaxRetries {
			break
		}
		if waitErr := c.waitForRetry(ctx, attempt, err); waitErr != nil {
			return Reply{}, waitErr
		}
	}

	return Reply{}, retriesExhaustedErr(c.MaxRetries+1, lastErr, lastRetryAfter)
}

const maxRetryAfter = 30 * time.Second

// waitForRetry applies Retry-After to 429/503 responses and otherwise retains
// the exponential fallback shared by plain and streaming requests.
func (c *LLMClient) waitForRetry(ctx context.Context, attempt int, requestErr error) error {
	delay := time.Duration(float64(c.RetryDelay) * math.Pow(c.RetryBackoff, float64(attempt)))

	var apiErr *APIError
	if errors.As(requestErr, &apiErr) &&
		(apiErr.StatusCode == http.StatusTooManyRequests || apiErr.StatusCode == http.StatusServiceUnavailable) &&
		apiErr.RetryAfter != "" {
		now := time.Now()
		if c.now != nil {
			now = c.now()
		}

		seconds := 0
		deltaSeconds := true
		for i := 0; i < len(apiErr.RetryAfter); i++ {
			digit := apiErr.RetryAfter[i]
			if digit < '0' || digit > '9' {
				deltaSeconds = false
				break
			}
			if seconds <= int(maxRetryAfter/time.Second) {
				seconds = seconds*10 + int(digit-'0')
			}
		}

		useRetryAfter := false
		if deltaSeconds {
			if seconds > int(maxRetryAfter/time.Second) {
				return fmt.Errorf("cannot honor Retry-After %q for status %d: wait exceeds 30s cap: %w", apiErr.RetryAfter, apiErr.StatusCode, requestErr)
			}
			delay = time.Duration(seconds) * time.Second
			useRetryAfter = true
		} else if retryAt, err := http.ParseTime(apiErr.RetryAfter); err == nil {
			if retryDelay := retryAt.Sub(now); retryDelay > 0 {
				if retryDelay > maxRetryAfter {
					return fmt.Errorf("cannot honor Retry-After %q for status %d: wait exceeds 30s cap: %w", apiErr.RetryAfter, apiErr.StatusCode, requestErr)
				}
				delay = retryDelay
				useRetryAfter = true
			}
		}

		if useRetryAfter {
			cause := ctx.Err()
			if deadline, ok := ctx.Deadline(); cause == nil && ok && delay >= deadline.Sub(now) {
				cause = context.DeadlineExceeded
			}
			if cause != nil {
				return fmt.Errorf("cannot honor Retry-After %q for status %d within the context deadline with room for retry: %w; %w", apiErr.RetryAfter, apiErr.StatusCode, requestErr, cause)
			}
		}
	}

	if c.sleep != nil {
		return c.sleep(ctx, delay)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// isTimeoutErr reports whether err is a timeout or cancellation: the
// context deadline, an explicit cancel, or a net.Error timeout (which is
// how http.Client.Timeout surfaces).
func isTimeoutErr(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// isRetryable returns true if the HTTP status code indicates a retryable error.
func isRetryable(statusCode int) bool {
	switch statusCode {
	case http.StatusTooManyRequests, // 429
		http.StatusInternalServerError, // 500
		http.StatusBadGateway,          // 502
		http.StatusServiceUnavailable,  // 503
		http.StatusGatewayTimeout:      // 504
		return true
	default:
		return false
	}
}

// doRequest executes a single API request.
func (c *LLMClient) doRequest(ctx context.Context, req ChatRequest) (Reply, error) {
	reqBody, err := json.Marshal(req)
	if err != nil {
		return Reply{}, fmt.Errorf("failed to marshal request: %w", err)
	}

	// Create HTTP request
	url := c.BaseURL + "/chat/completions"
	httpReq, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(reqBody))
	if err != nil {
		return Reply{}, fmt.Errorf("failed to create request: %w", redactErr(err))
	}

	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+c.APIKey)

	// Send request
	resp, err := c.HTTPClient.Do(httpReq)
	if err != nil {
		return Reply{}, fmt.Errorf("request failed: %w", redactErr(err))
	}
	defer func() { _ = resp.Body.Close() }()

	// Read response body
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return Reply{}, fmt.Errorf("failed to read response: %w", err)
	}

	// Check for HTTP errors
	if resp.StatusCode != http.StatusOK {
		return Reply{}, newAPIError(resp.StatusCode, body, resp.Header.Get("Retry-After"))
	}

	// Parse response
	var chatResp ChatResponse
	if err := json.Unmarshal(body, &chatResp); err != nil {
		return Reply{}, &badReplyError{fmt.Errorf("failed to parse response: %w", err)}
	}

	// Extract content
	if len(chatResp.Choices) == 0 {
		return Reply{}, &badReplyError{errors.New("no choices in response")}
	}

	return chatResp.reply(), nil
}

// badReplyError marks a 200 reply that cannot be parsed, has no choices, or is
// a stream with no content. The plain retry loop fails it at once; the streaming
// loop does too, unless no bytes arrived. It renders and unwraps to the error it
// holds.
type badReplyError struct{ err error }

func (e *badReplyError) Error() string { return e.err.Error() }

func (e *badReplyError) Unwrap() error { return e.err }

// IsBadReply reports whether err came from a 200 response the endpoint answered
// with but the client could not use. It is a reply, not a transport failure.
func IsBadReply(err error) bool {
	var badReply *badReplyError
	return errors.As(err, &badReply)
}

// newAPIError builds the error for a non-200 response body. It returns the
// populated *APIError itself, not a fmt.Errorf wrap around it: wrapping
// doubled the text, because %w renders the APIError's own Error() (which
// already carries the status and message) after the outer message that repeats
// them. Returning the pointer keeps errors.As finding the *APIError while
// Error() renders the status and message exactly once.
func newAPIError(statusCode int, body []byte, retryAfter string) error {
	apiErr := &APIError{StatusCode: statusCode, RetryAfter: retryAfter}
	if json.Unmarshal(body, apiErr) == nil && apiErr.ErrorInfo.Message != "" {
		return apiErr
	}
	apiErr.ErrorInfo.Message = fmt.Sprintf("status %d", statusCode)
	return apiErr
}

// Error implements the error interface for APIError.
func (e *APIError) Error() string {
	return fmt.Sprintf("API error (%d): %s", e.StatusCode, e.ErrorInfo.Message)
}

// retriesExhaustedErr is the error for a call that used every retry. It names
// how many requests were sent, the final status and the last Retry-After the
// endpoint gave on any attempt (omitted when it gave none), and wraps lastErr
// so errors.As still finds the *APIError. A final transport error has no
// status, but an earlier attempt's Retry-After is still named.
func retriesExhaustedErr(attempts int, lastErr error, lastRetryAfter string) error {
	var apiErr *APIError
	if !errors.As(lastErr, &apiErr) {
		if lastRetryAfter == "" {
			return fmt.Errorf("max retries exceeded after %d attempts: %w", attempts, lastErr)
		}
		return fmt.Errorf("max retries exceeded after %d attempts (last Retry-After %q): %w", attempts, lastRetryAfter, lastErr)
	}
	if lastRetryAfter == "" {
		return fmt.Errorf("max retries exceeded after %d attempts (status %d): %w", attempts, apiErr.StatusCode, lastErr)
	}
	return fmt.Errorf("max retries exceeded after %d attempts (status %d, last Retry-After %q): %w", attempts, apiErr.StatusCode, lastRetryAfter, lastErr)
}
