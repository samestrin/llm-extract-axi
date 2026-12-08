package fetch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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
			if got := hits.Load(); got != 1 {
				t.Errorf("cancelled %s request was retried: %d hits", tier, got)
			}
		})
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
	if got := proxyHits.Load(); got != 0 {
		t.Errorf("cancelled direct request escalated to proxy: %d hits", got)
	}
	if got := flareHits.Load(); got != 0 {
		t.Errorf("cancelled direct request escalated to FlareSolverr: %d hits", got)
	}
}

// Defends cancellation during backoff: the retry sleep observes the request
// context and the next attempt is never made after cancellation.
func TestFetchContextCancelInterruptsRetrySleep(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	sleeping := make(chan struct{})
	var sleepOnce sync.Once
	f := New(&Config{Timeout: 30, MaxRetries: 2})
	f.sleep = func(ctx context.Context, attempt int) error {
		sleepOnce.Do(func() { close(sleeping) })
		<-ctx.Done()
		return ctx.Err()
	}

	ctx, cancel := context.WithCancel(context.Background())
	resultC := make(chan *Result, 1)
	go func() { resultC <- f.FetchContext(ctx, srv.URL, ViaDirect) }()
	awaitCancelSignal(t, sleeping)
	cancel()
	res := awaitCancelResult(t, resultC)
	assertCancelledResult(t, res, TierDirect)
	if got := hits.Load(); got != 1 {
		t.Errorf("request retried after cancelled backoff: %d hits", got)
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
	select {
	case res := <-resultC:
		return res
	case <-time.After(cancelPatience):
		t.Fatal("cancelled fetch did not return within 5 seconds")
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
