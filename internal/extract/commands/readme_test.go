package commands

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samestrin/llm-extract-axi/v2/internal/support/fetch"
)

// readmeSection returns the README text between a "## heading" and the next
// "## " heading.
func readmeSection(t *testing.T, heading string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "README.md"))
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	_, rest, ok := strings.Cut(string(data), "\n## "+heading+"\n")
	if !ok {
		t.Fatalf("README.md has no %q section", heading)
	}
	body, _, _ := strings.Cut(rest, "\n## ")
	return body
}

var (
	readmeInvocation = regexp.MustCompile(`llm-extract\s+([a-z][a-z-]*)([^\x60\n]*)`)
	readmeFlag       = regexp.MustCompile(`(?:^|\s)(--[a-z][a-z-]*|-[a-zA-Z])\b`)
)

// flagListed reports whether help lists flag in its Flags section. A bare
// substring match would pass on a flag that survives only in an Examples line.
func flagListed(help, flag string) bool {
	re := regexp.MustCompile(`(?m)^\s+(-[a-zA-Z], )?` + regexp.QuoteMeta(flag) + `(?:\s|=|$)`)
	if !strings.HasPrefix(flag, "--") {
		re = regexp.MustCompile(`(?m)^\s+` + regexp.QuoteMeta(flag) + `, --`)
	}
	return re.MatchString(help)
}

// TestReadmeUsageFlagsAppearInHelp defends the README against drifting from
// the code: every flag the Usage section names for a command must appear in
// that command's --help, so renaming a flag in code turns this red. It drives
// the command tree in process through run, not a built binary.
func TestReadmeUsageFlagsAppearInHelp(t *testing.T) {
	usage := readmeSection(t, "Usage")
	help := map[string]string{}
	helpFor := func(cmd string) string {
		if h, ok := help[cmd]; ok {
			return h
		}
		var out, errb bytes.Buffer
		if code := run([]string{cmd, "--help"}, &out, &errb); code != 0 {
			t.Fatalf("%s --help exited %d: %s", cmd, code, errb.String())
		}
		help[cmd] = out.String()
		return help[cmd]
	}
	checked := 0
	for _, m := range readmeInvocation.FindAllStringSubmatch(usage, -1) {
		cmd, rest := m[1], m[2]
		if cmd == "" {
			continue
		}
		h := helpFor(cmd)
		for _, f := range readmeFlag.FindAllStringSubmatch(rest, -1) {
			checked++
			if f[1] == "--axi" {
				continue // global flag, checked against the root below
			}
			if !flagListed(h, f[1]) {
				t.Errorf("README names %s for %q but `%s --help` does not list it", f[1], cmd, cmd)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no flags found in the README Usage section; the parser matched nothing")
	}
	var out, errb bytes.Buffer
	if code := run([]string{"--help"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "--axi") {
		t.Errorf("README names --axi but root --help (exit %d) does not list it", code)
	}
}

// readmeConfigEnvVars returns the variable names the README Configuration
// table documents, in table order. The table is the oracle: an independent doc
// contract, not a restatement of the code.
func readmeConfigEnvVars(t *testing.T) []string {
	t.Helper()
	cfg := readmeSection(t, "Configuration")
	var names []string
	for _, line := range strings.Split(cfg, "\n") {
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		cell, _, _ := strings.Cut(strings.TrimPrefix(line, "|"), "|")
		for _, m := range regexp.MustCompile("`([A-Z][A-Z0-9_]+)`").FindAllStringSubmatch(cell, -1) {
			names = append(names, m[1])
		}
	}
	if len(names) == 0 {
		t.Fatal("no env vars found in the README Configuration table")
	}
	return names
}

// modelCall is what one request to the fake model endpoint carried.
type modelCall struct{ auth, model string }

// recordingLLM stands in for the model endpoint and records the authorization
// and model of the last call, plus how many calls arrived, so a probe can prove
// a variable reached the request rather than merely appearing in source.
func recordingLLM(t *testing.T) (*httptest.Server, *atomic.Value, *atomic.Int32) {
	t.Helper()
	var last atomic.Value
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		last.Store(modelCall{auth: r.Header.Get("Authorization"), model: req.Model})
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"a passage"}}]}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &last, &calls
}

