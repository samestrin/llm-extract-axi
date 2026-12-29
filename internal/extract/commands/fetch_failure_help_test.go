package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// Defends AXI principle 9 on a failed fetch (EST-8204 item 2): the first help[]
// line names the fix for this failure, not only "run --help", which says
// nothing about a 404, a dead host or a body over the cap. The usage line
// stays last, so a caller that wants the flag list still has it.
func TestFetchFailureHelpNamesTheFix(t *testing.T) {
	t.Setenv("FETCH_MAX_RETRIES", "0")
	gone := pageServer(t, http.StatusNotFound, "gone")
	broken := pageServer(t, http.StatusInternalServerError, "oops")
	challenge := pageServer(t, http.StatusForbidden, "<title>Just a moment...</title>")
	big := pageServer(t, http.StatusOK, strings.Repeat("x", 64))
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()

	// msg is the start of the reason the message must carry: since Epic 33
	// every failed read names its tier first, and the help[] step must still
	// be chosen from the failure itself, not from that text.
	cases := []struct {
		name string
		args []string
		want string
		msg  string
	}{
		{"HTTP 404", []string{"fetch", gone.URL}, "Check the URL", "direct tier: HTTP 404"},
		{"HTTP 500", []string{"fetch", broken.URL}, "--retries", "direct tier: HTTP 500"},
		{"challenge page", []string{"fetch", challenge.URL}, "browser", "direct tier: "},
		{"over the cap", []string{"fetch", big.URL, "--max-bytes", "8"}, "--max-bytes", "direct tier: "},
		{"connection refused", []string{"fetch", deadURL}, "--timeout", "direct tier: "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, _ := runCLI(t, tc.args...)
			if code != 1 {
				t.Errorf("exit %d, want 1", code)
			}
			doc := axiError(t, stdout)
			if msg, _ := doc["message"].(string); !strings.Contains(msg, tc.msg) {
				t.Errorf("message %q does not carry %q", msg, tc.msg)
			}
			help := strs(t, doc, "help")
			if len(help) < 2 {
				t.Fatalf("help %q: want a specific step and the usage line", help)
			}
			if !strings.Contains(help[0], tc.want) {
				t.Errorf("help[0] %q does not mention %q", help[0], tc.want)
			}
			if strings.Contains(help[0], "--help") {
				t.Errorf("help[0] %q is the generic usage line, not a fix", help[0])
			}
			if !strings.Contains(help[len(help)-1], "fetch --help") {
				t.Errorf("last help line %q is not the usage line", help[len(help)-1])
			}
		})
	}
}

// failedReadMessage runs one URL command against target with --json and
// returns the reason it printed, failing the test unless the run exited 1.
// fetch puts the reason under "message"; the extract commands under "error".
func failedReadMessage(t *testing.T, command, target string) string {
	t.Helper()
	var args []string
	switch command {
	case "fetch":
		args = []string{"fetch", target}
	case "extract-relevant":
		args = []string{"extract-relevant", "--path", target, "--context", "c"}
	default:
		args = []string{"extract-links", "--url", target}
	}
	code, out, _ := runCLI(t, append(args, "--json")...)
	if code != 1 {
		t.Fatalf("%s: exit %d, want 1:\n%s", command, code, out)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%s: not JSON: %v\n%s", command, err, out)
	}
	key := "error"
	if command == "fetch" {
		key = "message"
	}
	msg, _ := doc[key].(string)
	return msg
}

// Defends naming the tier on every failed URL read (Epic 33): a direct 403
// with no fallback configured and a configured proxy that also fails read as
// the same "HTTP <n>" unless the error says which tier gave up, and a caller
// deciding whether to fix the proxy or the URL needs to know which.
func TestFailedURLReadNamesItsTierInEveryCommand(t *testing.T) {
	for _, command := range []string{"fetch", "extract-relevant", "extract-links"} {
		t.Run(command+"/direct", func(t *testing.T) {
			t.Setenv("FETCH_MAX_RETRIES", "0")
			t.Setenv("FETCH_PROXY_URL", "")
			t.Setenv("FETCH_FLARESOLVERR_URL", "")
			pointExtractRelevantAt(t, fakeLLM(t, func(string) string { return "unused" }))
			direct := pageServer(t, http.StatusForbidden, "blocked")

			if msg := failedReadMessage(t, command, direct.URL); !strings.Contains(msg, "direct tier: HTTP 403") {
				t.Errorf("a direct 403 reads %q, want it to name the direct tier", msg)
			}
		})
		t.Run(command+"/proxy", func(t *testing.T) {
			t.Setenv("FETCH_MAX_RETRIES", "0")
			t.Setenv("FETCH_FLARESOLVERR_URL", "")
			pointExtractRelevantAt(t, fakeLLM(t, func(string) string { return "unused" }))
			direct := pageServer(t, http.StatusForbidden, "blocked")
			var proxyHits atomic.Int32
			proxy := countingRemoteServer(t, &proxyHits, http.StatusBadGateway, "proxy failed")
			t.Setenv("FETCH_PROXY_URL", proxy.URL)

			msg := failedReadMessage(t, command, direct.URL)
			if !strings.Contains(msg, "proxy tier: HTTP 502") {
				t.Errorf("a failed proxy read reads %q, want it to name the proxy tier", msg)
			}
			if strings.Contains(msg, "direct tier") {
				t.Errorf("a failed proxy read %q names the direct tier as well", msg)
			}
			if proxyHits.Load() == 0 {
				t.Error("the read never reached the configured proxy")
			}
		})
	}
}

