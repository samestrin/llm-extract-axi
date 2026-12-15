package commands

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// runFetchCmd runs fetch under --plain, where an error is an Error line on
// stdout, unless the test asks for --json, which --plain refuses. A successful fetch
// prints the same bytes in every mode (TestOutputModeMatrix); the default's
// TOON error is pinned in axi_errors_test.go.
func runFetchCmd(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	t.Setenv("FETCH_MAX_RETRIES", "0")
	if !slices.Contains(args, "--json") {
		args = append([]string{"--plain"}, args...)
	}
	var stdout, stderr bytes.Buffer
	code := run(append([]string{"fetch"}, args...), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// fetchError reports whether a failed fetch printed only its error: one Error
// line, or one JSON error document under --json, on stdout, and nothing on
// stderr. A body or a partial payload on stdout is not an error.
func fetchError(out, errOut string) bool {
	if errOut != "" {
		return false
	}
	if strings.HasPrefix(out, "Error: ") && strings.Count(out, "\n") == 1 {
		return true
	}
	var doc map[string]any
	return json.Unmarshal([]byte(out), &doc) == nil && doc["error"] == true && len(doc) == 2
}

func pageServer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Defends the payload: the body reaches stdout, not just exit 0.
func TestFetchCmdWritesBody(t *testing.T) {
	srv := pageServer(t, 200, "<p>hi</p>")
	code, out, errOut := runFetchCmd(t, srv.URL)
	if code != 0 || out != "<p>hi</p>" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
}

// Defends the core rule: a challenge page exits non-zero and says a browser is
// needed, and stdout holds that error, never the challenge page.
func TestFetchCmdChallengeIsError(t *testing.T) {
	srv := pageServer(t, 403, "<title>Just a moment...</title>")
	code, out, errOut := runFetchCmd(t, srv.URL)
	if code == 0 {
		t.Fatalf("challenge exited 0; out=%q", out)
	}
	if !strings.Contains(out, "needs a browser") || !fetchError(out, errOut) {
		t.Errorf("err=%q out=%q", errOut, out)
	}
}

// Defends against an empty "success": a 404 and a refused connection both
// exit non-zero, with --json too.
func TestFetchCmdFailuresAreErrors(t *testing.T) {
	srv404 := pageServer(t, 404, "gone")
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	for _, args := range [][]string{{srv404.URL}, {srv404.URL, "--json"}, {deadURL}, {deadURL, "--json"}} {
		code, out, errOut := runFetchCmd(t, args...)
		if code == 0 || !fetchError(out, errOut) {
			t.Errorf("%v: code=%d out=%q err=%q", args, code, out, errOut)
		}
	}
	if _, e, _ := runFetchCmd(t, srv404.URL); !strings.Contains(e, "direct tier: HTTP 404") {
		t.Errorf("error does not name the tier and the status: %q", e)
	}
}

// Defends --output: the file holds the body and nothing is written to a file
// when the fetch fails.
func TestFetchCmdOutputFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "page.html")
	srv := pageServer(t, 200, "<p>saved</p>")
	code, out, errOut := runFetchCmd(t, srv.URL, "--output", path)
	if code != 0 {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "<p>saved</p>" {
		t.Errorf("file=%q err=%v", got, err)
	}
	if !strings.Contains(out, "Saved 12 bytes") || !strings.Contains(out, path) {
		t.Errorf("summary missing: %q", out)
	}

	bad := pageServer(t, 500, "x")
	failPath := filepath.Join(dir, "fail.html")
	if code, _, _ := runFetchCmd(t, bad.URL, "--output", failPath); code == 0 {
		t.Error("500 exited 0")
	}
	if _, err := os.Stat(failPath); err == nil {
		t.Error("failed fetch left an output file")
	}
}

// Defends an unwritable --output being an error, not a silent success.
func TestFetchCmdOutputUnwritable(t *testing.T) {
	srv := pageServer(t, 200, "x")
	code, out, errOut := runFetchCmd(t, srv.URL, "--output", filepath.Join(t.TempDir(), "no", "dir", "f"))
	if code == 0 || !strings.Contains(out, "write") || !fetchError(out, errOut) {
		t.Errorf("code=%d err=%q", code, errOut)
	}
}

// Defends --json: the payload carries the body, status and tier.
func TestFetchCmdJSON(t *testing.T) {
	srv := pageServer(t, 200, "<p>j</p>")
	code, out, errOut := runFetchCmd(t, srv.URL, "--json")
	if code != 0 {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
	var got FetchResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("not JSON: %q", out)
	}
	if got.Body == nil || *got.Body != "<p>j</p>" || got.Status != 200 || got.Tier != "direct" || got.Bytes != 8 {
		t.Errorf("bad payload: %+v", got)
	}
}

// Defends input validation: non-http URLs, a bad --format and the formats not
// yet ported are errors rather than being fetched or ignored. --format
// markdown is accepted now (epic 11 T3; fetch_markdown_test.go).
func TestFetchCmdRejectsBadInput(t *testing.T) {
	srv := pageServer(t, 200, "x")
	for _, args := range [][]string{
		{"ftp://example.com"},
		{"example.com"},
		{srv.URL, "--format", "text"},
		{srv.URL, "--format", "bogus"},
		{},
	} {
		code, out, errOut := runFetchCmd(t, args...)
		if code == 0 || !fetchError(out, errOut) {
			t.Errorf("%v: code=%d out=%q err=%q", args, code, out, errOut)
		}
	}
}

// Defends flag plumbing: --user-agent reaches the server, and --timeout and
// --retries are accepted.
func TestFetchCmdFlagsApply(t *testing.T) {
	var ua string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua = r.UserAgent()
	}))
	defer srv.Close()
	code, _, errOut := runFetchCmd(t, srv.URL, "--user-agent", "zz", "--timeout", "3", "--retries", "0")
	if code != 0 || ua != "zz" {
		t.Errorf("code=%d ua=%q err=%q", code, ua, errOut)
	}
}