// extractOneFile runs extract-relevant over a one-file source through the real
// command tree, so a probe observes what a run does, not what a loader returns.
func extractOneFile(t *testing.T) (code int, stdout, stderr string) {
	t.Helper()
	src := filepath.Join(t.TempDir(), "doc.md")
	if err := os.WriteFile(src, []byte("body\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return runCLI(t, "extract-relevant", "--path", src, "--context", "c", "--json")
}

// probeAPIKey proves one key variable is read: with neither key set the run
// fails before any model call, and with this one set the call carries it. A
// name that survived only in an error message would pass the second half and
// fail the first.
func probeAPIKey(t *testing.T, name, value string) {
	t.Helper()
	noAPIKey(t)
	srv, last, calls := recordingLLM(t)
	t.Setenv("OPENAI_BASE_URL", srv.URL)
	t.Setenv("OPENAI_MODEL", "probe-model")

	code, out, stderr := extractOneFile(t)
	if code == 0 || !strings.Contains(out, "API key") || stderr != "" {
		t.Fatalf("with no key set the run exited %d, want a failure naming the API key on stdout: %q %q", code, out, stderr)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("the run reached the model %d times with no key set", n)
	}

	t.Setenv(name, value)
	if code, out, stderr := extractOneFile(t); code != 0 {
		t.Fatalf("with %s set the run exited %d: %s %s", name, code, out, stderr)
	}
	call, _ := last.Load().(modelCall)
	if want := "Bearer " + value; call.auth != want {
		t.Errorf("%s did not reach the model call: Authorization = %q, want %q", name, call.auth, want)
	}
}

// probeBaseURL proves OPENAI_BASE_URL selects the endpoint: two fake endpoints,
// and each is reached only while the variable names it. Nothing here can fall
// back to a real endpoint, because the variable is always set to a fake.
func probeBaseURL(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-probe")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("OPENAI_MODEL", "probe-model")
	a, _, aCalls := recordingLLM(t)
	b, _, bCalls := recordingLLM(t)

	t.Setenv("OPENAI_BASE_URL", a.URL)
	if code, out, stderr := extractOneFile(t); code != 0 {
		t.Fatalf("the run exited %d: %s %s", code, out, stderr)
	}
	if aCalls.Load() != 1 || bCalls.Load() != 0 {
		t.Errorf("OPENAI_BASE_URL=%s did not select the endpoint: first got %d calls, second %d", a.URL, aCalls.Load(), bCalls.Load())
	}

	t.Setenv("OPENAI_BASE_URL", b.URL)
	if code, out, stderr := extractOneFile(t); code != 0 {
		t.Fatalf("the run exited %d: %s %s", code, out, stderr)
	}
	if bCalls.Load() != 1 {
		t.Errorf("OPENAI_BASE_URL=%s was not used: the second endpoint got %d calls, want 1", b.URL, bCalls.Load())
	}
}

// probeModel proves OPENAI_MODEL names the model a run asks for: two values,
// each observed in the request body, so a hard-coded model cannot pass.
func probeModel(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-probe")
	t.Setenv("ANTHROPIC_API_KEY", "")
	srv, last, _ := recordingLLM(t)
	t.Setenv("OPENAI_BASE_URL", srv.URL)
	for _, want := range []string{"probe-model-a", "probe-model-b"} {
		t.Setenv("OPENAI_MODEL", want)
		if code, out, stderr := extractOneFile(t); code != 0 {
			t.Fatalf("the run exited %d: %s %s", code, out, stderr)
		}
		call, _ := last.Load().(modelCall)
		if call.model != want {
			t.Errorf("OPENAI_MODEL=%q did not reach the model call: model = %q", want, call.model)
		}
	}
}

// probeFetchMaxBytes proves FETCH_MAX_BYTES caps what a fetch reads: the same
// page is an error under a small cap and a success under a larger one.
func probeFetchMaxBytes(t *testing.T) {
	body := strings.Repeat("x", 64)
	srv := pageServer(t, http.StatusOK, body)

	t.Setenv("FETCH_MAX_BYTES", "16")
	code, out, stderr := runCLI(t, "fetch", srv.URL, "--plain")
	if code == 0 || !strings.Contains(out, "size cap") || stderr != "" {
		t.Errorf("a body over FETCH_MAX_BYTES=16 exited %d, want a size-cap error: %s %s", code, out, stderr)
	}

	t.Setenv("FETCH_MAX_BYTES", "4096")
	code, out, stderr = runCLI(t, "fetch", srv.URL, "--plain")
	if code != 0 || out != body {
		t.Errorf("a body under FETCH_MAX_BYTES=4096 exited %d with %q, want the whole page: %s", code, out, stderr)
	}
}

// probeFetchTimeout proves FETCH_TIMEOUT bounds one attempt: a page slower
// than one second fails at FETCH_TIMEOUT=1 and succeeds at 5. Retries are off
// so the probe costs one attempt, not three.
func probeFetchTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(1100 * time.Millisecond)
		_, _ = w.Write([]byte("slow page"))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("FETCH_MAX_RETRIES", "0")

	t.Setenv("FETCH_TIMEOUT", "1")
	code, out, stderr := runCLI(t, "fetch", srv.URL, "--plain")
	if code == 0 || !strings.HasPrefix(out, "Error: ") || stderr != "" {
		t.Errorf("a page slower than FETCH_TIMEOUT=1 exited %d, want a timeout error: %s %s", code, out, stderr)
	}

	t.Setenv("FETCH_TIMEOUT", "5")
	code, out, stderr = runCLI(t, "fetch", srv.URL, "--plain")
	if code != 0 || out != "slow page" {
		t.Errorf("the same page under FETCH_TIMEOUT=5 exited %d with %q, want the whole page: %s", code, out, stderr)
	}
}

// probeFetchMaxRetries proves FETCH_MAX_RETRIES sets the attempt count on a
// retryable status: 0 means one request, 1 means two.
func probeFetchMaxRetries(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	for _, tc := range []struct {
		retries string
		want    int32
	}{{"0", 1}, {"1", 2}} {
		hits.Store(0)
		t.Setenv("FETCH_MAX_RETRIES", tc.retries)
		if code, _, _ := runCLI(t, "fetch", srv.URL); code == 0 {
			t.Errorf("a 500 page exited 0 with FETCH_MAX_RETRIES=%s", tc.retries)
		}
		if got := hits.Load(); got != tc.want {
			t.Errorf("FETCH_MAX_RETRIES=%s made %d attempts, want %d", tc.retries, got, tc.want)
		}
	}
}

// probeFetchUserAgent proves FETCH_USER_AGENT sets the request's User-Agent,
// and that unsetting it returns the built-in default rather than sticking.
func probeFetchUserAgent(t *testing.T) {
	var ua atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua.Store(r.UserAgent())
		_, _ = w.Write([]byte("page"))
	}))
	t.Cleanup(srv.Close)

	const probeUA = "readme-probe-agent"
	t.Setenv("FETCH_USER_AGENT", probeUA)
	if code, out, stderr := runCLI(t, "fetch", srv.URL, "--plain"); code != 0 || out != "page" {
		t.Fatalf("fetch exited %d with %q: %s", code, out, stderr)
	}
	if got, _ := ua.Load().(string); got != probeUA {
		t.Errorf("FETCH_USER_AGENT did not reach the request: User-Agent = %q, want %q", got, probeUA)
	}

	t.Setenv("FETCH_USER_AGENT", "")
	if code, out, stderr := runCLI(t, "fetch", srv.URL, "--plain"); code != 0 || out != "page" {
		t.Fatalf("fetch exited %d with %q: %s", code, out, stderr)
	}
	if got, _ := ua.Load().(string); got != fetch.DefaultUserAgent {
		t.Errorf("with FETCH_USER_AGENT unset the request used %q, want the default %q", got, fetch.DefaultUserAgent)
	}
}