// Defends classifying a failed read by its status and errors.Is, not by its
// message: with the proxy tier named first, fetch must still pick the 5xx
// step for the proxy's 502, and each URL command must still exit 1.
func TestProxyTierFailureKeepsItsHelpStep(t *testing.T) {
	t.Setenv("FETCH_MAX_RETRIES", "0")
	t.Setenv("FETCH_FLARESOLVERR_URL", "")
	direct := pageServer(t, http.StatusForbidden, "blocked")
	proxy := pageServer(t, http.StatusBadGateway, "proxy failed")
	t.Setenv("FETCH_PROXY_URL", proxy.URL)

	code, stdout, _ := runCLI(t, "fetch", direct.URL)
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	help := strs(t, axiError(t, stdout), "help")
	if len(help) == 0 || !strings.Contains(help[0], "--retries") {
		t.Errorf("help %q: want the 5xx step for the proxy's 502", help)
	}
}

// Defends the help[] step of a redirect that cannot be followed: a loop and a
// 3xx with no usable Location both fell through to the slow-host step, and
// neither a longer --timeout nor more --retries changes where a server
// redirects, so the step sent the caller in a circle. A 304 is here because
// its step must not claim a missing Location, only the redirect.
func TestRedirectFailureHelpNamesTheRedirect(t *testing.T) {
	t.Setenv("FETCH_MAX_RETRIES", "0")
	t.Setenv("FETCH_PROXY_URL", "")
	t.Setenv("FETCH_FLARESOLVERR_URL", "")
	redirect := func(status int, location string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if location != "" {
				w.Header().Set("Location", location)
			}
			w.WriteHeader(status)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}

	cases := []struct {
		name string
		url  string
		msg  string
		want string
	}{
		{"loop", redirect(http.StatusFound, "/loop"), "stopped after 10 redirects", "10 redirects"},
		{"no Location", redirect(http.StatusFound, ""), "HTTP 302", "HTTP 302"},
		{"Location that does not parse", redirect(http.StatusFound, "http://[bad"), "failed to parse Location header", "redirect"},
		{"304", redirect(http.StatusNotModified, ""), "HTTP 304", "HTTP 304"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, _ := runCLI(t, "fetch", tc.url)
			if code != 1 {
				t.Errorf("exit %d, want 1", code)
			}
			doc := axiError(t, stdout)
			if msg, _ := doc["message"].(string); !strings.Contains(msg, tc.msg) {
				t.Errorf("message %q does not carry %q", msg, tc.msg)
			}
			help := strs(t, doc, "help")
			for _, line := range help {
				if strings.Contains(line, "--timeout") || strings.Contains(line, "--retries") {
					t.Errorf("help %q names a flag that cannot fix a redirect", line)
				}
			}
			for _, want := range []string{tc.want, "redirect", "the same request will fail again"} {
				if !strings.Contains(help[0], want) {
					t.Errorf("help[0] %q does not carry %q", help[0], want)
				}
			}
			if strings.Contains(help[0], "Location") {
				t.Errorf("help[0] %q blames the Location, which a 300 or 304 can carry", help[0])
			}
		})
	}
}

// Defends the other side: a redirect that was followed to a host that does not
// answer is a network failure, so it keeps the step that names --timeout.
func TestRedirectToADeadHostKeepsTheNetworkStep(t *testing.T) {
	t.Setenv("FETCH_MAX_RETRIES", "0")
	t.Setenv("FETCH_PROXY_URL", "")
	t.Setenv("FETCH_FLARESOLVERR_URL", "")
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	srv := httptest.NewServer(http.RedirectHandler(deadURL, http.StatusFound))
	t.Cleanup(srv.Close)

	code, stdout, _ := runCLI(t, "fetch", srv.URL)
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if help := strs(t, axiError(t, stdout), "help"); !strings.Contains(help[0], "--timeout") {
		t.Errorf("help[0] %q: want the network step for a dead redirect target", help[0])
	}
}
