package fetch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// These tests port llm-tools' FlareSolverr behaviour (main at 7802edf,
// including the 7802edf fix) and add the llm-extract honesty rules: a render
// over the cap is an error, never a truncated success.

// capturingFlareStub records the decoded request payload it receives.
func capturingFlareStub(t *testing.T, got *flareRequest) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok","message":"","solution":{"url":"https://target/","status":200,"response":"OK"}}`)
	}))
}

// Defends the 7802edf fix: when a proxy is configured, the FlareSolverr
// render must egress through it, and Chrome rejects credentials inside a
// proxy URL (ERR_NO_SUPPORTED_PROXIES), so they must travel in FlareSolverr's
// separate username/password fields.
func TestFlareSolverrUsesProxyWhenConfigured(t *testing.T) {
	var got flareRequest
	flare := capturingFlareStub(t, &got)
	defer flare.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = flare.URL
	cfg.ProxyURL = "http://user:pass@proxy:80"
	New(cfg).Fetch("https://target/", ViaFlareSolverr)

	if got.Proxy == nil {
		t.Fatal("expected proxy in FlareSolverr payload, got none")
	}
	if got.Proxy.URL != "http://proxy:80" {
		t.Errorf("proxy url = %q, want %q", got.Proxy.URL, "http://proxy:80")
	}
	if got.Proxy.Username != "user" || got.Proxy.Password != "pass" {
		t.Errorf("proxy credentials = %q/%q, want user/pass", got.Proxy.Username, got.Proxy.Password)
	}
}

// Defends the credential split: a proxy without credentials keeps its URL and
// sends no credential fields.
func TestFlareSolverrProxyWithoutCredentials(t *testing.T) {
	var got flareRequest
	flare := capturingFlareStub(t, &got)
	defer flare.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = flare.URL
	cfg.FlareSolverrProxyURL = "http://relay:8899"
	New(cfg).Fetch("https://target/", ViaFlareSolverr)

	if got.Proxy == nil || got.Proxy.URL != "http://relay:8899" {
		t.Fatalf("proxy = %+v, want url http://relay:8899", got.Proxy)
	}
	if got.Proxy.Username != "" || got.Proxy.Password != "" {
		t.Errorf("expected no credentials, got %q/%q", got.Proxy.Username, got.Proxy.Password)
	}
}

// Defends the credential split on a schemeless proxy (user:pass@host:port):
// treated as http and split the same way.
func TestFlareSolverrSchemelessProxyCredentials(t *testing.T) {
	var got flareRequest
	flare := capturingFlareStub(t, &got)
	defer flare.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = flare.URL
	cfg.ProxyURL = "user:p%40ss@proxy:80"
	New(cfg).Fetch("https://target/", ViaFlareSolverr)

	if got.Proxy == nil || got.Proxy.URL != "http://proxy:80" {
		t.Fatalf("proxy = %+v, want url http://proxy:80", got.Proxy)
	}
	if got.Proxy.Username != "user" || got.Proxy.Password != "p@ss" {
		t.Errorf("proxy credentials = %q/%q, want user/p@ss", got.Proxy.Username, got.Proxy.Password)
	}
}

// Defends the opt-out: --flaresolverr-no-proxy keeps the render direct even
// with a proxy configured.
func TestFlareSolverrNoProxyOptOut(t *testing.T) {
	var got flareRequest
	flare := capturingFlareStub(t, &got)
	defer flare.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = flare.URL
	cfg.ProxyURL = "http://user:pass@proxy:80"
	cfg.FlareSolverrNoProxy = true
	New(cfg).Fetch("https://target/", ViaFlareSolverr)

	if got.Proxy != nil {
		t.Errorf("expected no proxy in payload (opt-out), got %q", got.Proxy.URL)
	}
}

// Defends the payload shape: with no proxy configured the request carries no
// proxy field at all.
func TestFlareSolverrNoProxyWhenUnset(t *testing.T) {
	var got flareRequest
	flare := capturingFlareStub(t, &got)
	defer flare.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = flare.URL
	New(cfg).Fetch("https://target/", ViaFlareSolverr)

	if got.Proxy != nil {
		t.Errorf("expected no proxy field, got %q", got.Proxy.URL)
	}
}

// Defends the dedicated render proxy's precedence over the shared proxy,
// while the shared proxy still serves the direct tier.
func TestFlareSolverrProxyPreference(t *testing.T) {
	var got flareRequest
	flare := capturingFlareStub(t, &got)
	defer flare.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = flare.URL
	cfg.ProxyURL = "http://user:pass@shared:80"
	cfg.FlareSolverrProxyURL = "http://relay:8080"
	New(cfg).Fetch("https://target/", ViaFlareSolverr)

	if got.Proxy == nil || got.Proxy.URL != "http://relay:8080" {
		t.Errorf("render proxy = %v, want the dedicated relay", got.Proxy)
	}
}