// probeFetchProxyURL proves FETCH_PROXY_URL routes a blocked fetch through
// the proxy: a 429 on the direct tier comes back as the proxy's page with
// tier proxy.
func probeFetchProxyURL(t *testing.T) {
	target := pageServer(t, http.StatusTooManyRequests, "rate limited")
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "VIAPROXY")
	}))
	t.Cleanup(proxy.Close)

	t.Setenv("FETCH_PROXY_URL", proxy.URL)
	code, out, stderr := runCLI(t, "fetch", target.URL, "--plain")
	if code != 0 || out != "VIAPROXY" {
		t.Errorf("a blocked fetch under FETCH_PROXY_URL exited %d with %q, want the proxy's page: %s", code, out, stderr)
	}
}

// probeFetchFlareSolverrURL proves FETCH_FLARESOLVERR_URL renders a challenge
// page: the 403 interstitial comes back as the renderer's body.
func probeFetchFlareSolverrURL(t *testing.T) {
	target := pageServer(t, http.StatusForbidden, "<title>Just a moment...</title>")
	flareHit := false
	flare := flareJSONStub(t, &flareHit, "RENDERED")
	t.Cleanup(flare.Close)

	t.Setenv("FETCH_FLARESOLVERR_URL", flare.URL)
	code, out, stderr := runCLI(t, "fetch", target.URL, "--plain")
	if code != 0 || out != "RENDERED" {
		t.Errorf("a challenge page under FETCH_FLARESOLVERR_URL exited %d with %q, want the render: %s", code, out, stderr)
	}
	if !flareHit {
		t.Error("FETCH_FLARESOLVERR_URL did not reach the renderer")
	}
}