// Defends EST-8259 item 4: --retries -1 used to be accepted and quietly read
// as 0. A negative count is now refused (exit 2) without a request, and must
// not panic on the way.
func TestFetchCmdNegativeRetries(t *testing.T) {
	srv := pageServer(t, 200, "ok")
	code, out, errOut := runFetchCmd(t, srv.URL, "--retries", "-1")
	if code != 2 || !strings.Contains(out, "--retries") {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
}

// Defends the --max-bytes flag end to end: a body over the cap exits non-zero,
// names the cap, prints only the error on stdout, and writes no --output file. It is
// an error, never a truncated success saved to disk.
func TestFetchCmdMaxBytesOverCapIsError(t *testing.T) {
	srv := pageServer(t, 200, strings.Repeat("x", 200))
	code, out, errOut := runFetchCmd(t, srv.URL, "--max-bytes", "100")
	if code == 0 || !fetchError(out, errOut) {
		t.Fatalf("over-cap exited %d with out=%q err=%q", code, out, errOut)
	}
	if !strings.Contains(out, "cap") || !strings.Contains(out, "100") {
		t.Errorf("error does not name the size cap: %q", out)
	}
	// --json must not emit a partial payload either, only the error.
	if code, out, errOut := runFetchCmd(t, srv.URL, "--max-bytes", "100", "--json"); code == 0 || !fetchError(out, errOut) {
		t.Errorf("--json over-cap produced output: code=%d out=%q", code, out)
	}
	// --output must leave no file behind.
	dir := t.TempDir()
	path := filepath.Join(dir, "page.html")
	if code, _, _ := runFetchCmd(t, srv.URL, "--max-bytes", "100", "--output", path); code == 0 {
		t.Errorf("--output over-cap exited 0")
	}
	if _, err := os.Stat(path); err == nil {
		t.Errorf("over-cap fetch wrote a partial output file: %s", path)
	}
}

// Defends a body under the cap still succeeds, so the flag is not a blanket
// failure: the same 200-byte page with a larger cap prints whole.
func TestFetchCmdMaxBytesUnderCapSucceeds(t *testing.T) {
	srv := pageServer(t, 200, strings.Repeat("y", 200))
	code, out, errOut := runFetchCmd(t, srv.URL, "--max-bytes", "500")
	if code != 0 || out != strings.Repeat("y", 200) {
		t.Fatalf("under-cap body wrong: code=%d out=%d bytes err=%q", code, len(out), errOut)
	}
}

// Defends the flag overriding the env: FETCH_MAX_BYTES caps the body even
// without --max-bytes, proving the command threads the configured cap.
func TestFetchCmdMaxBytesEnvOverride(t *testing.T) {
	srv := pageServer(t, 200, strings.Repeat("z", 150))
	t.Setenv("FETCH_MAX_BYTES", "100")
	code, out, errOut := runFetchCmd(t, srv.URL)
	if code == 0 || !fetchError(out, errOut) || !strings.Contains(out, "cap") {
		t.Errorf("env cap not applied: code=%d out=%q err=%q", code, out, errOut)
	}
	// The flag beats the env: --max-bytes 500 fetches the same page.
	code, out, errOut = runFetchCmd(t, srv.URL, "--max-bytes", "500")
	if code != 0 || len(out) != 150 {
		t.Errorf("flag did not override env: code=%d out=%d bytes err=%q", code, len(out), errOut)
	}
}

// Defends EST-8259 item 4: --max-bytes 0 used to fall back silently to the
// 16 MiB default, so a caller asking for a tiny cap got the largest one. It
// is refused (exit 2) instead, as --head 0 is.
func TestFetchCmdMaxBytesZeroIsRefused(t *testing.T) {
	srv := pageServer(t, 200, "small")
	code, out, errOut := runFetchCmd(t, srv.URL, "--max-bytes", "0")
	if code != 2 || !strings.Contains(out, "--max-bytes") {
		t.Fatalf("--max-bytes 0 not refused: code=%d out=%q err=%q", code, out, errOut)
	}
}

// Defends epic 38 T2: plain fetch keeps refusing a body that is not UTF-8
// (body empty, truncated, bytes the received size, exit 0), and help[] says
// what to do with one that declares another charset: it names the charset
// (canonical when known, as declared when not), offers --format markdown only
// for an HTML page whose charset can be decoded, and --output always. A PNG,
// or a body that declares UTF-8 and is not, keeps the plain binary line.
// --output saves the bytes exactly as served. Printing the body, dropping the
// charset, offering markdown for text/plain or an unknown charset, or
// converting the saved bytes turns a case red.
func TestFetchNonUTF8CharsetHelp(t *testing.T) {
	t.Setenv("FETCH_MAX_RETRIES", "0")
	const save = "Run again with --output <file> to save its bytes as received"
	markdown := func(name string) string {
		return `The body is in charset "` + name + `", not UTF-8; run again with --format markdown to read the page decoded`
	}
	only := func(name string) string {
		return `The body is in charset "` + name + `", not UTF-8; run again with --output <file> to save its bytes as received`
	}
	png := "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\xff\xfe"
	cases := []struct {
		name, contentType string
		body              []byte
		help              []string
	}{
		// iso-8859-1 is a label of windows-1252 in the WHATWG table
		// charset.Lookup follows, so the canonical name is windows-1252.
		{"iso-8859-1 html", "text/html; charset=iso-8859-1", charsetPage("iso-8859-1", ""), []string{markdown("windows-1252"), save}},
		{"shift_jis text", "text/plain; charset=shift_jis", []byte("\x82\xa0\x82\xa2 plain text"), []string{only("shift_jis")}},
		{"meta charset, no header", "", charsetPage("iso-8859-1", `<meta charset="ISO-8859-1">`), []string{markdown("windows-1252"), save}},
		{"unknown charset html", "text/html; charset=x-not-a-charset", charsetPage("iso-8859-1", ""), []string{only("x-not-a-charset")}},
		// iso-2022-kr maps to the replacement encoding, which decodes to
		// U+FFFD: named as declared, with no markdown step.
		{"replacement charset html", "text/html; charset=ISO-2022-KR", charsetPage("iso-8859-1", ""), []string{only("ISO-2022-KR")}},
		// A type that is not text keeps the binary line even when it
		// declares a charset.
		{"png declaring a charset", "image/png; charset=iso-8859-1", []byte(png), []string{fetchHelpBinary}},
		{"png", "image/png", []byte(png), []string{fetchHelpBinary}},
		{"text, no charset declared", "text/plain", []byte("caf\xe9"), []string{fetchHelpBinary}},
		{"declares utf-8, is not", "text/plain; charset=utf-8", []byte("caf\xe9"), []string{fetchHelpBinary}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			url := serveMarkdownPage(t, tc.contentType, tc.body).url
			for _, asJSON := range []bool{false, true} {
				args := []string{"fetch", url}
				if asJSON {
					args = append(args, "--json")
				}
				code, stdout, stderr := runCLI(t, args...)
				if code != 0 {
					t.Fatalf("exit %d; stdout=%q stderr=%q", code, stdout, stderr)
				}
				doc := decodeFetchDoc(t, stdout, asJSON)
				if doc["body"] != "" || doc["truncated"] != true || docNumber(doc, "bytes") != fmt.Sprint(len(tc.body)) {
					t.Errorf("json=%v: body=%q truncated=%v bytes=%v, want empty, true, %d", asJSON, doc["body"], doc["truncated"], doc["bytes"], len(tc.body))
				}
				var help []string
				if raw, ok := doc["help"].([]any); ok {
					for _, h := range raw {
						help = append(help, fmt.Sprint(h))
					}
				}
				want := tc.help
				if asJSON {
					want = nil // help[] is TOON only
				}
				if !slices.Equal(help, want) {
					t.Errorf("json=%v: help = %q, want %q", asJSON, help, want)
				}
			}

			out := filepath.Join(t.TempDir(), "page.bin")
			code, stdout, stderr := runCLI(t, "fetch", url, "--output", out)
			if code != 0 {
				t.Fatalf("--output exit %d; stdout=%q stderr=%q", code, stdout, stderr)
			}
			saved, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(saved, tc.body) {
				t.Errorf("--output saved %q, want the served bytes %q", saved, tc.body)
			}
		})
	}
}
