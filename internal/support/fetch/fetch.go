// Package fetch downloads a URL through a fallback ladder: a plain HTTP GET
// first, then a rotating HTTP proxy on IP-level blocks, then FlareSolverr on
// Cloudflare/JS challenge pages.
//
// It ports the ladder from llm-tools' fetch (main at 7802edf). The llm-extract
// rules stand on top of it: a failed fetch is an error, never an empty or
// partial result, and a body over the size cap is an error, not a truncation.
package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// Defaults for Config.
const (
	DefaultTimeout    = 30 // seconds, per attempt
	DefaultMaxRetries = 2
	DefaultUserAgent  = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Safari/537.36"
	// DefaultMaxBodyBytes caps how much of a response body is read into
	// memory. A larger body is an error (ErrTooLarge), never a truncated
	// success. Override with FETCH_MAX_BYTES or --max-bytes.
	DefaultMaxBodyBytes = 16 << 20 // 16 MiB
)

// Tier identifies which path produced a result.
type Tier string

// The tiers of the ladder: a plain HTTP GET, a rotating HTTP proxy, and the
// FlareSolverr headless-browser renderer.
const (
	TierDirect       Tier = "direct"
	TierProxy        Tier = "proxy"
	TierFlareSolverr Tier = "flaresolverr"
)

// Via selects how Fetch routes a request.
const (
	ViaAuto         = "auto"         // the full fallback ladder (default)
	ViaDirect       = "direct"       // the direct tier only
	ViaProxy        = "proxy"        // force the rotating proxy
	ViaFlareSolverr = "flaresolverr" // force the renderer
)

// ErrChallenge marks a Cloudflare or JavaScript interstitial that only a
// browser can pass.
var ErrChallenge = errors.New("page needs a browser (challenge page)")

// ErrTooLarge marks a response body that exceeds the configured size cap. It
// is reported as an error so a caller is never handed a silently truncated
// body and told it is the whole page.
var ErrTooLarge = errors.New("response body exceeds size cap")

// Config controls a Fetcher. An empty ProxyURL / FlareSolverrURL disables
// that tier: with neither set, Fetch is a plain direct GET, exactly as it
// was before the ladder existed.
type Config struct {
	Timeout    int // seconds per attempt; <= 0 means DefaultTimeout
	MaxRetries int // retries on transport errors and 5xx
	UserAgent  string
	// MaxBodyBytes caps the response body read into memory. A body over the
	// cap is an ErrTooLarge error, not a truncated success. <= 0 means
	// DefaultMaxBodyBytes.
	MaxBodyBytes int
	// ProxyURL is the rotating HTTP proxy gateway. IP rotation is the
	// gateway's job (one URL, a fresh IP per request). Empty disables the
	// proxy tier.
	ProxyURL string
	// FlareSolverrURL is the FlareSolverr endpoint. Empty disables the
	// renderer tier.
	FlareSolverrURL string
	// FlareSolverrProxyURL is a proxy used only for the FlareSolverr render.
	// When empty the render falls back to ProxyURL. Credentials in either URL
	// are sent to FlareSolverr as separate username/password fields (see
	// newFlareProxy).
	FlareSolverrProxyURL string
	// FlareSolverrNoProxy keeps the FlareSolverr render direct even when a
	// proxy is configured (it saves metered proxy bandwidth on sites that do
	// not block FlareSolverr's own IP).
	FlareSolverrNoProxy bool
}

// LoadConfig reads FETCH_TIMEOUT, FETCH_MAX_RETRIES, FETCH_USER_AGENT,
// FETCH_MAX_BYTES, FETCH_PROXY_URL, FETCH_FLARESOLVERR_URL,
// FETCH_FLARESOLVERR_PROXY_URL and FETCH_FLARESOLVERR_NO_PROXY. A value that
// is missing or not usable keeps its default.
func LoadConfig() *Config {
	c := &Config{Timeout: DefaultTimeout, MaxRetries: DefaultMaxRetries, UserAgent: DefaultUserAgent, MaxBodyBytes: DefaultMaxBodyBytes}
	if n, err := strconv.Atoi(os.Getenv("FETCH_TIMEOUT")); err == nil && n > 0 {
		c.Timeout = n
	}
	if n, err := strconv.Atoi(os.Getenv("FETCH_MAX_RETRIES")); err == nil && n >= 0 {
		c.MaxRetries = n
	}
	if ua := os.Getenv("FETCH_USER_AGENT"); ua != "" {
		c.UserAgent = ua
	}
	if n, err := strconv.Atoi(os.Getenv("FETCH_MAX_BYTES")); err == nil && n > 0 {
		c.MaxBodyBytes = n
	}
	c.ProxyURL = os.Getenv("FETCH_PROXY_URL")
	c.FlareSolverrURL = os.Getenv("FETCH_FLARESOLVERR_URL")
	c.FlareSolverrProxyURL = os.Getenv("FETCH_FLARESOLVERR_PROXY_URL")
	c.FlareSolverrNoProxy = getEnvBool("FETCH_FLARESOLVERR_NO_PROXY")
	return c
}