// probeFetchFlareSolverrProxyURL proves FETCH_FLARESOLVERR_PROXY_URL routes
// only the render: FlareSolverr receives it as the proxy for the browser,
// with the credentials split into the separate fields.
func probeFetchFlareSolverrProxyURL(t *testing.T) {
	var got flarePayload
	flare := capturingFlareStub(t, &got)
	t.Cleanup(flare.Close)

	t.Setenv("FETCH_FLARESOLVERR_URL", flare.URL)
	t.Setenv("FETCH_FLARESOLVERR_PROXY_URL", "http://user:pass@relay:8899")
	if code, _, stderr := runCLI(t, "fetch", "https://probe.target/", "--via", "flaresolverr"); code != 0 || stderr != "" {
		t.Fatalf("forced render exited %d: %s", code, stderr)
	}
	if got.Proxy == nil || got.Proxy.URL != "http://relay:8899" || got.Proxy.Username != "user" || got.Proxy.Password != "pass" {
		t.Errorf("FETCH_FLARESOLVERR_PROXY_URL did not reach the render as split fields: %+v", got.Proxy)
	}
}

// probeFetchFlareSolverrNoProxy proves FETCH_FLARESOLVERR_NO_PROXY=1 keeps the
// render direct even with a proxy configured.
func probeFetchFlareSolverrNoProxy(t *testing.T) {
	var got flarePayload
	flare := capturingFlareStub(t, &got)
	t.Cleanup(flare.Close)

	t.Setenv("FETCH_FLARESOLVERR_URL", flare.URL)
	t.Setenv("FETCH_PROXY_URL", "http://user:pass@proxy:80")
	t.Setenv("FETCH_FLARESOLVERR_NO_PROXY", "1")
	if code, _, stderr := runCLI(t, "fetch", "https://probe.target/", "--via", "flaresolverr"); code != 0 || stderr != "" {
		t.Fatalf("forced render exited %d: %s", code, stderr)
	}
	if got.Proxy != nil {
		t.Errorf("FETCH_FLARESOLVERR_NO_PROXY=1 still sent a render proxy: %+v", got.Proxy)
	}
}

