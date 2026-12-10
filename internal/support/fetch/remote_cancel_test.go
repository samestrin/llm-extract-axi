package fetch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const cancelPatience = 5 * time.Second

// Defends cancellation on every tier: an in-flight request stops promptly with
// context.Canceled, no body, and no retry of the cancelled request.
func TestFetchContextCancelStopsTier(t *testing.T) {
	for _, tier := range []Tier{TierDirect, TierProxy, TierFlareSolverr} {
		t.Run(string(tier), func(t *testing.T) {
			srv, started, hits := slowCancelServer(t)
			cfg := &Config{Timeout: 30, MaxRetries: 2, UserAgent: "test-agent"}
			rawURL := srv.URL
			via := string(tier)
			switch tier {
			case TierProxy:
				cfg.ProxyURL = srv.URL
				rawURL = "http://target.invalid/"
			case TierFlareSolverr:
				cfg.FlareSolverrURL = srv.URL
				rawURL = "http://target.invalid/"
			}

			ctx, cancel := context.WithCancel(context.Background())
			resultC := make(chan *Result, 1)
			go func() { resultC <- New(cfg).FetchContext(ctx, rawURL, via) }()
			awaitCancelSignal(t, started)
			cancel()
			res := awaitCancelResult(t, resultC)
			assertCancelledResult(t, res, tier)
			if tier == TierFlareSolverr && strings.Count(res.Err.Error(), string(TierFlareSolverr)) != 1 {
				t.Errorf("in-flight FlareSolverr cancellation names the tier more than once: %v", res.Err)
			}
			if got := hits.Load(); got != 1 {
				t.Errorf("cancelled %s request was retried: %d hits", tier, got)
			}
		})
	}
}

// Defends forced HTTP tiers with retries disabled: their only attempt returns
// through doHTTP, bypassing the auto-ladder cancellation wrappers.
func TestFetchContextCancelForcedHTTPWithoutRetryNamesTier(t *testing.T) {
	for _, tier := range []Tier{TierDirect, TierProxy} {
		t.Run(string(tier), func(t *testing.T) {
			srv, started, hits := slowCancelServer(t)
			cfg := &Config{Timeout: 30, MaxRetries: 0}
			rawURL := srv.URL
			if tier == TierProxy {
				cfg.ProxyURL = srv.URL
				rawURL = "http://target.invalid/"
			}

			ctx, cancel := context.WithCancel(context.Background())
			resultC := make(chan *Result, 1)
			go func() { resultC <- New(cfg).FetchContext(ctx, rawURL, string(tier)) }()
			awaitCancelSignal(t, started)
			cancel()
			res := awaitCancelResult(t, resultC)
			assertCancelledResult(t, res, tier)
			assertCancelErrorNamesTier(t, res, tier)
			if got := hits.Load(); got != 1 {
				t.Errorf("cancelled %s request was retried: %d hits", tier, got)
			}
		})
	}
}

// Defends the final retry of a forced HTTP tier: cancellation must still name
// the tier when no retry sleep or auto-ladder boundary follows the attempt.
func TestFetchContextCancelForcedHTTPLastAttemptNamesTier(t *testing.T) {
	for _, tier := range []Tier{TierDirect, TierProxy} {
		t.Run(string(tier), func(t *testing.T) {
			started := make(chan struct{})
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if hits.Add(1) == 1 {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				close(started)
				<-r.Context().Done()
			}))
			t.Cleanup(srv.Close)
			cfg := &Config{Timeout: 30, MaxRetries: 1}
			rawURL := srv.URL
			if tier == TierProxy {
				cfg.ProxyURL = srv.URL
				rawURL = "http://target.invalid/"
			}

			ctx, cancel := context.WithCancel(context.Background())
			resultC := make(chan *Result, 1)
			go func() { resultC <- New(cfg).FetchContext(ctx, rawURL, string(tier)) }()
			awaitCancelSignal(t, started)
			cancel()
			res := awaitCancelResult(t, resultC)
			assertCancelledResult(t, res, tier)
			assertCancelErrorNamesTier(t, res, tier)
			if got := hits.Load(); got != 2 {
				t.Errorf("cancelled final %s attempt hit count = %d, want 2", tier, got)
			}
		})
	}
}

