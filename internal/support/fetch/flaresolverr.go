package fetch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// flareProxy routes the FlareSolverr browser's egress through an HTTP proxy.
// Credentials go in Username/Password, never inside URL: Chrome rejects a
// proxy URL that carries user:pass (ERR_NO_SUPPORTED_PROXIES), while
// FlareSolverr answers the proxy's auth challenge itself from these fields.
type flareProxy struct {
	URL      string `json:"url"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

// newFlareProxy splits any user:pass out of rawURL into the separate fields.
// An unparseable URL is passed through unchanged.
func newFlareProxy(rawURL string) *flareProxy {
	parsed, err := url.Parse(normalizeProxyURL(rawURL))
	if err != nil || parsed.User == nil {
		return &flareProxy{URL: rawURL}
	}
	p := &flareProxy{Username: parsed.User.Username()}
	p.Password, _ = parsed.User.Password()
	parsed.User = nil
	p.URL = parsed.String()
	return p
}

// flareRequest is a FlareSolverr v1 request.get payload.
type flareRequest struct {
	Cmd        string      `json:"cmd"`
	URL        string      `json:"url"`
	MaxTimeout int         `json:"maxTimeout"` // milliseconds
	Proxy      *flareProxy `json:"proxy,omitempty"`
}

// flareResponse is the relevant subset of a FlareSolverr v1 response.
type flareResponse struct {
	Status   string `json:"status"`
	Message  string `json:"message"`
	Solution struct {
		URL      string `json:"url"`
		Status   int    `json:"status"`
		Response string `json:"response"`
	} `json:"solution"`
}

// flareOverhead is the extra time allowed beyond the target maxTimeout for
// FlareSolverr to spin up the browser and solve the challenge.
const flareOverhead = 30 * time.Second

// renderFailureMarkers flag a FlareSolverr-rendered body that is itself an
// error or block page — a Chrome proxy error, an unreachable page, or a
// residual block. Such a render is worth one more attempt on a freshly
// rotated proxy IP.
var renderFailureMarkers = []string{
	"err_no_supported_proxies",
	"err_proxy_connection_failed",
	"err_tunnel_connection_failed",
	"this site can’t be reached", // curly apostrophe (Chrome error page)
	"this site can't be reached",
	"blocked by network security",
}

// flareProxyURL is the proxy the FlareSolverr render should egress through: a
// dedicated FlareSolverr proxy when set, otherwise the shared proxy.
func (f *Fetcher) flareProxyURL() string {
	if f.cfg.FlareSolverrNoProxy {
		return ""
	}
	if f.cfg.FlareSolverrProxyURL != "" {
		return f.cfg.FlareSolverrProxyURL
	}
	return f.cfg.ProxyURL
}

// attemptFlareSolverrRetry renders through FlareSolverr, retrying within
// MaxRetries when the rendered body is itself an error/block page (a fresh
// rotated proxy IP or browser often succeeds on the next try). The final
// result is judged by the same status rules as an HTTP response, so a
// rendered 404 or a body over the cap is an error, never a half-success.
func (f *Fetcher) attemptFlareSolverrRetry(ctx context.Context, rawURL string) *Result {
	retries := max(f.cfg.MaxRetries, 0)
	var res *Result
	for attempt := 0; attempt <= retries; attempt++ {
		res = f.attemptFlareSolverr(ctx, rawURL)
		// An over-cap render is final: the same page rendered again is the
		// same size.
		if (res.Err == nil && !renderFailed(res.Body)) || errors.Is(res.Err, context.Canceled) || errors.Is(res.Err, context.DeadlineExceeded) || errors.Is(res.Err, ErrTooLarge) {
			break
		}
		if attempt < retries {
			if err := f.sleep(ctx, attempt); err != nil {
				res.Err = err
				res.Body, res.Bytes = nil, 0
				break
			}
		}
	}
	if res.Err == nil {
		// Every render attempt produced an error or block page (a Chrome
		// proxy error, a residual block): that is a failed fetch, never a
		// success body that happens to be an interstitial.
		if renderFailed(res.Body) {
			res.Err = errors.New("flaresolverr render failed: the rendered body is an error or block page")
			res.Body, res.Bytes = nil, 0
		} else if err := statusError(res); err != nil {
			res.Err = err
			res.Body, res.Bytes = nil, 0
		}
	}
	return res
}

// renderFailed reports whether a rendered body is an error/block interstitial.
func renderFailed(body []byte) bool {
	return isChallengeBody(body, renderFailureMarkers)
}

// attemptFlareSolverr proxies the request through FlareSolverr, which renders
// the page in a headless browser and solves Cloudflare/JS challenges.
func (f *Fetcher) attemptFlareSolverr(ctx context.Context, rawURL string) *Result {
	res := &Result{URL: rawURL, Tier: TierFlareSolverr}

	endpoint := strings.TrimRight(f.cfg.FlareSolverrURL, "/") + "/v1"
	maxTimeout := f.cfg.Timeout * 1000
	if maxTimeout <= 0 {
		maxTimeout = DefaultTimeout * 1000
	}

	reqBody := flareRequest{Cmd: "request.get", URL: rawURL, MaxTimeout: maxTimeout}
	// Route the headless browser through the proxy too: some sites (e.g.
	// Reddit) block FlareSolverr's own datacenter IP, so a direct render still
	// fails.
	if proxy := f.flareProxyURL(); proxy != "" {
		reqBody.Proxy = newFlareProxy(proxy)
	}

	payload, err := json.Marshal(reqBody)
	if err != nil {
		res.Err = fmt.Errorf("flaresolverr marshal failed: %w", err)
		return res
	}

	client := &http.Client{Timeout: f.timeout() + flareOverhead}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		// The build error echoes the endpoint URL, which may carry
		// credentials: never print them.
		res.Err = fmt.Errorf("flaresolverr request build failed: %s", redactCreds(err.Error()))
		return res
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		res.Err = f.redactErr(fmt.Errorf("flaresolverr unreachable: %w", err))
		return res
	}
	defer func() { _ = resp.Body.Close() }()

	// The FlareSolverr envelope wraps the rendered page in JSON, so it can be
	// a little larger than the page itself; twice the body cap plus 1 MiB of
	// slack bounds memory without rejecting a page that fits the cap. One byte
	// past that bound means the render cannot be under the cap anyway, and the
	// read is an error, never a truncated success.
	limit := int64(f.maxBytes())*2 + 1<<20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		res.Err = f.redactErr(fmt.Errorf("flaresolverr read failed: %w", err))
		return res
	}
	if int64(len(raw)) > limit {
		res.Err = fmt.Errorf("HTTP %d: %w: rendered body exceeds %d-byte cap", resp.StatusCode, ErrTooLarge, f.maxBytes())
		return res
	}

	var fr flareResponse
	if err := json.Unmarshal(raw, &fr); err != nil {
		res.Err = fmt.Errorf("flaresolverr bad response: %w", err)
		res.Status = resp.StatusCode
		return res
	}
	if fr.Status != "ok" {
		res.Err = fmt.Errorf("flaresolverr error: %s", redactCreds(fr.Message))
		res.Status = fr.Solution.Status
		return res
	}

	res.Status = fr.Solution.Status
	res.FinalURL = fr.Solution.URL
	res.Body = []byte(fr.Solution.Response)
	res.Bytes = len(res.Body)
	res.ContentType = "text/html" // FlareSolverr returns rendered HTML
	// The rendered page obeys the same cap as a direct response: a render
	// bigger than the cap is a failed fetch, never a truncated success.
	if res.Bytes > f.maxBytes() {
		res.Err = fmt.Errorf("HTTP %d: %w: rendered body exceeds %d-byte cap", res.Status, ErrTooLarge, f.maxBytes())
		res.Body, res.Bytes = nil, 0
	}
	return res
}