// TestReadmeConfigurationEnvVarsAreRead defends the Configuration table: every
// environment variable it names must change what a run does. Each probe sets
// the variable, drives the real command tree through run against a fake
// endpoint, and observes the effect -- the key or model the request carried,
// the endpoint it reached, the cap, timeout, attempt count or User-Agent a
// fetch used.
//
// It replaces a grep for the quoted name in non-test source, which a name
// surviving only in a comment or an error message passed: removing the
// os.Getenv reads while keeping ErrAPIKeyRequired's text left it green while
// the documented variable stopped working (release gate F1).
func TestReadmeConfigurationEnvVarsAreRead(t *testing.T) {
	probes := map[string]func(*testing.T){
		"OPENAI_API_KEY":               func(t *testing.T) { probeAPIKey(t, "OPENAI_API_KEY", "sk-openai-probe") },
		"ANTHROPIC_API_KEY":            func(t *testing.T) { probeAPIKey(t, "ANTHROPIC_API_KEY", "sk-anthropic-probe") },
		"OPENAI_BASE_URL":              probeBaseURL,
		"OPENAI_MODEL":                 probeModel,
		"FETCH_MAX_BYTES":              probeFetchMaxBytes,
		"FETCH_TIMEOUT":                probeFetchTimeout,
		"FETCH_MAX_RETRIES":            probeFetchMaxRetries,
		"FETCH_USER_AGENT":             probeFetchUserAgent,
		"FETCH_PROXY_URL":              probeFetchProxyURL,
		"FETCH_FLARESOLVERR_URL":       probeFetchFlareSolverrURL,
		"FETCH_FLARESOLVERR_PROXY_URL": probeFetchFlareSolverrProxyURL,
		"FETCH_FLARESOLVERR_NO_PROXY":  probeFetchFlareSolverrNoProxy,
	}
	names := readmeConfigEnvVars(t)
	for _, n := range names {
		probe, ok := probes[n]
		if !ok {
			t.Errorf("README documents %s but no behavioural probe covers it", n)
			continue
		}
		t.Run(n, probe)
	}
	// A probe for a name the table no longer documents is drift too: it would
	// keep passing while the README stopped telling anyone about the variable.
	for n := range probes {
		if !contains(names, n) {
			t.Errorf("a probe covers %s but the README Configuration table no longer documents it", n)
		}
	}
}

// limitsExceptionPreamble is the catalog exception field's opening sentence,
// which names the audit rather than stating an exception.
const limitsExceptionPreamble = "Two stated exceptions, named by principle as in docs/axi-audit.md."

// limitsMappedClauses maps each catalog exception clause that README ## Limits
// states to its exact, whole README Limits line. The clause text is the key
// verbatim from docs/axi-catalog-entry.yaml's exception field; the value is
// the full bullet verbatim from README.md. A token check let a reworded line
// pass while the admission evidence described another tool; an exact pair
// makes any edit on either side red.
var limitsMappedClauses = map[string]string{
	"Principle 3, exception (2) there: the model commands bound their model input and say so in a truncated note — extract-relevant (each input read in chunks that each fit one 30,000-byte prompt; --max-chunks, default 8, bounds the chunks sent, one model call each, counted in model_calls) and extract-links --context (the first --max-links links, default 100, in a prompt cut at 25,000 bytes). It is an input limit on what the model reads, not output truncation, and the model commands have no --full; fetch's own output cut has a bytes size hint and --full.": "- The model reads a bounded input: `extract-relevant` reads each input in chunks that each fit one 30,000-byte prompt with its context header, and `--max-chunks` (default 8) bounds how many chunks of each input are sent — one model call per chunk, counted in `model_calls`. Content past the bound is not read; the result carries a `truncated` note and a `help[]` step naming a raised `--max-chunks`. `extract-links --context` sends the model only the first `--max-links` links (default 100) in a prompt cut at 25,000 bytes, also with a `truncated` note and a `help[]` step naming a raised `--max-links`. These are input limits on what the model reads, not output truncation; the model commands have no `--full`.",
	"Principle 7: no session-end hook; the tool keeps no session state.": "- `setup` registers Claude Code, Codex and OpenCode; there is no session-end hook, because the tool keeps no session state.",
	limitsFetchLadderClause: limitsFetchLadderLine,
}

