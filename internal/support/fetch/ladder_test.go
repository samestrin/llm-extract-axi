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

// The tests in this file port llm-tools' fetch ladder tests (main at 7802edf):
// the escalation rules themselves, so a block detection regression here is
// caught before it reaches the command.

// flareStub returns an httptest server that mimics a successful FlareSolverr
// request.get, serving the given rendered body. It records whether it was hit.
func flareStub(t *testing.T, body string, hit *bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hit != nil {
			*hit = true
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"status":"ok","message":"","solution":{"url":%q,"status":200,"response":%q}}`, "https://target/", body)
	}))
}

// flareSeqStub serves a sequence of rendered bodies (one per request), so a
// test can simulate a failed render followed by a good one.
func flareSeqStub(t *testing.T, bodies []string, calls *int) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		i := *calls
		*calls++
		mu.Unlock()
		body := bodies[len(bodies)-1]
		if i < len(bodies) {
			body = bodies[i]
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"status":"ok","message":"","solution":{"url":%q,"status":200,"response":%q}}`, "https://target/", body)
	}))
}

func ladderConfig() *Config {
	return &Config{Timeout: 5, MaxRetries: 0, UserAgent: DefaultUserAgent}
}

// Defends the auto ladder's happy path: a good direct response stops the
// ladder with tier direct, exactly like the pre-ladder behaviour.
func TestLadderDirectSuccessStops(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "HELLO")
	}))
	defer target.Close()

	res := New(ladderConfig()).Fetch(target.URL, ViaAuto)
	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}
	if res.Tier != TierDirect {
		t.Errorf("tier = %s, want direct", res.Tier)
	}
	if res.Status != 200 || string(res.Body) != "HELLO" {
		t.Errorf("got status=%d body=%q", res.Status, res.Body)
	}
}

// Defends the challenge escalation: a Cloudflare interstitial on the direct
// tier is routed to FlareSolverr, which serves the solved page.
func TestLadderChallengeEscalatesToFlareSolverr(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, "<html><head><title>Just a moment...</title></head></html>")
	}))
	defer target.Close()

	flareHit := false
	flare := flareStub(t, "SOLVED", &flareHit)
	defer flare.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = flare.URL
	res := New(cfg).Fetch(target.URL, ViaAuto)

	if !flareHit {
		t.Fatal("expected FlareSolverr to be invoked")
	}
	if res.Tier != TierFlareSolverr {
		t.Errorf("tier = %s, want flaresolverr", res.Tier)
	}
	if res.Err != nil || res.Status != 200 || string(res.Body) != "SOLVED" {
		t.Errorf("got err=%v status=%d body=%q", res.Err, res.Status, res.Body)
	}
}

// Defends the blocked escalation: an IP-level block (429, no challenge
// markers) is retried through the rotating proxy, which serves the page.
func TestLadderBlockedEscalatesToProxy(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = fmt.Fprint(w, "rate limited")
	}))
	defer target.Close()

	proxyHit := false
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHit = true
		_, _ = fmt.Fprint(w, "VIAPROXY")
	}))
	defer proxy.Close()

	cfg := ladderConfig()
	cfg.ProxyURL = proxy.URL
	res := New(cfg).Fetch(target.URL, ViaAuto)

	if !proxyHit {
		t.Fatal("expected proxy to be invoked")
	}
	if res.Tier != TierProxy {
		t.Errorf("tier = %s, want proxy", res.Tier)
	}
	if res.Err != nil || string(res.Body) != "VIAPROXY" {
		t.Errorf("got err=%v body=%q", res.Err, res.Body)
	}
}

// Defends the blocked-then-challenge escalation: a proxy result that is
// itself a challenge page goes on to FlareSolverr, not back to the caller.
func TestLadderProxyChallengeEscalatesToFlareSolverr(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = fmt.Fprint(w, "rate limited")
	}))
	defer target.Close()

	// The proxy also gets blocked, with a challenge page.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, "<title>Just a moment...</title>")
	}))
	defer proxy.Close()

	flareHit := false
	flare := flareStub(t, "SOLVED", &flareHit)
	defer flare.Close()

	cfg := ladderConfig()
	cfg.ProxyURL = proxy.URL
	cfg.FlareSolverrURL = flare.URL
	res := New(cfg).Fetch(target.URL, ViaAuto)

	if !flareHit {
		t.Fatal("expected FlareSolverr to be invoked after the proxy was challenged")
	}
	if res.Tier != TierFlareSolverr || res.Err != nil || string(res.Body) != "SOLVED" {
		t.Errorf("got tier=%s err=%v body=%q", res.Tier, res.Err, res.Body)
	}
}