// Defends the opt-out's precedence: FlareSolverrNoProxy overrides even a
// dedicated FlareSolverr proxy.
func TestFlareSolverrNoProxyOverridesDedicated(t *testing.T) {
	var got flareRequest
	flare := capturingFlareStub(t, &got)
	defer flare.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = flare.URL
	cfg.FlareSolverrProxyURL = "http://relay:8080"
	cfg.FlareSolverrNoProxy = true
	New(cfg).Fetch("https://target/", ViaFlareSolverr)

	if got.Proxy != nil {
		t.Errorf("expected no render proxy (opt-out), got %q", got.Proxy.URL)
	}
}

// Defends the 7802edf guard: an unparseable proxy URL passes through
// unchanged with no credentials. url.Parse returns a nil *url.URL on error,
// so without the err guard this panics on parsed.User instead of handing
// FlareSolverr the raw URL.
func TestNewFlareProxyUnparseableURL(t *testing.T) {
	for _, raw := range []string{"http://%zz", "http://user:pass@%zz"} {
		got := newFlareProxy(raw)
		if got.URL != raw || got.Username != "" || got.Password != "" {
			t.Errorf("newFlareProxy(%q) = %+v, want raw URL and no credentials", raw, got)
		}
	}
}

// Defends the render retry: a failed render (a Chrome proxy error page) is
// retried within the tier, and the next good render wins.
func TestFlareSolverrRetriesFailedRender(t *testing.T) {
	calls := 0
	flare := flareSeqStub(t, []string{
		"<html><body>ERR_NO_SUPPORTED_PROXIES</body></html>",
		"<html><body>REAL CONTENT</body></html>",
	}, &calls)
	defer flare.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = flare.URL
	cfg.MaxRetries = 2
	res := New(cfg).Fetch("https://target/", ViaFlareSolverr)

	if calls != 2 {
		t.Errorf("flaresolverr called %d times, want 2 (1 failed + 1 good)", calls)
	}
	if res.Err != nil || string(res.Body) != "<html><body>REAL CONTENT</body></html>" {
		t.Errorf("got err=%v body %q, want the good render", res.Err, res.Body)
	}
}

// Defends Fetch's existing FlareSolverr retry behaviour: its per-attempt
// client timeout also wraps context.DeadlineExceeded, but the background caller
// context is still live, so the next render attempt must run.
func TestFlareSolverrClientTimeoutRetries(t *testing.T) {
	var hits atomic.Int32
	flare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			select {
			case <-time.After(32 * time.Second):
			case <-r.Context().Done():
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"status":"ok","message":"","solution":{"url":"https://target/","status":200,"response":"RETRY-OK"}}`)
	}))
	defer flare.Close()

	cfg := ladderConfig()
	cfg.Timeout = 1
	cfg.MaxRetries = 1
	cfg.FlareSolverrURL = flare.URL
	f := New(cfg)
	f.sleep = func(context.Context, int) error { return nil }
	res := f.Fetch("https://target/", ViaFlareSolverr)
	if res.Err != nil || string(res.Body) != "RETRY-OK" {
		t.Fatalf("FlareSolverr client timeout was not retried: %+v", res)
	}
	if got := hits.Load(); got != 2 {
		t.Errorf("FlareSolverr hits = %d, want 2", got)
	}
}

// Defends the exhausted render retries: the last result is returned, still
// carrying the failed render as an error, never as a success body.
func TestFlareSolverrRetryExhausted(t *testing.T) {
	calls := 0
	flare := flareSeqStub(t, []string{"<html>blocked by network security</html>"}, &calls)
	defer flare.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = flare.URL
	cfg.MaxRetries = 1
	res := New(cfg).Fetch("https://target/", ViaFlareSolverr)

	if calls != 2 {
		t.Errorf("flaresolverr called %d times, want 2 (initial + 1 retry)", calls)
	}
	if res.Err == nil {
		t.Errorf("a render that is still a block page is an error, not a success body")
	}
}

// Defends no wasted renders: a good render on the first try is not retried.
func TestFlareSolverrNoRetryOnSuccess(t *testing.T) {
	calls := 0
	flare := flareSeqStub(t, []string{"<html>fine</html>"}, &calls)
	defer flare.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = flare.URL
	cfg.MaxRetries = 3
	New(cfg).Fetch("https://target/", ViaFlareSolverr)

	if calls != 1 {
		t.Errorf("flaresolverr called %d times, want 1", calls)
	}
}

// Defends the honesty rule on the render path: a FlareSolverr "ok" whose
// status is not 2xx is an error, exactly as the same page would be on the
// direct tier, never a success envelope carrying a 404.
func TestFlareSolverrRenderedNon2xxIsError(t *testing.T) {
	flare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"status":"ok","message":"","solution":{"url":%q,"status":404,"response":"not found"}}`, "https://target/")
	}))
	defer flare.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = flare.URL
	res := New(cfg).Fetch("https://target/", ViaFlareSolverr)

	if res.Err == nil || !strings.Contains(res.Err.Error(), "404") {
		t.Fatalf("rendered 404 reported success: %+v", res)
	}
	if res.Body != nil || res.Bytes != 0 {
		t.Errorf("failed render carries a body: %+v", res)
	}
}