// limitsFetchLadderClause is the catalog entry's fetch-ladder disclosure and
// limitsFetchLadderLine the exact README ## Limits line mapped to it (epic 30
// T3). The constants keep TestReadmeLimitsFetchLadderClaimMatchesTheCode
// pinned to the same text the map pins.
const limitsFetchLadderClause = "Also disclosed with the fetch ladder: extract-relevant --path <url> and extract-links --url read through the same ladder as fetch, so when FETCH_PROXY_URL or FETCH_FLARESOLVERR_URL is set the configured proxy or FlareSolverr endpoint receives the page URL for these two commands too — including any token in its query string — and with neither set the read is a plain direct GET."

const limitsFetchLadderLine = "- `extract-relevant --path <url>` and `extract-links --url` read through the same fetch ladder as `fetch`: when a tier is configured (`FETCH_PROXY_URL` or `FETCH_FLARESOLVERR_URL`), the configured proxy or FlareSolverr endpoint receives the page URL for these two commands too — including any token in its query string — and an IP-level block or a challenge page is retried or rendered there; with neither set the read is a plain direct GET."

// limitsUnmappedClauses names the catalog exception clauses deliberately not
// mapped to a README Limits line: they are setup implementation facts (the
// Agent-Skill constant, no Codex [features].hooks), not limits a user of the
// commands hits. They must still appear verbatim in the exception field, so
// the list cannot silently go stale, and they count as covered text so a new
// clause cannot hide beside them.
var limitsUnmappedClauses = []string{
	"Also under principle 7: the Agent Skill is a hand-written constant that CI checks against the committed SKILL.md rather than a file generated from the home view (which is live state)",
	"setup writes no Codex [features].hooks = true, because Codex runs hooks by default.",
}