// Defends the in-flight FlareSolverr error wording: its existing tier name is
// not duplicated by the retry-loop cancellation handling.
func TestFetchContextCancelFlareSolverrInFlightNamesTierOnce(t *testing.T) {
	flare, started, _ := slowCancelServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	resultC := make(chan *Result, 1)
	go func() {
		resultC <- New(&Config{Timeout: 30, FlareSolverrURL: flare.URL}).FetchContext(ctx, "http://target.invalid/", ViaFlareSolverr)
	}()
	awaitCancelSignal(t, started)
	cancel()
	res := awaitCancelResult(t, resultC)
	assertCancelledResult(t, res, TierFlareSolverr)
	if !strings.HasPrefix(res.Err.Error(), "flaresolverr tier: unreachable: ") {
		t.Errorf("error = %q, want the tier-named FlareSolverr transport prefix", res.Err)
	}
	if got := strings.Count(res.Err.Error(), string(TierFlareSolverr)); got != 1 {
		t.Errorf("error names FlareSolverr %d times, want once: %v", got, res.Err)
	}
}

// Defends the ladder boundary: a cancelled direct request is terminal, never an
// IP-level failure that sends the same run to the proxy or FlareSolverr.
func TestFetchContextCancelDoesNotEscalate(t *testing.T) {
	direct, started, _ := slowCancelServer(t)
	var proxyHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		_, _ = w.Write([]byte("proxy"))
	}))
	defer proxy.Close()
	var flareHits atomic.Int32
	flare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flareHits.Add(1)
		_, _ = w.Write([]byte(`{"status":"ok","solution":{"status":200,"response":"flare"}}`))
	}))
	defer flare.Close()

	cfg := &Config{Timeout: 30, MaxRetries: 2, ProxyURL: proxy.URL, FlareSolverrURL: flare.URL}
	ctx, cancel := context.WithCancel(context.Background())
	resultC := make(chan *Result, 1)
	go func() { resultC <- New(cfg).FetchContext(ctx, direct.URL, ViaAuto) }()
	awaitCancelSignal(t, started)
	cancel()
	res := awaitCancelResult(t, resultC)
	assertCancelledResult(t, res, TierDirect)
	assertCancelErrorNamesTier(t, res, TierDirect)
	if got := proxyHits.Load(); got != 0 {
		t.Errorf("cancelled direct request escalated to proxy: %d hits", got)
	}
	if got := flareHits.Load(); got != 0 {
		t.Errorf("cancelled direct request escalated to FlareSolverr: %d hits", got)
	}
}

// Defends cancellation at the second tier: a cancelled proxy result is terminal
// and cannot fall through to FlareSolverr as another transport failure.
func TestFetchContextCancelAtProxyDoesNotEscalate(t *testing.T) {
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer direct.Close()
	proxy, started, _ := slowCancelServer(t)
	var flareHits atomic.Int32
	flare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flareHits.Add(1)
		_, _ = w.Write([]byte(`{"status":"ok","solution":{"status":200,"response":"flare"}}`))
	}))
	defer flare.Close()

	cfg := &Config{Timeout: 30, MaxRetries: 2, ProxyURL: proxy.URL, FlareSolverrURL: flare.URL}
	ctx, cancel := context.WithCancel(context.Background())
	resultC := make(chan *Result, 1)
	go func() { resultC <- New(cfg).FetchContext(ctx, direct.URL, ViaAuto) }()
	awaitCancelSignal(t, started)
	cancel()
	res := awaitCancelResult(t, resultC)
	assertCancelledResult(t, res, TierProxy)
	assertCancelErrorNamesTier(t, res, TierProxy)
	if got := flareHits.Load(); got != 0 {
		t.Errorf("cancelled proxy request escalated to FlareSolverr: %d hits", got)
	}
}

// Defends the production retry timer: cancellation during the first 500 ms
// backoff returns before that timer fires, and the next attempt is never made.
func TestFetchContextCancelInterruptsRetrySleep(t *testing.T) {
	var hits atomic.Int32
	responded := make(chan struct{})
	var respondOnce sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		respondOnce.Do(func() { close(responded) })
	}))
	defer srv.Close()
	f := New(&Config{Timeout: 30, MaxRetries: 2})

	ctx, cancel := context.WithCancel(context.Background())
	resultC := make(chan *Result, 1)
	go func() { resultC <- f.FetchContext(ctx, srv.URL, ViaDirect) }()
	awaitCancelSignal(t, responded)
	// Let the client consume the complete 500 response and enter its real sleep.
	time.Sleep(100 * time.Millisecond)
	cancel()
	res := awaitCancelResultWithin(t, resultC, 400*time.Millisecond)
	assertCancelledResult(t, res, TierDirect)
	assertCancelErrorNamesTier(t, res, TierDirect)
	if got := hits.Load(); got != 1 {
		t.Errorf("request retried after cancelled backoff: %d hits", got)
	}
}