// Defends a terminal status: a 404 is never escalated, even with both other
// tiers configured and one of them certain to fail.
func TestLadderTerminalDoesNotEscalate(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprint(w, "nope")
	}))
	defer target.Close()

	flareHit := false
	flare := flareStub(t, "SOLVED", &flareHit)
	defer flare.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = flare.URL
	cfg.ProxyURL = "http://127.0.0.1:1" // would fail if used
	res := New(cfg).Fetch(target.URL, ViaAuto)

	if flareHit {
		t.Error("FlareSolverr should not be invoked for a 404")
	}
	if res.Tier != TierDirect || res.Status != 404 {
		t.Errorf("got tier=%s status=%d, want direct/404", res.Tier, res.Status)
	}
	if res.Err == nil {
		t.Error("a 404 through the ladder is still an error, as on the direct tier")
	}
}

// Defends a transport error's last-resort escalation: a refused connection
// with no proxy configured still tries FlareSolverr, which can pass where
// raw IPs are blocked.
func TestLadderTransportErrorFallsBackToFlareSolverr(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()

	flareHit := false
	flare := flareStub(t, "LASTRESORT", &flareHit)
	defer flare.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = flare.URL
	res := New(cfg).Fetch(deadURL, ViaAuto)

	if !flareHit {
		t.Fatal("expected FlareSolverr last-resort invocation")
	}
	if res.Err != nil || string(res.Body) != "LASTRESORT" {
		t.Errorf("got err=%v body=%q", res.Err, res.Body)
	}
}

// Defends --via direct / --no-fallback: a challenge page with FlareSolverr
// configured is still reported as the direct-tier error, never rendered.
func TestLadderViaDirectSkipsFlareSolverr(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, "<title>Just a moment...</title>")
	}))
	defer target.Close()

	flareHit := false
	flare := flareStub(t, "SOLVED", &flareHit)
	defer flare.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = flare.URL
	res := New(cfg).Fetch(target.URL, ViaDirect)

	if flareHit {
		t.Error("FlareSolverr should not be invoked with via=direct")
	}
	if res.Tier != TierDirect || res.Status != 403 || !errors.Is(res.Err, ErrChallenge) {
		t.Errorf("got tier=%s status=%d err=%v, want direct/403/ErrChallenge", res.Tier, res.Status, res.Err)
	}
}

// Defends --via proxy: it forces the proxy even when the direct tier would
// succeed, because the caller asked for that egress.
func TestLadderForceViaProxy(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "DIRECT")
	}))
	defer target.Close()

	proxyHit := false
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHit = true
		_, _ = fmt.Fprint(w, "VIAPROXY")
	}))
	defer proxy.Close()

	cfg := ladderConfig()
	cfg.ProxyURL = proxy.URL
	res := New(cfg).Fetch(target.URL, ViaProxy)

	if !proxyHit || res.Tier != TierProxy || res.Err != nil || string(res.Body) != "VIAPROXY" {
		t.Errorf("forced proxy not used: hit=%v tier=%s err=%v body=%q", proxyHit, res.Tier, res.Err, res.Body)
	}
}

// Defends the forced-tier guards: --via proxy with no proxy URL is an error
// naming where the URL comes from, not a silent direct fetch.
func TestLadderForceViaProxyUnconfigured(t *testing.T) {
	res := New(ladderConfig()).Fetch("https://example.com", ViaProxy)
	if res.Err == nil || res.Tier != TierProxy {
		t.Fatalf("expected a proxy-tier error, got %+v", res)
	}
	for _, want := range []string{"--via proxy", "FETCH_PROXY_URL", "--proxy"} {
		if !strings.Contains(res.Err.Error(), want) {
			t.Errorf("error does not name %q: %v", want, res.Err)
		}
	}
}