// TestReadmeLimitsMatchCatalogException defends the README Limits section and
// the catalog entry's exception field against drifting apart: each mapped
// clause must appear verbatim in the exception field and its exact whole line
// in README ## Limits, each deliberately unmapped clause must still appear in
// the field, and the field may carry no text beyond the preamble, those
// clauses and the prose glue between them — so adding a catalog exception
// clause that is neither mapped nor on the unmapped list fails here.
func TestReadmeLimitsMatchCatalogException(t *testing.T) {
	limits := readmeSection(t, "Limits")
	m := regexp.MustCompile(`(?m)^\s*exception: "(.*)"$`).FindStringSubmatch(readRepoFile(t, catalogEntryPath))
	if m == nil {
		t.Fatalf("%s has no single-line exception field", catalogEntryPath)
	}
	field := m[1]

	limitLines := strings.Split(limits, "\n")
	for clause, line := range limitsMappedClauses {
		if !strings.Contains(field, clause) {
			t.Errorf("%s's exception field no longer carries the mapped clause verbatim: %q", catalogEntryPath, clause)
		}
		found := false
		for _, l := range limitLines {
			if l == line {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("README.md ## Limits no longer carries the exact line mapped to the clause %q: %q", clause, line)
		}
	}
	for _, clause := range limitsUnmappedClauses {
		if !strings.Contains(field, clause) {
			t.Errorf("%s's exception field no longer carries the deliberately unmapped clause verbatim: %q", catalogEntryPath, clause)
		}
	}

	// Coverage: strip the preamble and every known clause; whatever text is
	// left is a clause this guard does not know, which is a failure. Only the
	// glue that joins the known parts (spaces, commas, one ", and") may remain.
	rest := field
	for _, part := range append([]string{limitsExceptionPreamble}, limitsUnmappedClauses...) {
		rest = strings.Replace(rest, part, "", 1)
	}
	for clause := range limitsMappedClauses {
		rest = strings.Replace(rest, clause, "", 1)
	}
	if glue := strings.Trim(rest, " ,"); glue != "" && glue != "and" {
		t.Errorf("%s's exception field carries text no mapped or unmapped clause covers: %q", catalogEntryPath, strings.TrimSpace(rest))
	}
}

// TestReadmeLimitsFetchLadderClaimMatchesTheCode defends the README Limits
// bullet about the fetch ladder (epic 30 T3) against drift in either direction.
// The bullet must still be there — revert the sentence and this fails, on top
// of TestReadmeLimitsMatchCatalogException failing on the clause pair — and the
// behaviour it states must be true of the code: with FETCH_PROXY_URL set a
// direct 403 is retried through the proxy for both URL commands and the proxy
// receives the page URL itself; with FETCH_FLARESOLVERR_URL set the challenge
// page reaches the renderer for both commands and the render payload carries
// the page URL; with neither configured nothing is escalated and the 403 is
// the error. Removing the ladder routing from either command fails the probes
// below, not just the sentence. Everything runs against local httptest fakes;
// there is no network.
func TestReadmeLimitsFetchLadderClaimMatchesTheCode(t *testing.T) {
	if !strings.Contains(readmeSection(t, "Limits"), limitsFetchLadderLine) {
		t.Fatalf("README ## Limits no longer carries the fetch-ladder sentence this guard defends: %q", limitsFetchLadderLine)
	}

	t.Run("proxy-receives-the-page-url", func(t *testing.T) {
		t.Setenv("FETCH_FLARESOLVERR_URL", "")
		t.Setenv("FETCH_MAX_RETRIES", "0")
		direct := remotePageServer(t, http.StatusForbidden, "blocked")
		var gotURL atomic.Value
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotURL.Store(r.URL.String())
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, remoteTestPage)
		}))
		t.Cleanup(proxy.Close)
		t.Setenv("FETCH_PROXY_URL", proxy.URL)

		out, err := runLinksFields(t, "--url", direct.URL, "--json")
		if err != nil {
			t.Fatalf("extract-links --url failed on the proxy's 200: %v\n%s", err, out)
		}
		if !strings.Contains(out, "/docs") {
			t.Errorf("extract-links did not read the proxied page: %q", out)
		}
		// The proxy request line carries the absolute target URL; Go
		// normalizes a host-only URL with a trailing slash.
		if got, _ := gotURL.Load().(string); strings.TrimSuffix(got, "/") != direct.URL {
			t.Errorf("the proxy received %q, want the page URL %s", got, direct.URL)
		}

		model := fakeLLM(t, func(string) string { return "install with brew" })
		pointExtractRelevantAt(t, model)
		out, err = runExtractRelevantCmd(t, "--path", direct.URL, "--context", "installation", "--json")
		if err != nil {
			t.Fatalf("extract-relevant --path <url> failed on the proxy's 200: %v\n%s", err, out)
		}
		// The proxy request line carries the absolute target URL; Go
		// normalizes a host-only URL with a trailing slash.
		if got, _ := gotURL.Load().(string); strings.TrimSuffix(got, "/") != direct.URL {
			t.Errorf("the proxy received %q, want the page URL %s", got, direct.URL)
		}
	})

	t.Run("flaresolverr-receives-the-page-url", func(t *testing.T) {
		t.Setenv("FETCH_PROXY_URL", "")
		t.Setenv("FETCH_MAX_RETRIES", "0")
		direct := remotePageServer(t, http.StatusForbidden, "<title>Just a moment...</title>")
		var gotURL atomic.Value
		flare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var payload struct {
				URL string `json:"url"`
			}
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &payload)
			gotURL.Store(payload.URL)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"status":"ok","message":"","solution":{"url":%q,"status":200,"response":%q}}`, direct.URL, remoteTestPage)
		}))
		t.Cleanup(flare.Close)
		t.Setenv("FETCH_FLARESOLVERR_URL", flare.URL)

		out, err := runLinksFields(t, "--url", direct.URL, "--json")
		if err != nil {
			t.Fatalf("extract-links --url failed on the rendered page: %v\n%s", err, out)
		}
		if !strings.Contains(out, "/docs") {
			t.Errorf("extract-links did not read the rendered page: %q", out)
		}
		if got, _ := gotURL.Load().(string); got != direct.URL {
			t.Errorf("the FlareSolverr payload carried url %q, want the page URL %s", got, direct.URL)
		}

		model := fakeLLM(t, func(string) string { return "install with brew" })
		pointExtractRelevantAt(t, model)
		out, err = runExtractRelevantCmd(t, "--path", direct.URL, "--context", "installation", "--json")
		if err != nil {
			t.Fatalf("extract-relevant --path <url> failed on the rendered page: %v\n%s", err, out)
		}
		if got, _ := gotURL.Load().(string); got != direct.URL {
			t.Errorf("the FlareSolverr payload carried url %q, want the page URL %s", got, direct.URL)
		}
	})

	t.Run("no-tier-configured-is-a-plain-direct-get", func(t *testing.T) {
		t.Setenv("FETCH_PROXY_URL", "")
		t.Setenv("FETCH_FLARESOLVERR_URL", "")
		t.Setenv("FETCH_MAX_RETRIES", "0")
		direct := remotePageServer(t, http.StatusForbidden, "blocked")

		out, err := runLinksFields(t, "--url", direct.URL, "--json")
		if err == nil || !strings.Contains(err.Error(), "direct tier: HTTP 403") {
			t.Errorf("extract-links --url on an unescalated 403 returned %q, %v; want an error naming the direct tier and 403", out, err)
		}
		model := fakeLLM(t, func(string) string { return "install with brew" })
		pointExtractRelevantAt(t, model)
		out, err = runExtractRelevantCmd(t, "--path", direct.URL, "--context", "installation", "--json")
		if err == nil || !strings.Contains(err.Error(), "direct tier: HTTP 403") {
			t.Errorf("extract-relevant --path <url> on an unescalated 403 returned %q, %v; want an error naming the direct tier and 403", out, err)
		}
	})
}

// TestReadmeAndSkillNameViaForBothURLCommands defends the epic 31 T3 docs
// contract: the README command table, the committed Agent Skill and the
// setupSkill constant must each name `--via` on BOTH URL commands, so a docs
// reshuffle cannot leave an agent telling a user a flag the commands do not
// have. Delete the `--via` text from either README table row (or the skill
// bullet) and this fails; the two skill surfaces are compared through the
// same check, and TestCommittedSkillMatchesSetupSkill keeps them identical.
func TestReadmeAndSkillNameViaForBothURLCommands(t *testing.T) {
	urlCommands := []string{"extract-links", "extract-relevant"}

	usage := readmeSection(t, "Usage")
	for _, cmd := range urlCommands {
		row := ""
		for _, line := range strings.Split(usage, "\n") {
			if strings.HasPrefix(line, "| `llm-extract "+cmd+" ") {
				row = line
				break
			}
		}
		if row == "" {
			t.Errorf("README ## Usage command table no longer has a row for llm-extract %s", cmd)
			continue
		}
		if !strings.Contains(row, "`--via`") {
			t.Errorf("README Usage row for llm-extract %s no longer names `--via`", cmd)
		}
	}

	surfaces := map[string]string{
		"integrations/claude-code/skill/SKILL.md": readRepoFile(t, "integrations/claude-code/skill/SKILL.md"),
		"setupSkill": setupSkill,
	}
	for _, cmd := range urlCommands {
		for name, text := range surfaces {
			bullet := ""
			for _, line := range strings.Split(text, "\n") {
				if strings.HasPrefix(line, "- `llm-extract "+cmd+" ") {
					bullet = line
					break
				}
			}
			if bullet == "" {
				t.Errorf("%s no longer has a bullet for llm-extract %s", name, cmd)
				continue
			}
			if !strings.Contains(bullet, "--via") {
				t.Errorf("%s bullet for llm-extract %s no longer names --via", name, cmd)
			}
		}
	}
}
