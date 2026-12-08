package commands

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// promptEndpoint is one request the fake model endpoint saw.
type promptEndpointCall struct {
	System string
	User   string
}

// fakePromptEndpoint stands in for the OpenAI-compatible endpoint: reply
// receives the last user message and returns the assistant's answer, and the
// returned function reports every call, so a test can prove what was sent,
// how often, and what the system prompt said. replyErr lets a test fail the
// first calls with a status the client does not retry.
func fakePromptEndpoint(t *testing.T, reply func(prompt string) string) (*httptest.Server, func() []promptEndpointCall) {
	t.Helper()
	var mu sync.Mutex
	var calls []promptEndpointCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var last promptEndpointCall
		for i := len(req.Messages) - 1; i >= 0; i-- {
			switch req.Messages[i].Role {
			case "system":
				if last.System == "" {
					last.System = req.Messages[i].Content
				}
			case "user":
				last.User = req.Messages[i].Content
			}
		}
		mu.Lock()
		calls = append(calls, last)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		body, _ := json.Marshal(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": reply(last.User)}}},
		})
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []promptEndpointCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]promptEndpointCall(nil), calls...)
	}
}

// pointPromptAt aims the prompt command at a fake endpoint, mirroring
// pointExtractRelevantAt, and isolates the user cache directory so a cache
// test never touches the real one.
func pointPromptAt(t *testing.T, srv *httptest.Server) {
	t.Helper()
	t.Setenv("OPENAI_API_KEY", "sk-test")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("OPENAI_BASE_URL", srv.URL)
	t.Setenv("OPENAI_MODEL", "fake-model")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
}

// runPromptCmd runs the command in process with --json --min dropped from the
// caller's control: the caller passes raw args, as the shipped binary does.
func runPromptCmd(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	t.Cleanup(resetPromptFlagsForTest)
	return runCLI(t, args...)
}

// resetPromptFlagsForTest returns the prompt command's flag variables to
// their defaults, as run's resetFlags does for the shipped binary: tests
// that call run in process leave pflag's last values behind otherwise.
func resetPromptFlagsForTest() {
	promptText, promptFile, promptTemplate = "", "", ""
	promptVars, promptMustContain, promptFiles = nil, nil, nil
	promptStrip, promptNoErrorChk = false, false
	promptInstruct, promptOutput = "", ""
	promptTimeout, promptRetries, promptRetryDelay = 60, 0, 2
	promptMinLen, promptCacheTTL = 0, 3600
	promptCache, promptRefresh = false, false
	promptGlob, promptOutputDir, promptOutputPat = "", "", ""
	promptParallel, promptSkipExist = 1, false
	promptJSON, promptMinimal = false, false
}

// decodePromptResult decodes stdout as one prompt result document.
func decodePromptResult(t *testing.T, out string) PromptResult {
	t.Helper()
	var got PromptResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	return got
}

func decodePromptBatchResult(t *testing.T, out string) PromptBatchResult {
	t.Helper()
	var got PromptBatchResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	return got
}

// Defends the nothing-silent rule at the invocation end: a prompt command
// with no source is a malformed invocation, exit 2, before any model call.
func TestPromptRequiresASource(t *testing.T) {
	var calls atomic.Int32
	srv, _ := fakePromptEndpoint(t, func(string) string { calls.Add(1); return "x" })
	pointPromptAt(t, srv)

	code, out, _ := runPromptCmd(t, "prompt")
	if code != 2 || !strings.Contains(out, "--prompt") {
		t.Fatalf("no source is not a usage error naming the sources (exit %d):\n%s", code, out)
	}
	if calls.Load() != 0 {
		t.Errorf("a usage error still reached the model %d times", calls.Load())
	}
}