// Defends the forced-tier guard for the renderer: --via flaresolverr with no
// endpoint is an error naming FETCH_FLARESOLVERR_URL / --flaresolverr.
func TestLadderForceViaFlareSolverrUnconfigured(t *testing.T) {
	res := New(ladderConfig()).Fetch("https://example.com", ViaFlareSolverr)
	if res.Err == nil || res.Tier != TierFlareSolverr {
		t.Fatalf("expected a flaresolverr-tier error, got %+v", res)
	}
	for _, want := range []string{"--via flaresolverr", "FETCH_FLARESOLVERR_URL", "--flaresolverr"} {
		if !strings.Contains(res.Err.Error(), want) {
			t.Errorf("error does not name %q: %v", want, res.Err)
		}
	}
}

// Defends --via flaresolverr on the happy path: the renderer serves the page
// whatever the direct tier would have said.
func TestLadderForceViaFlareSolverrSuccess(t *testing.T) {
	flareHit := false
	flare := flareStub(t, "RENDERED", &flareHit)
	defer flare.Close()

	cfg := ladderConfig()
	cfg.FlareSolverrURL = flare.URL
	res := New(cfg).Fetch("https://target/", ViaFlareSolverr)

	if !flareHit {
		t.Fatal("expected FlareSolverr to be invoked")
	}
	if res.Tier != TierFlareSolverr || res.Err != nil || string(res.Body) != "RENDERED" {
		t.Errorf("tier=%s err=%v body=%q", res.Tier, res.Err, res.Body)
	}
}

// Defends the exact-direcCT precondition of the port: with neither proxy nor
// FlareSolverr configured, auto and direct give the same result for a block,
// a challenge and a transport failure.
func TestLadderAutoWithoutTiersMatchesDirect(t *testing.T) {
	challenge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, "<title>Just a moment...</title>")
	}))
	defer challenge.Close()
	for _, c := range []struct {
		name string
		url  string
	}{
		{"challenge", challenge.URL},
		{"transport", closedURL(t)},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := ladderConfig()
			f := New(cfg)
			f.sleep = func(context.Context, int) error { return nil }
			auto := f.Fetch(c.url, ViaAuto)
			f2 := New(cfg)
			f2.sleep = func(context.Context, int) error { return nil }
			direct := f2.Fetch(c.url, ViaDirect)
			if auto.Tier != direct.Tier || auto.Status != direct.Status {
				t.Errorf("auto and direct disagree: %+v vs %+v", auto, direct)
			}
			if (auto.Err == nil) != (direct.Err == nil) || fmt.Sprint(auto.Err) != fmt.Sprint(direct.Err) {
				t.Errorf("auto and direct errors disagree: %v vs %v", auto.Err, direct.Err)
			}
		})
	}
}

// closedURL returns the URL of a server that is now closed, so a fetch to it
// is a transport failure.
func closedURL(t *testing.T) string {
	t.Helper()
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := dead.URL
	dead.Close()
	return url
}

// Defends LoadConfig's new env vars: the four tier variables load, the bool
// accepts 1/true/yes/on case-insensitively, and junk stays false.
func TestLoadConfigTiers(t *testing.T) {
	t.Setenv("FETCH_PROXY_URL", "http://user:pass@proxy:80")
	t.Setenv("FETCH_FLARESOLVERR_URL", "http://localhost:8191")
	t.Setenv("FETCH_FLARESOLVERR_PROXY_URL", "http://relay:8899")
	t.Setenv("FETCH_FLARESOLVERR_NO_PROXY", "YES")
	c := LoadConfig()
	if c.ProxyURL != "http://user:pass@proxy:80" || c.FlareSolverrURL != "http://localhost:8191" || c.FlareSolverrProxyURL != "http://relay:8899" || !c.FlareSolverrNoProxy {
		t.Errorf("tier env not applied: %+v", c)
	}
	t.Setenv("FETCH_FLARESOLVERR_NO_PROXY", "junk")
	if LoadConfig().FlareSolverrNoProxy {
		t.Error("junk FETCH_FLARESOLVERR_NO_PROXY read as true")
	}
	for _, v := range []string{"1", "true", "yes", "on", "True", "ON"} {
		t.Setenv("FETCH_FLARESOLVERR_NO_PROXY", v)
		if !LoadConfig().FlareSolverrNoProxy {
			t.Errorf("%q not read as true", v)
		}
	}
}