// Defends the size cap on the render path: a rendered body over the cap is
// an ErrTooLarge error that names the cap and carries no body, never a
// truncated success — the same rule as the direct tier.
func TestFlareSolverrRenderOverCapIsError(t *testing.T) {
	flare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"status":"ok","message":"","solution":{"url":%q,"status":200,"response":%q}}`, "https://target/", strings.Repeat("x", 300))
	}))
	defer flare.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = flare.URL
	cfg.MaxBodyBytes = 100
	res := New(cfg).Fetch("https://target/", ViaFlareSolverr)

	if !errors.Is(res.Err, ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v", res.Err)
	}
	if !strings.Contains(res.Err.Error(), "100") {
		t.Errorf("error does not name the cap: %v", res.Err)
	}
	if res.Body != nil || res.Bytes != 0 {
		t.Errorf("over-cap render carries a body: %+v", res)
	}
}

// Defends the flare endpoint error wording: an unreachable endpoint is an
// error naming flaresolverr, so the caller can tell a renderer failure from
// a page failure.
func TestFlareSolverrUnreachableIsError(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = deadURL
	res := New(cfg).Fetch("https://target/", ViaFlareSolverr)

	if res.Err == nil || !strings.Contains(res.Err.Error(), "flaresolverr tier: unreachable") {
		t.Fatalf("want an unreachable error, got %v", res.Err)
	}
}

// Defends the malformed-response path: a FlareSolverr that answers
// non-JSON is an error, not an empty success.
func TestFlareSolverrBadResponseIsError(t *testing.T) {
	flare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "not json")
	}))
	defer flare.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = flare.URL
	res := New(cfg).Fetch("https://target/", ViaFlareSolverr)

	if res.Err == nil || !strings.Contains(res.Err.Error(), "bad response") {
		t.Fatalf("want a bad-response error, got %v", res.Err)
	}
}

// Defends the FlareSolverr status error path: a non-ok status reports the
// message FlareSolverr sent.
func TestFlareSolverrErrorStatusIsError(t *testing.T) {
	flare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"status":"error","message":"unresolvable URL"}`)
	}))
	defer flare.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = flare.URL
	res := New(cfg).Fetch("https://target/", ViaFlareSolverr)

	if res.Err == nil || !strings.Contains(res.Err.Error(), "unresolvable URL") {
		t.Fatalf("want the flaresolverr message, got %v", res.Err)
	}
}

// Defends the request-build path: an unbuildable endpoint URL (control
// characters) is an error, not a panic or a silent direct fetch.
func TestFlareSolverrBadEndpointIsError(t *testing.T) {
	cfg := ladderConfig()
	cfg.FlareSolverrURL = "http://[::1"
	res := New(cfg).Fetch("https://target/", ViaFlareSolverr)

	if res.Err == nil || !strings.Contains(res.Err.Error(), "request build failed") {
		t.Fatalf("want a build error, got %v", res.Err)
	}
}

// Defends the request payload: the endpoint is the v1 API, the timeout is
// milliseconds, and the command is request.get.
func TestFlareSolverrRequestShape(t *testing.T) {
	var gotPath string
	var gotBody flareRequest
	flare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"status":"ok","message":"","solution":{"url":%q,"status":200,"response":"OK"}}`, "https://target/")
	}))
	defer flare.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = flare.URL
	cfg.Timeout = 7
	New(cfg).Fetch("https://target/", ViaFlareSolverr)

	if gotPath != "/v1" {
		t.Errorf("endpoint path = %q, want /v1", gotPath)
	}
	if gotBody.Cmd != "request.get" || gotBody.URL != "https://target/" || gotBody.MaxTimeout != 7000 {
		t.Errorf("bad request payload: %+v", gotBody)
	}
}