// getEnvBool reads a boolean env var: 1/true/yes/on, case-insensitive, are
// true; anything else is false.
func getEnvBool(key string) bool {
	switch strings.ToLower(os.Getenv(key)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// Result is the outcome of a fetch. When Err is non-nil the fetch failed and
// Body must not be used.
type Result struct {
	URL         string
	FinalURL    string
	Status      int
	Tier        Tier
	Bytes       int
	Body        []byte
	ContentType string
	Err         error

	// cfMitigated records the cf-mitigated response header.
	cfMitigated bool
}

// challengeMarkers are case-insensitive substrings of a challenge page, applied
// only when the status already signals a block (403/429/503).
var challengeMarkers = []string{
	"just a moment",
	"cf-browser-verification",
	"challenge-platform",
	"_cf_chl_opt",
	"cf_chl_",
	"attention required",
}

// strongChallengeMarkers are high-confidence fingerprints, safe to act on even
// for a 200 response. Kept narrower than challengeMarkers so a legitimate page
// that merely contains "attention required" is not rejected.
var strongChallengeMarkers = []string{
	"cf-browser-verification",
	"challenge-platform",
	"_cf_chl_opt",
	"cf_chl_",
	"please wait for verification",
}

// Fetcher runs the fallback ladder for a Config.
type Fetcher struct {
	cfg *Config
	// sleep waits before retry number attempt+1; replaced in tests.
	sleep func(ctx context.Context, attempt int) error
	// newProxyClient builds the proxy-tier client; replaced in tests to
	// inject a transport whose errors quote the proxy URL, which Go's own
	// client errors never do.
	newProxyClient func(proxyURL string, timeout time.Duration) (*http.Client, error)
}

// New builds a Fetcher. A nil cfg loads configuration from the environment.
func New(cfg *Config) *Fetcher {
	if cfg == nil {
		cfg = LoadConfig()
	}
	return &Fetcher{cfg: cfg, sleep: func(ctx context.Context, attempt int) error {
		timer := time.NewTimer(time.Duration(attempt+1) * 500 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, newProxyClient: proxyClient}
}

func (f *Fetcher) timeout() time.Duration {
	t := f.cfg.Timeout
	if t <= 0 {
		t = DefaultTimeout
	}
	return time.Duration(t) * time.Second
}

// maxBytes resolves the response body cap: a non-positive value falls back to
// the default, so a zero-value Config never means "read without a limit".
func (f *Fetcher) maxBytes() int {
	if f.cfg.MaxBodyBytes <= 0 {
		return DefaultMaxBodyBytes
	}
	return f.cfg.MaxBodyBytes
}

// failureKind drives the fallback ladder.
type failureKind int

const (
	kindOK        failureKind = iota // good response — stop
	kindBlocked                      // IP-level block — escalate to the proxy
	kindChallenge                    // Cloudflare/JS challenge — escalate to FlareSolverr
	kindTerminal                     // do not escalate (404, 401, 410, over the cap, ...)
)

// Fetch retrieves rawURL with a background context.
func (f *Fetcher) Fetch(rawURL string, via string) *Result {
	return f.FetchContext(context.Background(), rawURL, via)
}

// FetchContext retrieves rawURL with the routing mode via (see the Via
// constants), stopping retries and escalation when ctx is done.
//
// A failed result's Err starts with the tier that ran last, as
// "<tier> tier: <reason>", so a caller can tell whether the direct GET, the
// proxy or the renderer failed. The reason stays wrapped for errors.Is.
//
// ViaAuto runs the failure-type-routed ladder, as in llm-tools:
//
//	direct ──403/429/5xx/conn──▶ proxy ──JS challenge──▶ flaresolverr
//	       ──JS challenge───────────────────────────────▶ flaresolverr
//
// ViaDirect, ViaProxy and ViaFlareSolverr force exactly that single tier; a
// forced tier whose endpoint is unconfigured returns an error result naming
// where the URL comes from. With neither proxy nor FlareSolverr configured,
// ViaAuto is exactly the direct GET: every escalation branch is skipped.
func (f *Fetcher) FetchContext(ctx context.Context, rawURL, via string) *Result {
	return withTier(f.fetchContext(ctx, rawURL, via))
}

// withTier prefixes a failed result's error with its tier. The cancel paths
// already wrap in the same form, so an error that starts with it is left
// alone rather than naming the tier twice. It runs after redactErr, so the
// wrapped text is already credential-free.
func withTier(res *Result) *Result {
	prefix := string(res.Tier) + " tier: "
	if res.Err != nil && !strings.HasPrefix(res.Err.Error(), prefix) {
		res.Err = fmt.Errorf("%s%w", prefix, res.Err)
	}
	return res
}

func (f *Fetcher) fetchContext(ctx context.Context, rawURL, via string) *Result {
	switch via {
	case ViaDirect:
		return f.attemptDirect(ctx, rawURL)
	case ViaProxy:
		if f.cfg.ProxyURL == "" {
			return &Result{URL: rawURL, Tier: TierProxy, Err: errors.New("--via proxy requires a proxy URL (FETCH_PROXY_URL or --proxy)")}
		}
		return f.attemptProxy(ctx, rawURL)
	case ViaFlareSolverr:
		if f.cfg.FlareSolverrURL == "" {
			return &Result{URL: rawURL, Tier: TierFlareSolverr, Err: errors.New("--via flaresolverr requires a FlareSolverr URL (FETCH_FLARESOLVERR_URL or --flaresolverr)")}
		}
		return f.attemptFlareSolverrRetry(ctx, rawURL)
	}

	// ViaAuto (and any unspecified value): the full ladder.
	res := f.attemptDirect(ctx, rawURL)
	if err := ctx.Err(); err != nil {
		res.Err = fmt.Errorf("%s tier: %w", res.Tier, err)
		res.Body, res.Bytes = nil, 0
		return res
	}

	switch classify(res) {
	case kindOK, kindTerminal:
		return res

	case kindChallenge:
		if f.cfg.FlareSolverrURL != "" {
			return f.attemptFlareSolverrRetry(ctx, rawURL)
		}
		return res

	case kindBlocked:
		if f.cfg.ProxyURL != "" {
			pres := f.attemptProxy(ctx, rawURL)
			if err := ctx.Err(); err != nil {
				pres.Err = fmt.Errorf("%s tier: %w", pres.Tier, err)
				pres.Body, pres.Bytes = nil, 0
				return pres
			}
			switch classify(pres) {
			case kindOK, kindTerminal:
				return pres
			case kindChallenge:
				if f.cfg.FlareSolverrURL != "" {
					return f.attemptFlareSolverrRetry(ctx, rawURL)
				}
				return pres
			}
			res = pres // still blocked after the proxy
		}
		// Last resort: a renderer can sometimes pass where raw IPs are blocked.
		if f.cfg.FlareSolverrURL != "" {
			return f.attemptFlareSolverrRetry(ctx, rawURL)
		}
		return res
	}

	return res
}

func (f *Fetcher) attemptDirect(ctx context.Context, rawURL string) *Result {
	return f.doHTTP(ctx, &http.Client{Timeout: f.timeout()}, rawURL, TierDirect)
}

func (f *Fetcher) attemptProxy(ctx context.Context, rawURL string) *Result {
	client, err := f.newProxyClient(f.cfg.ProxyURL, f.timeout())
	if err != nil {
		// Never wrap the parse error: url.Parse echoes the raw URL, which can
		// carry the proxy credentials. The message names where the URL came
		// from, and nothing else.
		return &Result{URL: rawURL, Tier: TierProxy, Err: errors.New("invalid proxy URL (check FETCH_PROXY_URL / --proxy)")}
	}
	res := f.doHTTP(ctx, client, rawURL, TierProxy)
	// A transport error through the proxy can echo URLs in its text; keep the
	// wrapped error for errors.Is but print a credential-free message.
	res.Err = f.redactErr(res.Err)
	return res
}

// doHTTP runs a single HTTP tier with retries on transport errors and 5xx
// responses. 4xx and 2xx are final for the tier, and so is a challenge page
// (the tier cannot pass it) and a body over the cap.
func (f *Fetcher) doHTTP(ctx context.Context, client *http.Client, rawURL string, tier Tier) *Result {
	// A negative MaxRetries still makes one attempt; without the clamp the loop
	// would never run and Fetch would return a nil Result.
	retries := max(f.cfg.MaxRetries, 0)
	var res *Result
	for attempt := 0; attempt <= retries; attempt++ {
		res = f.doHTTPOnce(ctx, client, rawURL, tier)
		if err := ctx.Err(); err != nil {
			res.Err = fmt.Errorf("%s tier: %w", res.Tier, err)
			res.Body, res.Bytes = nil, 0
			return res
		}
		if res.Err == nil || errors.Is(res.Err, ErrChallenge) || errors.Is(res.Err, ErrTooLarge) || (res.Status > 0 && res.Status < 500) {
			return res
		}
		if attempt < retries {
			if err := f.sleep(ctx, attempt); err != nil {
				res.Err = fmt.Errorf("%s tier: %w", res.Tier, err)
				res.Body, res.Bytes = nil, 0
				return res
			}
		}
	}
	return res
}

func (f *Fetcher) doHTTPOnce(ctx context.Context, client *http.Client, rawURL string, tier Tier) *Result {
	res := &Result{URL: rawURL, Tier: tier}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		res.Err = fmt.Errorf("failed to create request: %w", err)
		return res
	}
	ua := f.cfg.UserAgent
	if ua == "" {
		ua = DefaultUserAgent
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")

	resp, err := client.Do(req)
	if err != nil {
		res.Err = fmt.Errorf("fetch failed: %w", err)
		return res
	}
	defer func() { _ = resp.Body.Close() }()

	// Read at most one byte past the cap: if that byte is present the body is
	// larger than the cap, so a good page cannot be returned whole. LimitReader
	// bounds memory even when the server streams a huge or endless body. Guard
	// the +1 against int64 overflow at the maximum cap, which would otherwise
	// wrap negative and make LimitReader return an empty success.
	limit := f.maxBytes()
	readN := int64(limit)
	if readN < math.MaxInt64 {
		readN++
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, readN))
	res.Status = resp.StatusCode
	res.FinalURL = resp.Request.URL.String()
	res.ContentType = resp.Header.Get("Content-Type")
	res.cfMitigated = resp.Header.Get("cf-mitigated") != ""
	if readErr != nil {
		res.Err = fmt.Errorf("failed to read body: %w", readErr)
		return res
	}
	overCap := len(body) > limit
	// Evaluate status and challenge markers on the head we did read. For a
	// non-2xx (or a challenge page) that error outranks the size cap, so a
	// blocked response is never mislabeled as merely "too large".
	res.Body = body
	res.Bytes = len(body)
	res.Err = statusError(res)
	if res.Err == nil && overCap {
		// A good 2xx page bigger than the cap is a failed fetch: drop the
		// partial body rather than hand back a truncated page as success.
		res.Err = fmt.Errorf("HTTP %d: %w: body exceeds %d-byte cap", res.Status, ErrTooLarge, limit)
	}
	if res.Err != nil {
		// A failed fetch carries no body: callers must not mistake it for content.
		res.Body, res.Bytes = nil, 0
	}
	return res
}

// statusError returns nil for a good page and otherwise the error to report.
func statusError(r *Result) error {
	if r.Status >= 200 && r.Status < 300 {
		if r.cfMitigated || isChallengeBody(r.Body, strongChallengeMarkers) {
			return fmt.Errorf("HTTP %d: %w", r.Status, ErrChallenge)
		}
		return nil
	}
	if r.cfMitigated || isChallengeBody(r.Body, challengeMarkers) {
		switch r.Status {
		case http.StatusForbidden, http.StatusServiceUnavailable, http.StatusTooManyRequests:
			return fmt.Errorf("HTTP %d: %w", r.Status, ErrChallenge)
		}
	}
	return fmt.Errorf("HTTP %d %s", r.Status, http.StatusText(r.Status))
}

// classify maps a finished direct/proxy result to the failure kind that
// drives the ladder. It reads the result after statusError, so a challenge
// page is already ErrChallenge and a plain block is the bare status error.
func classify(r *Result) failureKind {
	if r.Err == nil {
		return kindOK
	}
	if errors.Is(r.Err, ErrChallenge) {
		return kindChallenge
	}
	// A 2xx that still failed is over the size cap: the same page through
	// another egress is the same size, so never escalate.
	if r.Status >= 200 && r.Status < 300 {
		return kindTerminal
	}
	// No response came back: a transport failure a different egress may fix.
	if r.Status == 0 {
		return kindBlocked
	}
	switch {
	case r.Status == http.StatusForbidden, r.Status == http.StatusTooManyRequests, r.Status >= 500:
		return kindBlocked
	default:
		return kindTerminal // 401, 404, 410, ...
	}
}

func isChallengeBody(body []byte, markers []string) bool {
	if len(body) == 0 {
		return false
	}
	n := len(body)
	if n > 4096 {
		n = 4096
	}
	lower := strings.ToLower(string(body[:n]))
	for _, m := range markers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}