// Two sources cannot both be the prompt; the run refuses before any call.
func TestPromptRefusesTwoSources(t *testing.T) {
	srv, calls := fakePromptEndpoint(t, func(string) string { return "x" })
	pointPromptAt(t, srv)

	dir := t.TempDir()
	f := filepath.Join(dir, "q.txt")
	if err := os.WriteFile(f, []byte("question"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runPromptCmd(t, "prompt", "--prompt", "hi", "--file", f)
	if code != 2 || !strings.Contains(out, "more than one prompt source") {
		t.Fatalf("two sources is not a usage error (exit %d):\n%s", code, out)
	}
	if len(calls()) != 0 {
		t.Errorf("a usage error still reached the model")
	}
}

// Defends the key configuration path the other model commands take: no key
// is a usage error (exit 2) naming the key, before any model call.
func TestPromptRefusesWithNoAPIKey(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")

	code, out, _ := runPromptCmd(t, "prompt", "--prompt", "hi")
	if code != 2 || !strings.Contains(out, "API key") {
		t.Fatalf("no API key is not a usage error naming it (exit %d):\n%s", code, out)
	}
}

// Defends the template path: --var values reach the prompt the model sees,
// and the answer comes back in the result with the model use accounted.
func TestPromptSendsTemplateVars(t *testing.T) {
	srv, calls := fakePromptEndpoint(t, func(p string) string {
		if strings.Contains(p, "Ruby") && strings.Contains(p, "review this") {
			return "the verdict"
		}
		return "wrong"
	})
	pointPromptAt(t, srv)

	dir := t.TempDir()
	tpl := filepath.Join(dir, "tpl.md")
	if err := os.WriteFile(tpl, []byte("Language: [[lang]]\n\nreview this"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runPromptCmd(t, "prompt", "--template", tpl, "--var", "lang=Ruby", "--json")
	r := decodePromptResult(t, out)
	if code != 0 || r.Status != "success" || r.Response != "the verdict" {
		t.Fatalf("the template run did not succeed (exit %d):\n%s", code, out)
	}
	if r.Attempts != 1 {
		t.Errorf("attempts = %d, want 1", r.Attempts)
	}
	if r.Model != "fake-model" || r.ModelCalls == nil || *r.ModelCalls != 1 {
		t.Errorf("model use not reported: %v %v", r.Model, r.ModelCalls)
	}
	seen := calls()
	if len(seen) != 1 || !strings.Contains(seen[0].User, "Language: Ruby") || strings.Contains(seen[0].User, "[[") {
		t.Errorf("the model did not see the substituted template: %+v", seen)
	}
}

// Defends the --instruction path: the system prompt is the message that says
// so, not another user turn.
func TestPromptInstructionBecomesTheSystemMessage(t *testing.T) {
	srv, calls := fakePromptEndpoint(t, func(string) string { return "ok" })
	pointPromptAt(t, srv)

	code, _, _ := runPromptCmd(t, "prompt", "--prompt", "hi", "--instruction", "answer in JSON", "--json")
	if code != 0 {
		t.Fatal("run failed")
	}
	seen := calls()
	if len(seen) != 1 || seen[0].System != "answer in JSON" {
		t.Fatalf("the system message is not the --instruction: %+v", seen)
	}
}

// Defends the key=@file variable: the file's content is the value, and
// --strip trims it; without --strip the bytes are sent as they are.
func TestPromptVarAtFile(t *testing.T) {
	for _, tc := range []struct {
		name  string
		strip bool
		want  string
	}{
		{"raw", false, "value with padding\n"},
		{"strip", true, "value with padding"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, calls := fakePromptEndpoint(t, func(string) string { return "ok" })
			pointPromptAt(t, srv)
			dir := t.TempDir()
			note := filepath.Join(dir, "note.txt")
			if err := os.WriteFile(note, []byte("\nvalue with padding\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			tpl := filepath.Join(dir, "tpl.md")
			if err := os.WriteFile(tpl, []byte("x [[note]]"), 0o644); err != nil {
				t.Fatal(err)
			}
			args := []string{"prompt", "--template", tpl, "--var", "note=@" + note, "--json"}
			if tc.strip {
				args = append(args, "--strip")
			}
			code, _, _ := runPromptCmd(t, args...)
			if code != 0 {
				t.Fatal("run failed")
			}
			seen := calls()
			if len(seen) != 1 || !strings.Contains(seen[0].User, tc.want) {
				t.Fatalf("the variable value the model saw is not %q: %+v", tc.want, seen)
			}
		})
	}
}

// Defends the retry path: an attempt that fails is retried --retries times,
// the delay doubling from --retry-delay, and a later attempt that passes is
// a success that reports how many attempts it took.
func TestPromptRetriesThenSuccess(t *testing.T) {
	var n atomic.Int32
	srv, calls := fakePromptEndpoint(t, func(string) string {
		if n.Add(1) <= 2 {
			return "nope"
		}
		return "the answer"
	})
	pointPromptAt(t, srv)

	dir := t.TempDir()
	tpl := filepath.Join(dir, "tpl.md")
	if err := os.WriteFile(tpl, []byte("q: [[topic]]"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runPromptCmd(t, "prompt", "--template", tpl, "--var", "topic=t", "--must-contain", "the answer", "--retries", "2", "--retry-delay", "0", "--json")
	r := decodePromptResult(t, out)
	if code != 0 || r.Status != "success" {
		t.Fatalf("the retried run did not succeed (exit %d):\n%s", code, out)
	}
	if r.Attempts != 3 {
		t.Errorf("attempts = %d, want 3", r.Attempts)
	}
	if len(calls()) != 3 {
		t.Errorf("the endpoint saw %d calls, want 3", len(calls()))
	}
	if r.ModelCalls == nil || *r.ModelCalls != 3 {
		t.Errorf("model_calls = %v, want 3: the failed attempts cost too", r.ModelCalls)
	}
}

// Defends the must-contain check: an answer without the required text is a
// failed run after the last retry, exit 1, with the error naming the text.
// A silent pass here is exactly the bug the checks exist to prevent.
func TestPromptMustContainFailureExitsNonZero(t *testing.T) {
	srv, calls := fakePromptEndpoint(t, func(string) string { return "an answer without the word" })
	pointPromptAt(t, srv)

	code, out, _ := runPromptCmd(t, "prompt", "--prompt", "say verdict", "--must-contain", "verdict", "--retries", "1", "--retry-delay", "0", "--json")
	r := decodePromptResult(t, out)
	if code != 1 {
		t.Fatalf("a failed check exited %d, want 1:\n%s", code, out)
	}
	if r.Status != "failed" || !strings.Contains(r.Error, "verdict") {
		t.Fatalf("the error does not name the missing text: %+v", r)
	}
	if r.Attempts != 2 {
		t.Errorf("attempts = %d, want 2 (one retry)", r.Attempts)
	}
	if len(calls()) != 2 {
		t.Errorf("the endpoint saw %d calls, want 2", len(calls()))
	}
}

// Defends the min-length check the same way: a too-short answer fails.
func TestPromptMinLengthFailureExitsNonZero(t *testing.T) {
	srv, _ := fakePromptEndpoint(t, func(string) string { return "x" })
	pointPromptAt(t, srv)

	code, out, _ := runPromptCmd(t, "prompt", "--prompt", "write a lot", "--min-length", "100", "--json")
	r := decodePromptResult(t, out)
	if code != 1 || !strings.Contains(r.Error, "too short") {
		t.Fatalf("a too-short answer did not fail with the reason (exit %d):\n%s", code, out)
	}
}

// Defends the ported error-pattern check: an answer that opens like an error
// report is refused, and --no-error-check turns that off.
func TestPromptErrorPatternCheck(t *testing.T) {
	srv, _ := fakePromptEndpoint(t, func(string) string { return "ERROR: something went wrong" })
	pointPromptAt(t, srv)

	code, out, _ := runPromptCmd(t, "prompt", "--prompt", "hi", "--json")
	r := decodePromptResult(t, out)
	if code != 1 || !strings.Contains(r.Error, "error pattern") {
		t.Fatalf("an error-shaped answer did not fail with the pattern named (exit %d):\n%s", code, out)
	}

	code, out, _ = runPromptCmd(t, "prompt", "--prompt", "hi", "--no-error-check", "--json")
	r = decodePromptResult(t, out)
	if code != 0 || r.Response != "ERROR: something went wrong" {
		t.Fatalf("--no-error-check did not return the answer as content (exit %d):\n%s", code, out)
	}
}

// Defends the cache: a second run with --cache answers from the cache with
// no model call, says so, and reports the entry's age; --refresh bypasses it
// and overwrites the entry.
func TestPromptCacheHitAndRefresh(t *testing.T) {
	var n atomic.Int32
	srv, _ := fakePromptEndpoint(t, func(string) string {
		return fmt.Sprintf("answer %d", n.Add(1))
	})
	pointPromptAt(t, srv)

	run := func(extra ...string) PromptResult {
		args := append([]string{"prompt", "--prompt", "same question", "--cache"}, extra...)
		args = append(args, "--json")
		code, out, _ := runPromptCmd(t, args...)
		if code != 0 {
			t.Fatalf("cache run exited %d:\n%s", code, out)
		}
		return decodePromptResult(t, out)
	}

	first := run()
	if first.Cached || first.Response != "answer 1" || first.ModelCalls == nil || *first.ModelCalls != 1 {
		t.Fatalf("the first run is not a model answer: %+v", first)
	}
	second := run()
	if !second.Cached || second.Attempts != 0 || second.Response != "answer 1" {
		t.Fatalf("the second run did not answer from the cache: %+v", second)
	}
	if second.ModelCalls != nil {
		t.Errorf("a cache hit reported model_calls, but no call was made: %+v", second)
	}
	if second.CacheAge < 0 {
		t.Errorf("cache_age = %d, want a non-negative age", second.CacheAge)
	}
	third := run("--refresh")
	if third.Cached || third.Response != "answer 2" {
		t.Fatalf("--refresh did not bypass the cache: %+v", third)
	}
	if n.Load() != 2 {
		t.Errorf("the model was called %d times, want 2", n.Load())
	}
}

// Defends the cache store's location: entries land under the user cache
// directory, never the working directory or the repo.
func TestPromptCacheLivesUnderTheUserCacheDir(t *testing.T) {
	srv, _ := fakePromptEndpoint(t, func(string) string { return "cached answer" })
	cache := t.TempDir()
	pointPromptAt(t, srv)
	t.Setenv("XDG_CACHE_HOME", cache)

	code, _, _ := runPromptCmd(t, "prompt", "--prompt", "q", "--cache", "--json")
	if code != 0 {
		t.Fatal("run failed")
	}
	entries, err := os.ReadDir(filepath.Join(cache, "llm-extract", "prompt"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("no cache entry under the user cache directory: %v %v", entries, err)
	}
	b, err := os.ReadFile(filepath.Join(cache, "llm-extract", "prompt", entries[0].Name()))
	if err != nil || string(b) != "cached answer" {
		t.Fatalf("the cache entry does not hold the answer: %v %q", err, string(b))
	}
}

// Defends --output: the answer goes to the file, stdout stays one document
// without the answer, and --plain prints a summary that names the file.
func TestPromptOutputFile(t *testing.T) {
	srv, _ := fakePromptEndpoint(t, func(string) string { return "the answer" })
	pointPromptAt(t, srv)
	dir := t.TempDir()
	out := filepath.Join(dir, "answer.md")

	code, doc, _ := runPromptCmd(t, "prompt", "--prompt", "q", "-o", out, "--json")
	r := decodePromptResult(t, doc)
	if code != 0 || r.OutputFile != out || r.Response != "" || r.OutputLength != len("the answer") {
		t.Fatalf("-o did not move the answer to the file (exit %d):\n%s", code, doc)
	}
	b, err := os.ReadFile(out)
	if err != nil || string(b) != "the answer" {
		t.Fatalf("the output file does not hold the answer: %v %q", err, string(b))
	}

	code, plain, _ := runPromptCmd(t, "prompt", "--prompt", "q", "-o", out, "--plain")
	if code != 0 || !strings.Contains(plain, "Answer written to: "+out) || strings.Contains(plain, "the answer") {
		t.Fatalf("--plain -o does not print the summary alone (exit %d):\n%s", code, plain)
	}
}

// Defends the --plain payload: the answer itself, nothing else, so a caller
// can pipe it.
func TestPromptPlainPrintsTheAnswer(t *testing.T) {
	srv, _ := fakePromptEndpoint(t, func(string) string { return "raw answer text\n" })
	pointPromptAt(t, srv)

	code, plain, _ := runPromptCmd(t, "prompt", "--prompt", "q", "--plain")
	if code != 0 || plain != "raw answer text\n" {
		t.Fatalf("--plain stdout is not the answer alone (exit %d): %q", code, plain)
	}
}

// Defends the default encoding: a bare run is one TOON document with help[],
// in the shape the other commands use.
func TestPromptDefaultIsTOONWithHelp(t *testing.T) {
	srv, _ := fakePromptEndpoint(t, func(string) string { return "the answer" })
	pointPromptAt(t, srv)

	code, out, errb := runPromptCmd(t, "prompt", "--prompt", "q")
	if code != 0 || errb != "" {
		t.Fatalf("bare run exited %d, stderr %q", code, errb)
	}
	if !strings.Contains(out, "status: success") || !strings.Contains(out, "help[") || !strings.Contains(out, "the answer") {
		t.Fatalf("the default output is not a TOON result with help[]:\n%s", out)
	}
}

// Defends the template check: a placeholder nothing fills is a usage error
// before any model call, because sending it half-filled is silent corruption.
func TestPromptUnsubstitutedVarIsAUsageError(t *testing.T) {
	srv, calls := fakePromptEndpoint(t, func(string) string { return "x" })
	pointPromptAt(t, srv)
	dir := t.TempDir()
	tpl := filepath.Join(dir, "tpl.md")
	if err := os.WriteFile(tpl, []byte("[[known]] and [[missing]]"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out, _ := runPromptCmd(t, "prompt", "--template", tpl, "--var", "known=v", "--json")
	if code != 2 || !strings.Contains(out, "missing") {
		t.Fatalf("an unfilled placeholder is not a usage error naming it (exit %d):\n%s", code, out)
	}
	if len(calls()) != 0 {
		t.Errorf("the model was called despite the usage error")
	}
}

// A --var without a value half is a malformed argument, not a warning to
// ignore: the prompt would silently lose the variable.
func TestPromptRejectsAMalformedVar(t *testing.T) {
	srv, calls := fakePromptEndpoint(t, func(string) string { return "x" })
	pointPromptAt(t, srv)

	code, out, _ := runPromptCmd(t, "prompt", "--prompt", "q", "--var", "novalue", "--json")
	if code != 2 || !strings.Contains(out, "key=value") {
		t.Fatalf("a malformed --var is not a usage error (exit %d):\n%s", code, out)
	}
	if len(calls()) != 0 {
		t.Errorf("the model was called despite the usage error")
	}
}

// writePromptBatch writes count files into dir and returns their paths.
func writePromptBatch(t *testing.T, dir string, count int, body func(i int) string) []string {
	t.Helper()
	var files []string
	for i := 0; i < count; i++ {
		p := filepath.Join(dir, fmt.Sprintf("f%d.md", i))
		if err := os.WriteFile(p, []byte(body(i)), 0o644); err != nil {
			t.Fatal(err)
		}
		files = append(files, p)
	}
	return files
}

// writePromptTemplate writes tpl into dir and returns its path.
func writePromptTemplate(t *testing.T, dir, tpl string) string {
	t.Helper()
	p := filepath.Join(dir, "tpl.md")
	if err := os.WriteFile(p, []byte(tpl), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// Defends the batch mode: every file runs the template with its own content
// and name, and one failing file does not stop the others — the run exits
// non-zero, the succeeded file's output is on disk, and the list names the
// failed file with its error.
func TestPromptBatchOneFailingFile(t *testing.T) {
	srv, calls := fakePromptEndpoint(t, func(p string) string {
		if strings.Contains(p, "f0") {
			return "ERROR: model broke on the first file"
		}
		return "fine for " + p[strings.LastIndex(p, "\n")+1:]
	})
	pointPromptAt(t, srv)
	dir := t.TempDir()
	files := writePromptBatch(t, dir, 2, func(i int) string { return fmt.Sprintf("f%d body", i) })
	tpl := writePromptTemplate(t, dir, "review [[FILENAME]]\n\n[[CONTENT]]")
	outDir := filepath.Join(dir, "out")

	code, out, _ := runPromptCmd(t, "prompt", "--template", tpl, "--files", strings.Join(files, ","), "--output-dir", outDir, "--json")
	b := decodePromptBatchResult(t, out)
	if code != 1 {
		t.Fatalf("a batch with a failed file exited %d, want 1:\n%s", code, out)
	}
	if b.FailedFiles != 1 || b.ProcessedFiles != 1 || b.TotalFiles != 2 {
		t.Fatalf("the counts are wrong: %+v", b)
	}
	if len(b.Results) != 2 || b.Results[0].Status != "failed" || b.Results[1].Status != "success" {
		t.Fatalf("the per-file list is wrong: %+v", b.Results)
	}
	if !strings.Contains(b.Results[0].Error, "error pattern") || !strings.Contains(b.Results[0].File, "f0") {
		t.Errorf("the failed row does not name the file and reason: %+v", b.Results[0])
	}
	if !strings.Contains(b.Error, "1 of 2 files failed") {
		t.Errorf("the batch error is wrong: %q", b.Error)
	}
	// The succeeded file still finished: its output exists.
	for _, f := range files {
		name := filepath.Base(f)
		if _, err := os.Stat(filepath.Join(outDir, name)); strings.Contains(f, "f1") && err != nil {
			t.Errorf("the succeeded file's output is missing: %v", err)
		}
	}
	if len(calls()) != 2 {
		t.Errorf("the endpoint saw %d calls, want 2 (the failure must not stop the rest)", len(calls()))
	}
}

// Defends --skip-existing: a file whose output exists is skipped with no
// model call, and the run still succeeds.
func TestPromptBatchSkipExisting(t *testing.T) {
	var n atomic.Int32
	srv, _ := fakePromptEndpoint(t, func(string) string { n.Add(1); return "ok" })
	pointPromptAt(t, srv)
	dir := t.TempDir()
	files := writePromptBatch(t, dir, 2, func(i int) string { return fmt.Sprintf("f%d", i) })
	tpl := writePromptTemplate(t, dir, "[[CONTENT]]")
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, filepath.Base(files[0])), []byte("already done"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out, _ := runPromptCmd(t, "prompt", "--template", tpl, "--files", strings.Join(files, ","), "--output-dir", outDir, "--skip-existing", "--json")
	b := decodePromptBatchResult(t, out)
	if code != 0 || b.SkippedFiles != 1 || b.ProcessedFiles != 1 {
		t.Fatalf("skip-existing did not skip one and process one (exit %d):\n%s", code, out)
	}
	if b.Results[0].Status != "skipped" || b.Results[1].Status != "success" {
		t.Fatalf("the statuses are wrong: %+v", b.Results)
	}
	if n.Load() != 1 {
		t.Errorf("the model was called %d times, want 1 (a skipped file needs no call)", n.Load())
	}
}

// Defends the batch result order: the list reports the input order, not the
// finish order, whatever --parallel ran.
func TestPromptBatchResultsKeepInputOrder(t *testing.T) {
	srv, _ := fakePromptEndpoint(t, func(string) string { return "ok" })
	pointPromptAt(t, srv)
	dir := t.TempDir()
	files := writePromptBatch(t, dir, 3, func(i int) string { return fmt.Sprintf("f%d", i) })
	tpl := writePromptTemplate(t, dir, "[[CONTENT]]")

	code, out, _ := runPromptCmd(t, "prompt", "--template", tpl, "--files", strings.Join(files, ","), "--output-dir", filepath.Join(dir, "out"), "--parallel", "3", "--json")
	b := decodePromptBatchResult(t, out)
	if code != 0 {
		t.Fatalf("batch exited %d:\n%s", code, out)
	}
	for i, f := range files {
		if b.Results[i].File != f {
			t.Errorf("results[%d].File = %s, want %s (input order)", i, b.Results[i].File, f)
		}
	}
}

// Defends --glob and --output-pattern: the glob selects the files, the
// pattern names the outputs with the file's own name, extension and base
// name.
func TestPromptBatchGlobAndOutputPattern(t *testing.T) {
	srv, _ := fakePromptEndpoint(t, func(string) string { return "ok" })
	pointPromptAt(t, srv)
	dir := t.TempDir()
	writePromptBatch(t, dir, 2, func(i int) string { return fmt.Sprintf("f%d", i) })
	tpl := writePromptTemplate(t, dir, "[[CONTENT]]")

	code, out, _ := runPromptCmd(t, "prompt", "--template", tpl, "--glob", filepath.Join(dir, "f*.md"), "--output-dir", filepath.Join(dir, "out"), "--output-pattern", "{{name}}-out.md", "--json")
	b := decodePromptBatchResult(t, out)
	if code != 0 || b.TotalFiles != 2 {
		t.Fatalf("the glob run did not process both files (exit %d):\n%s", code, out)
	}
	for _, r := range b.Results {
		want := strings.TrimSuffix(filepath.Base(r.File), ".md") + "-out.md"
		if filepath.Base(r.OutputFile) != want {
			t.Errorf("output file %q does not follow the pattern (%q)", r.OutputFile, want)
		}
		if _, err := os.Stat(r.OutputFile); err != nil {
			t.Errorf("the output file was not written: %v", err)
		}
	}
}

// A batch without --output-dir has nowhere to write; that is a usage error
// before any model call.
func TestPromptBatchRequiresOutputDir(t *testing.T) {
	srv, calls := fakePromptEndpoint(t, func(string) string { return "x" })
	pointPromptAt(t, srv)
	dir := t.TempDir()
	tpl := writePromptTemplate(t, dir, "[[CONTENT]]")
	files := writePromptBatch(t, dir, 1, func(i int) string { return "x" })

	code, out, _ := runPromptCmd(t, "prompt", "--template", tpl, "--files", strings.Join(files, ","), "--json")
	if code != 2 || !strings.Contains(out, "--output-dir") {
		t.Fatalf("a batch without --output-dir is not a usage error (exit %d):\n%s", code, out)
	}
	if len(calls()) != 0 {
		t.Errorf("the model was called despite the usage error")
	}
}

// A batch template missing a custom variable is a usage error before any
// model call; the built-in placeholders are provided per file and never
// count as missing.
func TestPromptBatchMissingVarIsAUsageError(t *testing.T) {
	srv, calls := fakePromptEndpoint(t, func(string) string { return "x" })
	pointPromptAt(t, srv)
	dir := t.TempDir()
	tpl := writePromptTemplate(t, dir, "[[CONTENT]] [[lang]]")
	files := writePromptBatch(t, dir, 1, func(i int) string { return "x" })

	code, out, _ := runPromptCmd(t, "prompt", "--template", tpl, "--files", strings.Join(files, ","), "--output-dir", filepath.Join(dir, "out"), "--json")
	if code != 2 || !strings.Contains(out, "lang") {
		t.Fatalf("a batch template missing a variable is not a usage error (exit %d):\n%s", code, out)
	}
	if len(calls()) != 0 {
		t.Errorf("the model was called despite the usage error")
	}
}

// A glob or --files list that matches nothing fails rather than reporting an
// empty success, and no model call is made.
func TestPromptBatchWithNoFilesFails(t *testing.T) {
	srv, calls := fakePromptEndpoint(t, func(string) string { return "x" })
	pointPromptAt(t, srv)
	dir := t.TempDir()
	tpl := writePromptTemplate(t, dir, "[[CONTENT]]")

	code, out, _ := runPromptCmd(t, "prompt", "--template", tpl, "--glob", filepath.Join(dir, "nothing-*.md"), "--output-dir", filepath.Join(dir, "out"), "--json")
	if code != 1 || !strings.Contains(out, "no files to process") {
		t.Fatalf("an empty batch is not a run failure (exit %d):\n%s", code, out)
	}
	if len(calls()) != 0 {
		t.Errorf("the model was called despite the empty batch")
	}
}

// The built-in batch placeholders all reach the prompt: content, name, path,
// extension, directory, index and total.
func TestPromptBatchBuiltInVars(t *testing.T) {
	srv, calls := fakePromptEndpoint(t, func(string) string { return "ok" })
	pointPromptAt(t, srv)
	dir := t.TempDir()
	files := writePromptBatch(t, dir, 2, func(i int) string { return fmt.Sprintf("body%d", i) })
	tpl := writePromptTemplate(t, dir, "C=[[CONTENT]] N=[[FILENAME]] P=[[FILEPATH]] E=[[EXTENSION]] D=[[DIRNAME]] I=[[INDEX]] T=[[TOTAL]]")

	code, _, _ := runPromptCmd(t, "prompt", "--template", tpl, "--files", strings.Join(files, ","), "--output-dir", filepath.Join(dir, "out"), "--json")
	if code != 0 {
		t.Fatal("batch failed")
	}
	seen := calls()
	if len(seen) != 2 {
		t.Fatalf("the endpoint saw %d calls, want 2", len(seen))
	}
	for i, p := range []string{seen[0].User, seen[1].User} {
		want := fmt.Sprintf("body%d", i)
		if !strings.Contains(p, "C="+want) || !strings.Contains(p, "N="+fmt.Sprintf("f%d.md", i)) ||
			!strings.Contains(p, "E=.md") || !strings.Contains(p, "D="+dir) ||
			!strings.Contains(p, fmt.Sprintf("I=%d", i+1)) || !strings.Contains(p, "T=2") {
			t.Errorf("file %d prompt is missing a built-in variable:\n%s", i, p)
		}
	}
}

// Defends the -o failure path: a failed run writes no file and claims none.
// The summary that names the file is success-only, whichever the mode.
func TestPromptOutputFileFailureWritesNoFileAndNoSummary(t *testing.T) {
	srv, _ := fakePromptEndpoint(t, func(string) string { return "too short" })
	pointPromptAt(t, srv)
	dir := t.TempDir()
	out := filepath.Join(dir, "answer.md")

	for _, mode := range []string{"--plain", "--json", ""} {
		args := []string{"prompt", "--prompt", "q", "-o", out, "--min-length", "100"}
		if mode != "" {
			args = append(args, mode)
		}
		code, doc, _ := runPromptCmd(t, args...)
		if code != 1 {
			t.Fatalf("%s: a failed check exited %d, want 1:\n%s", mode, code, doc)
		}
		if strings.Contains(doc, "Answer written to:") {
			t.Errorf("%s: a failed run claims the file was written:\n%s", mode, doc)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Fatalf("%s: the failed run wrote the output file: %v", mode, err)
		}
	}
}

// Defends the --plain failure text for a single prompt: the ERROR line and
// the attempt count, nothing else, with the exit non-zero.
func TestPromptPlainFailure(t *testing.T) {
	srv, _ := fakePromptEndpoint(t, func(string) string { return "no answer here" })
	pointPromptAt(t, srv)

	code, plain, _ := runPromptCmd(t, "prompt", "--prompt", "q", "--must-contain", "verdict", "--retry-delay", "0", "--plain")
	if code != 1 {
		t.Fatalf("a failed check exited %d, want 1:\n%s", code, plain)
	}
	if !strings.Contains(plain, "ERROR:") || !strings.Contains(plain, "verdict") || !strings.Contains(plain, "ATTEMPTS: 1") {
		t.Fatalf("--plain failure does not carry the ERROR and ATTEMPTS lines:\n%s", plain)
	}
}

// Defends the --plain batch text: the totals, the cost and the failed-file
// list, so the text mode loses nothing the structured modes carry.
func TestPromptBatchPlain(t *testing.T) {
	srv, _ := fakePromptEndpoint(t, func(p string) string { return "ok" })
	pointPromptAt(t, srv)
	dir := t.TempDir()
	files := writePromptBatch(t, dir, 2, func(i int) string { return fmt.Sprintf("f%d", i) })
	tpl := writePromptTemplate(t, dir, "[[CONTENT]]")

	code, plain, _ := runPromptCmd(t, "prompt", "--template", tpl, "--files", strings.Join(files, ","), "--output-dir", filepath.Join(dir, "out"), "--parallel", "2", "--plain")
	if code != 0 {
		t.Fatalf("batch --plain exited %d:\n%s", code, plain)
	}
	for _, want := range []string{"Files: 2 processed, 0 skipped, 0 failed, 2 total", "model_calls: 2", "Processing time:"} {
		if !strings.Contains(plain, want) {
			t.Errorf("--plain batch output is missing %q:\n%s", want, plain)
		}
	}
}

// Defends the --min forms: one line, abbreviated keys, the payload still
// present — the answer for a single prompt, the per-file rows for a batch.
func TestPromptMinimalOutput(t *testing.T) {
	srv, _ := fakePromptEndpoint(t, func(string) string { return "the answer" })
	pointPromptAt(t, srv)

	code, out, _ := runPromptCmd(t, "prompt", "--prompt", "q", "--json", "--min")
	if code != 0 || strings.Count(out, "\n") != 1 || !strings.Contains(out, "the answer") || !strings.Contains(out, "\"a\":1") {
		t.Fatalf("the minimal single result is not one line with the answer and attempts:\n%s", out)
	}

	dir := t.TempDir()
	files := writePromptBatch(t, dir, 2, func(i int) string { return fmt.Sprintf("f%d", i) })
	tpl := writePromptTemplate(t, dir, "[[CONTENT]]")
	code, out, _ = runPromptCmd(t, "prompt", "--template", tpl, "--files", strings.Join(files, ","), "--output-dir", filepath.Join(dir, "out"), "--json", "--min")
	if code != 0 {
		t.Fatalf("minimal batch exited %d:\n%s", code, out)
	}
	for _, want := range []string{"\"tf\":2", "\"pf\":2", "\"r\":[", "\"s\":\"success\""} {
		if !strings.Contains(out, want) {
			t.Errorf("the minimal batch result is missing %q:\n%s", want, out)
		}
	}
}

// Defends --file as a prompt source and the error when the file cannot be
// read (a usage error, before any model call), and the batch help[] under
// TOON: a failed batch names --skip-existing as the way to keep the files
// that already succeeded.
func TestPromptFileSourceAndBatchHelp(t *testing.T) {
	srv, calls := fakePromptEndpoint(t, func(string) string { return "ok" })
	pointPromptAt(t, srv)
	dir := t.TempDir()
	q := filepath.Join(dir, "q.txt")
	if err := os.WriteFile(q, []byte("the question"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out, _ := runPromptCmd(t, "prompt", "--file", q, "--json")
	r := decodePromptResult(t, out)
	if code != 0 || r.Response != "ok" {
		t.Fatalf("the --file run did not answer (exit %d):\n%s", code, out)
	}
	if seen := calls(); len(seen) != 1 || seen[0].User != "the question" {
		t.Errorf("the model did not see the file's content: %+v", seen)
	}

	code, out, _ = runPromptCmd(t, "prompt", "--file", filepath.Join(dir, "missing.txt"), "--json")
	if code != 2 || !strings.Contains(out, "failed to read prompt file") {
		t.Fatalf("an unreadable --file is not a usage error (exit %d):\n%s", code, out)
	}

	// A failed batch under TOON carries help[] naming --skip-existing.
	failing, _ := fakePromptEndpoint(t, func(string) string { return "ERROR: no" })
	pointPromptAt(t, failing)
	files := writePromptBatch(t, dir, 1, func(i int) string { return "x" })
	tpl := writePromptTemplate(t, dir, "[[CONTENT]]")
	code, out, _ = runPromptCmd(t, "prompt", "--template", tpl, "--files", strings.Join(files, ","), "--output-dir", filepath.Join(dir, "out"))
	if code != 1 {
		t.Fatalf("a failed batch exited %d, want 1:\n%s", code, out)
	}
	if !strings.Contains(out, "help[") || !strings.Contains(out, "--skip-existing") {
		t.Errorf("the failed batch's help[] does not name --skip-existing:\n%s", out)
	}
}

// A malformed glob or --files entry is a usage error, not a silent empty
// batch.
func TestPromptBatchBadPatternIsAUsageError(t *testing.T) {
	srv, calls := fakePromptEndpoint(t, func(string) string { return "x" })
	pointPromptAt(t, srv)
	dir := t.TempDir()
	tpl := writePromptTemplate(t, dir, "[[CONTENT]]")

	code, out, _ := runPromptCmd(t, "prompt", "--template", tpl, "--glob", "[", "--output-dir", filepath.Join(dir, "out"), "--json")
	if code != 2 || !strings.Contains(out, "glob") {
		t.Fatalf("a malformed --glob is not a usage error (exit %d):\n%s", code, out)
	}
	code, out, _ = runPromptCmd(t, "prompt", "--template", tpl, "--files", "[", "--output-dir", filepath.Join(dir, "out"), "--json")
	if code != 2 || !strings.Contains(out, "pattern") {
		t.Fatalf("a malformed --files pattern is not a usage error (exit %d):\n%s", code, out)
	}
	if len(calls()) != 0 {
		t.Errorf("the model was called despite the usage errors")
	}
}
