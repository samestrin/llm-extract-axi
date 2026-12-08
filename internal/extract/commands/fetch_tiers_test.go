package commands

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// These tests defend the fetch tiers at the command level: the flags, the
// env vars, the usage errors for a forced tier with no URL, the tier field
// in the envelope, and the rule that no output ever carries proxy
// credentials. Everything runs against local httptest fakes; there is no
// network.

// flareJSONStub is a fake FlareSolverr that records whether it was hit and
// serves the given rendered body.
func flareJSONStub(t *testing.T, hit *bool, body string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hit != nil {
			*hit = true
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"status":"ok","message":"","solution":{"url":%q,"status":200,"response":%q}}`, "https://target/", body)
	}))
}

// Defends the forced-tier usage errors: --via proxy with no URL is exit 2
// naming FETCH_PROXY_URL and --proxy, before any request is made.
func TestFetchCmdViaProxyWithoutURLIsUsageError(t *testing.T) {
	var hits int
	srv := pageServer(t, http.StatusOK, "x")
	// A server that would be hit if the fetch ran.
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
	})
	code, out, errOut := runFetchCmd(t, srv.URL, "--via", "proxy")
	if code != 2 || hits != 0 {
		t.Fatalf("code=%d hits=%d out=%q err=%q", code, hits, out, errOut)
	}
	for _, want := range []string{"--via proxy", "FETCH_PROXY_URL", "--proxy"} {
		if !strings.Contains(out, want) {
			t.Errorf("error does not name %q: %q", want, out)
		}
	}
}

// Defends the forced-tier usage errors: --via flaresolverr with no URL is
// exit 2 naming FETCH_FLARESOLVERR_URL and --flaresolverr.
func TestFetchCmdViaFlareSolverrWithoutURLIsUsageError(t *testing.T) {
	srv := pageServer(t, http.StatusOK, "x")
	code, out, errOut := runFetchCmd(t, srv.URL, "--via", "flaresolverr")
	if code != 2 {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	for _, want := range []string{"--via flaresolverr", "FETCH_FLARESOLVERR_URL", "--flaresolverr"} {
		if !strings.Contains(out, want) {
			t.Errorf("error does not name %q: %q", want, out)
		}
	}
}

// Defends the mode check: an unknown --via value is a usage error (exit 2),
// never silently read as auto.
func TestFetchCmdViaBogusIsUsageError(t *testing.T) {
	srv := pageServer(t, http.StatusOK, "x")
	code, out, errOut := runFetchCmd(t, srv.URL, "--via", "bogus")
	if code != 2 || !strings.Contains(out, "--via") || !fetchError(out, errOut) {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
}

// Defends the escalation at the command level: a challenge page with a
// FlareSolverr endpoint configured is rendered by it, and the envelope
// reports tier flaresolverr with the rendered body.
func TestFetchCmdChallengeEscalatesToFlareSolverr(t *testing.T) {
	srv := pageServer(t, http.StatusForbidden, "<title>Just a moment...</title>")
	flareHit := false
	flare := flareJSONStub(t, &flareHit, "SOLVED")
	t.Cleanup(flare.Close)

	code, out, errOut := runFetchCmd(t, srv.URL, "--flaresolverr", flare.URL, "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	if !flareHit {
		t.Fatal("FlareSolverr was not invoked")
	}
	var got FetchResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("not JSON: %q", out)
	}
	if got.Tier != "flaresolverr" || got.Body == nil || *got.Body != "SOLVED" {
		t.Errorf("bad payload: %+v", got)
	}
}

// Defends the blocked escalation at the command level: an IP-level block
// (429) is retried through the proxy from FETCH_PROXY_URL, and the envelope
// reports tier proxy.
func TestFetchCmdBlockedEscalatesToProxyFromEnv(t *testing.T) {
	srv := pageServer(t, http.StatusTooManyRequests, "rate limited")
	proxyHit := false
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHit = true
		_, _ = fmt.Fprint(w, "VIAPROXY")
	}))
	t.Cleanup(proxy.Close)

	t.Setenv("FETCH_PROXY_URL", proxy.URL)
	code, out, errOut := runFetchCmd(t, srv.URL, "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	if !proxyHit {
		t.Fatal("the proxy was not invoked")
	}
	var got FetchResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("not JSON: %q", out)
	}
	if got.Tier != "proxy" || got.Body == nil || *got.Body != "VIAPROXY" {
		t.Errorf("bad payload: %+v", got)
	}
}

// Defends flag-over-env: --proxy beats FETCH_PROXY_URL, so the env value's
// server is never used.
func TestFetchCmdProxyFlagOverridesEnv(t *testing.T) {
	srv := pageServer(t, http.StatusTooManyRequests, "rate limited")
	envHit, flagHit := false, false
	envProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		envHit = true
	}))
	t.Cleanup(envProxy.Close)
	flagProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flagHit = true
		_, _ = fmt.Fprint(w, "VIAPROXY")
	}))
	t.Cleanup(flagProxy.Close)

	t.Setenv("FETCH_PROXY_URL", envProxy.URL)
	code, out, errOut := runFetchCmd(t, srv.URL, "--proxy", flagProxy.URL, "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	if envHit || !flagHit {
		t.Errorf("env proxy hit=%v, flag proxy hit=%v", envHit, flagHit)
	}
	var got FetchResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("not JSON: %q", out)
	}
	if got.Tier != "proxy" {
		t.Errorf("tier = %q, want proxy", got.Tier)
	}
}

// Defends --no-fallback as the alias for --via direct: a challenge page with
// FlareSolverr configured still fails as the direct-tier error, and the
// renderer is never invoked.
func TestFetchCmdNoFallbackSkipsTheLadder(t *testing.T) {
	srv := pageServer(t, http.StatusForbidden, "<title>Just a moment...</title>")
	flareHit := false
	flare := flareJSONStub(t, &flareHit, "SOLVED")
	t.Cleanup(flare.Close)

	t.Setenv("FETCH_FLARESOLVERR_URL", flare.URL)
	code, out, errOut := runFetchCmd(t, srv.URL, "--no-fallback")
	if code == 0 || !strings.Contains(out, "needs a browser") || !fetchError(out, errOut) {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	if flareHit {
		t.Error("--no-fallback still reached FlareSolverr")
	}
}

// Defends the auto default with nothing configured: the challenge page from
// before the ladder, the same error, the same tier.
func TestFetchCmdAutoWithoutTiersStaysDirect(t *testing.T) {
	srv := pageServer(t, http.StatusForbidden, "<title>Just a moment...</title>")
	code, out, errOut := runFetchCmd(t, srv.URL, "--json")
	if code == 0 || !fetchError(out, errOut) {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	if !strings.Contains(out, "needs a browser") {
		t.Errorf("error does not say a browser is needed: %q", out)
	}
}

// Defends the credential rule end to end: a malformed proxy URL with a
// password fails without ever printing the password, under --plain and
// --json alike.
func TestFetchCmdProxyCredentialsNeverPrinted(t *testing.T) {
	srv := pageServer(t, http.StatusTooManyRequests, "rate limited")
	const secret = "s3cr3t-p4ss"
	// A control character makes the URL unparseable, so the error path that
	// once echoed the raw URL is the one taken.
	badProxy := "http://user:" + secret + "\x7f@proxy.example.com:80"
	t.Setenv("FETCH_PROXY_URL", badProxy)

	for _, args := range [][]string{{srv.URL}, {srv.URL, "--json"}} {
		code, out, errOut := runFetchCmd(t, args...)
		if code == 0 || !fetchError(out, errOut) {
			t.Fatalf("%v: code=%d out=%q err=%q", args, code, out, errOut)
		}
		if strings.Contains(out, secret) {
			t.Errorf("%v: output leaked the proxy password: %q", args, out)
		}
		if strings.Contains(errOut, secret) {
			t.Errorf("%v: stderr leaked the proxy password: %q", args, errOut)
		}
	}
}

// Defends the credential rule on the FlareSolverr path: an endpoint with a
// password that cannot be reached fails with an error that names the failure
// but never the password.
func TestFetchCmdFlareSolverrCredentialsNeverPrinted(t *testing.T) {
	srv := pageServer(t, http.StatusForbidden, "<title>Just a moment...</title>")
	const secret = "s3cr3t-p4ss"
	t.Setenv("FETCH_FLARESOLVERR_URL", "http://user:"+secret+"@127.0.0.1:1")

	code, out, errOut := runFetchCmd(t, srv.URL)
	if code == 0 || !fetchError(out, errOut) {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	if strings.Contains(out, secret) || strings.Contains(errOut, secret) {
		t.Errorf("output leaked the FlareSolverr password: out=%q err=%q", out, errOut)
	}
	if !strings.Contains(out, "flaresolverr") {
		t.Errorf("error does not name the flaresolverr failure: %q", out)
	}
}

// Defends the credential rule end to end on the FlareSolverr error-message
// path: FlareSolverr is a third party whose message can echo the proxy it was
// given (ERR_PROXY_* failures quote the URL, credentials included), and no
// command output may print the password.
func TestFetchCmdFlareSolverrErrorMessageNeverPrinted(t *testing.T) {
	srv := pageServer(t, http.StatusForbidden, "<title>Just a moment...</title>")
	const secret = "s3cr3t-p4ss"
	flare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = fmt.Fprintf(w, `{"status":"error","message":"ERR_PROXY_CONNECTION_FAILED: could not connect to http://user:%s@proxy.example.com:8080"}`, secret)
	}))
	t.Cleanup(flare.Close)

	for _, args := range [][]string{
		{srv.URL, "--flaresolverr", flare.URL},
		{srv.URL, "--flaresolverr", flare.URL, "--json"},
	} {
		code, out, errOut := runFetchCmd(t, args...)
		if code == 0 || !fetchError(out, errOut) {
			t.Fatalf("%v: code=%d out=%q err=%q", args, code, out, errOut)
		}
		if strings.Contains(out, secret) || strings.Contains(errOut, secret) {
			t.Errorf("%v: output leaked the FlareSolverr proxy password: out=%q err=%q", args, out, errOut)
		}
		if !strings.Contains(out, "user:***@proxy.example.com:8080") {
			t.Errorf("%v: error does not carry the masked proxy URL: %q", args, out)
		}
	}
}

// Defends --via flaresolverr with --flaresolverr: the renderer is forced even
// though the direct tier would succeed, and the envelope says which tier
// served the page.
func TestFetchCmdViaFlareSolverrForced(t *testing.T) {
	srv := pageServer(t, http.StatusOK, "DIRECT")
	flareHit := false
	flare := flareJSONStub(t, &flareHit, "RENDERED")
	t.Cleanup(flare.Close)

	code, out, errOut := runFetchCmd(t, srv.URL, "--via", "flaresolverr", "--flaresolverr", flare.URL, "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	if !flareHit {
		t.Fatal("the renderer was not invoked")
	}
	var got FetchResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("not JSON: %q", out)
	}
	if got.Tier != "flaresolverr" || got.Body == nil || *got.Body != "RENDERED" {
		t.Errorf("bad payload: %+v", got)
	}
}

// Defends the --plain tier line under --output: it names the tier that saved
// the file, here the proxy.
func TestFetchCmdPlainOutputNamesTheTier(t *testing.T) {
	srv := pageServer(t, http.StatusTooManyRequests, "rate limited")
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "VIAPROXY")
	}))
	t.Cleanup(proxy.Close)

	dir := t.TempDir()
	path := dir + "/page.txt"
	code, out, errOut := runFetchCmd(t, srv.URL, "--proxy", proxy.URL, "--output", path)
	if code != 0 {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	if !strings.Contains(out, "via proxy") {
		t.Errorf("Saved line does not name the tier: %q", out)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "VIAPROXY" {
		t.Errorf("file=%q err=%v", b, err)
	}
}

// flarePayload is the part of the FlareSolverr request.get payload the
// probes decode: the proxy the browser was told to egress through, with its
// credentials split into the separate fields.
type flarePayload struct {
	Proxy *struct {
		URL      string `json:"url"`
		Username string `json:"username"`
		Password string `json:"password"`
	} `json:"proxy"`
}

// capturingFlareStub is a fake FlareSolverr that records the payload it
// received and answers ok.
func capturingFlareStub(t *testing.T, got *flarePayload) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"status":"ok","message":"","solution":{"url":"https://target/","status":200,"response":"OK"}}`)
	}))
}