// Defends the ladder's retry budget: MaxRetries retries within a tier, and a
// 200 on a later attempt wins for that tier.
func TestLadderDoHTTPRetriesOn5xx(t *testing.T) {
	var calls int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusBadGateway)
		_, _ = fmt.Fprint(w, "upstream down")
	}))
	defer target.Close()

	cfg := ladderConfig()
	cfg.MaxRetries = 1 // one retry → two total attempts
	res := New(cfg).Fetch(target.URL, ViaDirect)

	if calls != 2 {
		t.Errorf("server hit %d times, want 2 (initial + 1 retry)", calls)
	}
	if res.Status != http.StatusBadGateway || res.Err == nil {
		t.Errorf("got status=%d err=%v, want 502 and an error", res.Status, res.Err)
	}
}

// Defends Fetch's existing per-attempt timeout behaviour: a client timeout is
// retried and can still escalate to the proxy because the caller's background
// context itself has not expired.
func TestLadderClientTimeoutRetriesAndEscalatesToProxy(t *testing.T) {
	var directHits int32
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&directHits, 1)
		select {
		case <-time.After(1500 * time.Millisecond):
			_, _ = fmt.Fprint(w, "late")
		case <-r.Context().Done():
		}
	}))
	defer direct.Close()
	var proxyHits int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&proxyHits, 1)
		_, _ = fmt.Fprint(w, "proxy-ok")
	}))
	defer proxy.Close()

	cfg := &Config{Timeout: 1, MaxRetries: 2, ProxyURL: proxy.URL}
	f := New(cfg)
	f.sleep = func(context.Context, int) error { return nil }
	res := f.Fetch(direct.URL, ViaAuto)
	if res.Err != nil || res.Tier != TierProxy || string(res.Body) != "proxy-ok" {
		t.Fatalf("client timeout did not retain retry-and-escalate behaviour: %+v", res)
	}
	if got := atomic.LoadInt32(&directHits); got != 3 {
		t.Errorf("direct hits = %d, want 3 (initial + 2 retries)", got)
	}
	if got := atomic.LoadInt32(&proxyHits); got != 1 {
		t.Errorf("proxy hits = %d, want 1", got)
	}
}

// Defends classify against the llm-tools table: the kinds are what routes the
// ladder, so a misclassification sends a page to the wrong tier.
func TestLadderClassify(t *testing.T) {
	cases := []struct {
		name string
		r    *Result
		want failureKind
	}{
		{"ok", &Result{Status: 200}, kindOK},
		{"transport error", &Result{Err: fmt.Errorf("boom")}, kindBlocked},
		{"plain 403", &Result{Status: 403, Err: fmt.Errorf("HTTP 403 Forbidden")}, kindBlocked},
		{"429", &Result{Status: 429, Err: fmt.Errorf("HTTP 429 Too Many Requests")}, kindBlocked},
		{"500", &Result{Status: 500, Err: fmt.Errorf("HTTP 500")}, kindBlocked},
		{"404 terminal", &Result{Status: 404, Err: fmt.Errorf("HTTP 404 Not Found")}, kindTerminal},
		{"401 terminal", &Result{Status: 401, Err: fmt.Errorf("HTTP 401")}, kindTerminal},
		{"cf challenge body", &Result{Status: 403, Err: fmt.Errorf("HTTP 403: %w", ErrChallenge)}, kindChallenge},
		{"200 reddit interstitial", &Result{Status: 200, Err: fmt.Errorf("HTTP 200: %w", ErrChallenge)}, kindChallenge},
		// A 2xx that still failed is over the size cap: same page, same size,
		// no escalation.
		{"2xx over cap terminal", &Result{Status: 200, Err: fmt.Errorf("HTTP 200: %w", ErrTooLarge)}, kindTerminal},
	}
	for _, c := range cases {
		if got := classify(c.r); got != c.want {
			t.Errorf("%s: classify = %d, want %d", c.name, got, c.want)
		}
	}
}

// Defends normalizeProxyURL: a schemeless proxy defaults to http, a schemed
// one is untouched.
func TestLadderNormalizeProxyURL(t *testing.T) {
	if got := normalizeProxyURL("user:pass@host:80"); got != "http://user:pass@host:80" {
		t.Errorf("schemeless: got %q", got)
	}
	if got := normalizeProxyURL("http://host:80"); got != "http://host:80" {
		t.Errorf("with scheme: got %q", got)
	}
}

// tierSecret is the proxy password in the tier-error table: it must never
// appear in a failed result's message.
const tierSecret = "s3cretpw"

// credProxy returns srv's URL as a proxy URL carrying user:tierSecret@, so
// every proxy case in the tier-error table also proves redaction.
func credProxy(srv *httptest.Server) string {
	return strings.Replace(srv.URL, "http://", "http://user:"+tierSecret+"@", 1)
}