// Defends FlareSolverr's backoff error path: a cancellation returned by the
// sleep is the final cause, not discarded before another render is attempted.
func TestFetchContextCancelInterruptsFlareSolverrRetrySleep(t *testing.T) {
	var hits atomic.Int32
	flare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"status":"ok","solution":{"status":200,"response":"ERR_NO_SUPPORTED_PROXIES"}}`))
	}))
	defer flare.Close()
	sleeping := make(chan struct{})
	var sleepOnce sync.Once
	sleepErr := fmt.Errorf("backoff stopped: %w", context.Canceled)
	f := New(&Config{Timeout: 30, MaxRetries: 2, FlareSolverrURL: flare.URL})
	f.sleep = func(ctx context.Context, attempt int) error {
		sleepOnce.Do(func() { close(sleeping) })
		<-ctx.Done()
		return sleepErr
	}

	ctx, cancel := context.WithCancel(context.Background())
	resultC := make(chan *Result, 1)
	go func() { resultC <- f.FetchContext(ctx, "http://target.invalid/", ViaFlareSolverr) }()
	awaitCancelSignal(t, sleeping)
	cancel()
	res := awaitCancelResult(t, resultC)
	assertCancelledResult(t, res, TierFlareSolverr)
	assertCancelErrorNamesTier(t, res, TierFlareSolverr)
	if !errors.Is(res.Err, sleepErr) {
		t.Errorf("backoff error was discarded: %v", res.Err)
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("render retried after cancelled backoff: %d hits", got)
	}
}

// Defends pre-cancelled calls: no request is sent and the result preserves the
// selected tier as well as the caller's cancellation cause.
func TestFetchContextPreCancelledDoesNotSendRequest(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := New(&Config{Timeout: 30}).FetchContext(ctx, srv.URL, ViaDirect)
	assertCancelledResult(t, res, TierDirect)
	if got := hits.Load(); got != 0 {
		t.Errorf("pre-cancelled context sent %d requests", got)
	}
}

func assertCancelErrorNamesTier(t *testing.T, res *Result, tier Tier) {
	t.Helper()
	if prefix := string(tier) + " tier: "; !strings.HasPrefix(res.Err.Error(), prefix) {
		t.Errorf("error = %q, want prefix %q", res.Err, prefix)
	}
}

func slowCancelServer(t *testing.T) (*httptest.Server, <-chan struct{}, *atomic.Int32) {
	t.Helper()
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		startOnce.Do(func() { close(started) })
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() {
		close(release)
		srv.CloseClientConnections()
		srv.Close()
	})
	return srv, started, &hits
}

func awaitCancelSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(cancelPatience):
		t.Fatal("request did not reach the cancellation point within 5 seconds")
	}
}

func awaitCancelResult(t *testing.T, resultC <-chan *Result) *Result {
	t.Helper()
	return awaitCancelResultWithin(t, resultC, cancelPatience)
}

func awaitCancelResultWithin(t *testing.T, resultC <-chan *Result, patience time.Duration) *Result {
	t.Helper()
	select {
	case res := <-resultC:
		return res
	case <-time.After(patience):
		t.Fatalf("cancelled fetch did not return within %s", patience)
		return nil
	}
}

func assertCancelledResult(t *testing.T, res *Result, tier Tier) {
	t.Helper()
	if res == nil {
		t.Fatal("cancelled fetch returned a nil result")
	}
	if !errors.Is(res.Err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", res.Err)
	}
	if res.Body != nil || res.Bytes != 0 {
		t.Errorf("cancelled fetch carried a body: bytes=%d len=%d", res.Bytes, len(res.Body))
	}
	if res.Tier != tier {
		t.Errorf("tier = %q, want %q", res.Tier, tier)
	}
}