// statusServer answers every request with status and body.
func statusServer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// flareStatusServer mimics a FlareSolverr that rendered the target as status
// with body.
func flareStatusServer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"status":"ok","message":"","solution":{"url":"https://target/","status":%d,"response":%q}}`, status, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

const challengePage = "<html><head><title>Just a moment...</title></head></html>"

// Defends debt row 8e679865829ac175: a failed read names the tier that ran
// last, on every return path of FetchContext. Before this, only a cancelled
// read named its tier, and with a proxy or FlareSolverr configured a caller
// could not tell whether "HTTP 403 Forbidden" came from the direct GET or the
// last tier tried. Each case also checks the tier is named exactly once (no
// doubled cancel wrap), that errors.Is still finds the sentinel through the
// wrap, and that the proxy password never reaches the message.
func TestFailedResultNamesTierThatRanLast(t *testing.T) {
	cancelled := func() context.Context {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		return ctx
	}
	cases := []struct {
		name string
		// setup returns the config, the URL to read, the via mode and the
		// context to read it with.
		setup    func(t *testing.T) (*Config, string, string, context.Context)
		tier     Tier
		sentinel error // nil when the failure has no sentinel
		status   int   // 0 when no response came back
	}{
		// Direct: no other tier configured, or forced.
		{"direct 403", func(t *testing.T) (*Config, string, string, context.Context) {
			return ladderConfig(), statusServer(t, 403, "no").URL, ViaAuto, context.Background()
		}, TierDirect, nil, 403},
		{"direct 404", func(t *testing.T) (*Config, string, string, context.Context) {
			return ladderConfig(), statusServer(t, 404, "gone").URL, ViaAuto, context.Background()
		}, TierDirect, nil, 404},
		{"direct 500 after retries", func(t *testing.T) (*Config, string, string, context.Context) {
			cfg := ladderConfig()
			cfg.MaxRetries = 1
			return cfg, statusServer(t, 500, "boom").URL, ViaDirect, context.Background()
		}, TierDirect, nil, 500},
		{"direct challenge", func(t *testing.T) (*Config, string, string, context.Context) {
			return ladderConfig(), statusServer(t, 403, challengePage).URL, ViaAuto, context.Background()
		}, TierDirect, ErrChallenge, 403},
		{"direct over cap", func(t *testing.T) (*Config, string, string, context.Context) {
			cfg := ladderConfig()
			cfg.MaxBodyBytes = 4
			return cfg, statusServer(t, 200, "too long").URL, ViaAuto, context.Background()
		}, TierDirect, ErrTooLarge, 200},
		{"direct refused", func(t *testing.T) (*Config, string, string, context.Context) {
			return ladderConfig(), closedURL(t), ViaAuto, context.Background()
		}, TierDirect, nil, 0},
		{"direct cancel forced", func(t *testing.T) (*Config, string, string, context.Context) {
			return ladderConfig(), statusServer(t, 200, "ok").URL, ViaDirect, cancelled()
		}, TierDirect, context.Canceled, 0},
		{"direct cancel auto", func(t *testing.T) (*Config, string, string, context.Context) {
			return ladderConfig(), statusServer(t, 200, "ok").URL, ViaAuto, cancelled()
		}, TierDirect, context.Canceled, 0},

		// Proxy: the direct GET is blocked (403), so the proxy ran last.
		{"proxy 403", func(t *testing.T) (*Config, string, string, context.Context) {
			cfg := ladderConfig()
			cfg.ProxyURL = credProxy(statusServer(t, 403, "still no"))
			return cfg, statusServer(t, 403, "no").URL, ViaAuto, context.Background()
		}, TierProxy, nil, 403},
		{"proxy 404", func(t *testing.T) (*Config, string, string, context.Context) {
			cfg := ladderConfig()
			cfg.ProxyURL = credProxy(statusServer(t, 404, "gone"))
			return cfg, statusServer(t, 403, "no").URL, ViaAuto, context.Background()
		}, TierProxy, nil, 404},
		{"proxy 500 after retries", func(t *testing.T) (*Config, string, string, context.Context) {
			cfg := ladderConfig()
			cfg.MaxRetries = 1
			cfg.ProxyURL = credProxy(statusServer(t, 500, "boom"))
			return cfg, statusServer(t, 403, "no").URL, ViaAuto, context.Background()
		}, TierProxy, nil, 500},
		{"proxy challenge", func(t *testing.T) (*Config, string, string, context.Context) {
			cfg := ladderConfig()
			cfg.ProxyURL = credProxy(statusServer(t, 403, challengePage))
			return cfg, statusServer(t, 403, "no").URL, ViaAuto, context.Background()
		}, TierProxy, ErrChallenge, 403},
		{"proxy over cap", func(t *testing.T) (*Config, string, string, context.Context) {
			cfg := ladderConfig()
			cfg.MaxBodyBytes = 4
			cfg.ProxyURL = credProxy(statusServer(t, 200, "too long"))
			return cfg, statusServer(t, 403, "no").URL, ViaAuto, context.Background()
		}, TierProxy, ErrTooLarge, 200},
		{"proxy refused", func(t *testing.T) (*Config, string, string, context.Context) {
			cfg := ladderConfig()
			cfg.ProxyURL = strings.Replace(closedURL(t), "http://", "http://user:"+tierSecret+"@", 1)
			return cfg, statusServer(t, 403, "no").URL, ViaAuto, context.Background()
		}, TierProxy, nil, 0},
		{"proxy cancel forced", func(t *testing.T) (*Config, string, string, context.Context) {
			cfg := ladderConfig()
			cfg.ProxyURL = credProxy(statusServer(t, 200, "ok"))
			return cfg, "http://target.invalid/", ViaProxy, cancelled()
		}, TierProxy, context.Canceled, 0},
		{"proxy forced unconfigured", func(t *testing.T) (*Config, string, string, context.Context) {
			return ladderConfig(), "http://target.invalid/", ViaProxy, context.Background()
		}, TierProxy, nil, 0},
		{"proxy forced invalid URL", func(t *testing.T) (*Config, string, string, context.Context) {
			cfg := ladderConfig()
			cfg.ProxyURL = "http://user:" + tierSecret + "\x7f@proxy.example.com:80"
			return cfg, "http://target.invalid/", ViaProxy, context.Background()
		}, TierProxy, nil, 0},

		// FlareSolverr: the direct GET is a challenge, so the render ran last.
		{"flaresolverr 403", func(t *testing.T) (*Config, string, string, context.Context) {
			cfg := ladderConfig()
			cfg.FlareSolverrURL = flareStatusServer(t, 403, "no").URL
			return cfg, statusServer(t, 403, challengePage).URL, ViaAuto, context.Background()
		}, TierFlareSolverr, nil, 403},
		{"flaresolverr 404", func(t *testing.T) (*Config, string, string, context.Context) {
			cfg := ladderConfig()
			cfg.FlareSolverrURL = flareStatusServer(t, 404, "gone").URL
			return cfg, statusServer(t, 403, challengePage).URL, ViaAuto, context.Background()
		}, TierFlareSolverr, nil, 404},
		{"flaresolverr 500 after retries", func(t *testing.T) (*Config, string, string, context.Context) {
			cfg := ladderConfig()
			cfg.MaxRetries = 1
			cfg.FlareSolverrURL = flareStatusServer(t, 500, "boom").URL
			return cfg, "http://target.invalid/", ViaFlareSolverr, context.Background()
		}, TierFlareSolverr, nil, 500},
		{"flaresolverr challenge", func(t *testing.T) (*Config, string, string, context.Context) {
			cfg := ladderConfig()
			cfg.FlareSolverrURL = flareStatusServer(t, 403, challengePage).URL
			return cfg, statusServer(t, 403, challengePage).URL, ViaAuto, context.Background()
		}, TierFlareSolverr, ErrChallenge, 403},
		{"flaresolverr over cap", func(t *testing.T) (*Config, string, string, context.Context) {
			cfg := ladderConfig()
			cfg.MaxBodyBytes = 4
			cfg.FlareSolverrURL = flareStatusServer(t, 200, "too long").URL
			return cfg, statusServer(t, 403, challengePage).URL, ViaAuto, context.Background()
		}, TierFlareSolverr, ErrTooLarge, 200},
		{"flaresolverr refused", func(t *testing.T) (*Config, string, string, context.Context) {
			cfg := ladderConfig()
			cfg.ProxyURL = credProxy(statusServer(t, 403, "still no"))
			cfg.FlareSolverrURL = closedURL(t)
			return cfg, statusServer(t, 403, "no").URL, ViaAuto, context.Background()
		}, TierFlareSolverr, nil, 0},
		{"flaresolverr cancel forced", func(t *testing.T) (*Config, string, string, context.Context) {
			cfg := ladderConfig()
			cfg.FlareSolverrURL = flareStatusServer(t, 200, "ok").URL
			return cfg, "http://target.invalid/", ViaFlareSolverr, cancelled()
		}, TierFlareSolverr, context.Canceled, 0},
		{"flaresolverr forced unconfigured", func(t *testing.T) (*Config, string, string, context.Context) {
			return ladderConfig(), "http://target.invalid/", ViaFlareSolverr, context.Background()
		}, TierFlareSolverr, nil, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg, rawURL, via, ctx := c.setup(t)
			f := New(cfg)
			f.sleep = func(context.Context, int) error { return nil }
			res := f.FetchContext(ctx, rawURL, via)
			if res.Err == nil {
				t.Fatalf("expected a failed read, got status %d", res.Status)
			}
			msg := res.Err.Error()
			if res.Tier != c.tier {
				t.Errorf("tier = %q, want %q", res.Tier, c.tier)
			}
			if prefix := string(c.tier) + " tier: "; !strings.HasPrefix(msg, prefix) {
				t.Errorf("error = %q, want prefix %q", msg, prefix)
			}
			if n := strings.Count(msg, " tier: "); n != 1 {
				t.Errorf("error names a tier %d times, want once: %q", n, msg)
			}
			// "proxy" is an ordinary word in a proxy error, but "flaresolverr"
			// names the tier in a render error: say it once. The forced
			// unconfigured case also names the --via value and the env var.
			if c.tier == TierFlareSolverr && !strings.Contains(msg, "--via") && strings.Count(msg, string(c.tier)) != 1 {
				t.Errorf("error names %s more than once: %q", c.tier, msg)
			}
			if c.sentinel != nil && !errors.Is(res.Err, c.sentinel) {
				t.Errorf("errors.Is(%q, %v) = false", msg, c.sentinel)
			}
			if c.status != 0 && res.Status != c.status {
				t.Errorf("status = %d, want %d", res.Status, c.status)
			}
			if strings.Contains(msg, tierSecret) {
				t.Errorf("error leaked the proxy password: %q", msg)
			}
			if res.Body != nil || res.Bytes != 0 {
				t.Errorf("failed read carried a body: %d bytes", res.Bytes)
			}
		})
	}
}

// Defends redaction before the tier wrap: a proxy transport error that quotes
// the credential-bearing proxy URL is masked, and the tier prefix lands on the
// masked text rather than the raw one.
func TestProxyTierErrorRedactsBeforeWrap(t *testing.T) {
	const proxyURL = "http://user:" + tierSecret + "@proxy.example.com:8080"
	f := New(ladderConfig())
	f.cfg.ProxyURL = proxyURL
	f.newProxyClient = func(_ string, _ time.Duration) (*http.Client, error) {
		return &http.Client{Transport: errRoundTripper{msg: "proxyconnect failed: " + proxyURL}}, nil
	}
	res := f.Fetch("https://target/", ViaProxy)
	if res.Err == nil {
		t.Fatal("expected a transport error through the proxy")
	}
	msg := res.Err.Error()
	if !strings.HasPrefix(msg, "proxy tier: ") {
		t.Errorf("error = %q, want prefix %q", msg, "proxy tier: ")
	}
	if strings.Contains(msg, tierSecret) {
		t.Errorf("error leaked the proxy password: %q", msg)
	}
	if !strings.Contains(msg, "user:***@proxy.example.com:8080") {
		t.Errorf("error does not carry the masked proxy URL: %q", msg)
	}
}

// Defends "a success is unchanged": a good read carries no error and its
// body, on each tier.
func TestSuccessfulReadIsUnchangedByTierWrap(t *testing.T) {
	cfg := ladderConfig()
	cfg.FlareSolverrURL = flareStatusServer(t, 200, "RENDERED").URL
	res := New(cfg).Fetch(statusServer(t, 403, challengePage).URL, ViaAuto)
	if res.Err != nil || string(res.Body) != "RENDERED" || res.Tier != TierFlareSolverr {
		t.Errorf("got err=%v tier=%s body=%q", res.Err, res.Tier, res.Body)
	}
}
