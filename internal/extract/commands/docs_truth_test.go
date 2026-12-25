package commands

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	goaxi "github.com/samestrin/go-axi"
)

// These tests defend the user-facing docs (README.md, docs/output.md and the
// committed Agent Skill) against the epic 09 drift they carried once: the
// docs described text as the default, errors on stderr, help[] as --axi-only
// and setup as Claude-Code-only, while the code had moved to TOON by default,
// errors on stdout and three setup targets. Each test first probes the live
// behaviour through run, then fails on a doc that claims the opposite, so a
// doc cannot pass by staying silent while the code changes under it.

// TestDocsMatchTheTOONDefault defends the default-output claim: a bare run is
// TOON with help[], so no doc may describe text as the default or --axi as
// the switch that turns TOON on, and each output doc must name --plain, the
// flag that selects text.
func TestDocsMatchTheTOONDefault(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(nil, &out, &errb); code != 0 {
		t.Fatalf("bare run exited %d: %s", code, errb.String())
	}
	if json.Valid(out.Bytes()) || !strings.Contains(out.String(), "help[") {
		t.Fatalf("bare run is not TOON with help[]; the probe, not the docs, is wrong:\n%s", out.String())
	}
	for _, doc := range []string{"README.md", "docs/output.md"} {
		s := readRepoFile(t, doc)
		if !strings.Contains(s, "--plain") {
			t.Errorf("%s never names --plain, the flag that selects text output", doc)
		}
		for _, stale := range []string{
			"text by default",
			"Text (default)",
			"switches output to TOON",
			"next steps appear only",
		} {
			if strings.Contains(s, stale) {
				t.Errorf("%s claims %q, but TOON with help[] is the default", doc, stale)
			}
		}
	}
}

// TestDocsMatchTheFetchEnvelope defends the epic 10 fetch truth: a successful
// fetch is a TOON envelope with the whole-body size, a truncated flag and
// help[] naming --full, and --full returns the whole body. No doc may still
// describe a successful fetch as a raw-byte pipe or say no command has
// --full. The probes run first, so a doc fails only while the code agrees
// with the contract the docs must state.
func TestDocsMatchTheFetchEnvelope(t *testing.T) {
	body := strings.Repeat("0123456789abcdef\n", 512) // 8704 bytes, over the 4096 default
	srv := pageServer(t, http.StatusOK, body)

	code, doc, out := runDoc(t, "fetch", srv.URL)
	if code != 0 || doc["truncated"] != true || !strings.Contains(out, fmt.Sprintf("bytes: %d", len(body))) {
		t.Fatalf("default fetch is not a cut envelope with the whole-body size; the probe, not the docs, is wrong (exit %d):\n%s", code, out)
	}
	if b, _ := doc["body"].(string); len(b) >= len(body) {
		t.Fatalf("default fetch did not cut the body; the probe, not the docs, is wrong:\n%s", out)
	}
	if !strings.Contains(out, "--full") {
		t.Fatalf("a cut envelope's help[] does not name --full; the probe, not the docs, is wrong:\n%s", out)
	}
	code, doc, out = runDoc(t, "fetch", srv.URL, "--full")
	if code != 0 || doc["truncated"] != false || doc["body"] != body {
		t.Fatalf("--full did not return the whole body; the probe, not the docs, is wrong (exit %d):\n%s", code, out)
	}

	for _, path := range []string{"README.md", "docs/output.md", "docs/axi-audit.md", "docs/axi-catalog-entry.yaml"} {
		s := readRepoFile(t, path)
		for _, stale := range []string{
			"fetch is not TOON", "`fetch` is not TOON",
			"no command has --full", "no command has `--full`",
			"stays the raw body",
			"prints the raw body",
			"fetch prints the whole body",
			"byte for byte in every encoding mode",
		} {
			if strings.Contains(s, stale) {
				t.Errorf("%s claims %q, but fetch prints a TOON envelope with --head and --full", path, stale)
			}
		}
	}
}

// TestDocsSayErrorsGoToStdout defends the error-stream claim: an error is on
// stdout in the active format with stderr empty, so no doc may put the
// failure reason on stderr, and the Agent Skill must say stdout.
func TestDocsSayErrorsGoToStdout(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"--bogus"}, &out, &errb); code != 2 {
		t.Fatalf("unknown flag exited %d, want 2", code)
	}
	if out.Len() == 0 || errb.Len() != 0 {
		t.Fatalf("error not on stdout with empty stderr; the probe, not the docs, is wrong: stdout=%q stderr=%q", out.String(), errb.String())
	}
	for _, doc := range []string{"README.md", "docs/output.md", "integrations/claude-code/skill/SKILL.md"} {
		s := readRepoFile(t, doc)
		for _, stale := range []string{
			"reason on stderr",
			"reason is on stderr",
			"print on stderr",
			"errors stay on stderr",
		} {
			if strings.Contains(s, stale) {
				t.Errorf("%s claims %q, but errors are on stdout in every format", doc, stale)
			}
		}
	}
	if s := readRepoFile(t, "integrations/claude-code/skill/SKILL.md"); !strings.Contains(s, "on stdout") {
		t.Error("the Agent Skill does not say the failure reason is on stdout")
	}
}

// TestSkillDescribesTheFetchEnvelope defends the epic 10 skill text: fetch
// now prints a capped TOON envelope, so an Agent Skill that still describes
// fetch as "fetches a URL" would leave an agent with a 4096-byte cut and no
// idea how to get the rest. The probe first proves the live behaviour (a page
// over 4096 bytes comes back truncated with help[] naming --full), then fails
// on a skill that does not name the envelope and the flags that control it.
func TestSkillDescribesTheFetchEnvelope(t *testing.T) {
	t.Setenv("FETCH_MAX_RETRIES", "0")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("a", 5000)))
	}))
	t.Cleanup(srv.Close)
	var out, errb bytes.Buffer
	if code := run([]string{"fetch", srv.URL}, &out, &errb); code != 0 {
		t.Fatalf("fetch exited %d: %s%s", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "truncated: true") || !strings.Contains(out.String(), "--full") {
		t.Fatalf("a 5000-byte page is not a truncated envelope with help[] naming --full; the probe, not the skill, is wrong:\n%s", out.String())
	}
	s := readRepoFile(t, "integrations/claude-code/skill/SKILL.md")
	for _, want := range []string{"truncated", "4096", "--head", "--full", "--fields", "--output"} {
		if !strings.Contains(s, want) {
			t.Errorf("the Agent Skill does not name %q, so an agent cannot learn the fetch envelope from it", want)
		}
	}
}

// TestReadmeNamesEverySetupTarget defends the setup claim: the default setup
// plans a write for every registered target, so the README must name each
// target and the --target flag, and must not claim setup is Claude-Code-only.
// A new target registered in setupTargetList without a README mention fails
// here too.
func TestReadmeNamesEverySetupTarget(t *testing.T) {
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := run([]string{"setup", "--dir", dir, "--dry-run"}, &out, &errb); code != 0 {
		t.Fatalf("setup --dry-run exited %d: %s", code, errb.String())
	}
	display := map[string]string{"claude": "Claude Code", "codex": "Codex", "opencode": "OpenCode"}
	for _, name := range targetNames() {
		if !strings.Contains(out.String(), "."+name) {
			t.Fatalf("default setup did not plan the %s target; the probe, not the docs, is wrong:\n%s", name, out.String())
		}
	}
	readme := readRepoFile(t, "README.md")
	for _, name := range targetNames() {
		want, ok := display[name]
		if !ok {
			t.Fatalf("setup target %q has no display name in this test; document it in the README and add it here", name)
		}
		if !strings.Contains(readme, want) {
			t.Errorf("README does not name the %s setup target", want)
		}
	}
	if !strings.Contains(readme, "--target") {
		t.Error("README does not name setup's --target flag")
	}
	for _, stale := range []string{"targets Claude Code only", "no Codex or OpenCode target"} {
		if strings.Contains(readme, stale) {
			t.Errorf("README claims %q, but setup registers every target by default", stale)
		}
	}
	var help, helpErr bytes.Buffer
	if code := run([]string{"setup", "--help"}, &help, &helpErr); code != 0 {
		t.Fatalf("setup --help exited %d: %s", code, helpErr.String())
	}
	if !strings.Contains(help.String(), "--target") {
		t.Error("setup --help does not list --target")
	}
	for _, name := range targetNames() {
		if !strings.Contains(help.String(), name) {
			t.Errorf("setup --help does not name the %s target", name)
		}
	}
}

// TestDocsDescribeChunkedModelInput defends epic 12's docs truth (T4):
// extract-relevant reads each input in chunks that each fit one prompt,
// --max-chunks bounds the chunks sent (one model call per chunk, counted in
// model_calls), and no doc may still claim the model reads only the first
// 30,000 bytes of an input. The probe first proves the live behaviour — a
// file over the bound reports unread chunks naming --max-chunks, and
// model_calls equals the requests that actually arrived — then fails on a
// doc that states the old cut or does not name the bound and its cost.
func TestDocsDescribeChunkedModelInput(t *testing.T) {
	var calls atomic.Int32
	srv := fakeLLM(t, func(string) string { calls.Add(1); return "kept" })
	pointExtractRelevantAt(t, srv)
	big := filepath.Join(t.TempDir(), "big.md")
	if err := os.WriteFile(big, []byte(strings.Repeat("x", 40000)), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runCLI(t, "extract-relevant", "--path", big, "--context", "c", "--max-chunks", "1", "--json")
	var r ExtractRelevantResult
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	if code != 0 || !strings.Contains(r.Truncated, "--max-chunks") || r.ModelCalls == nil || *r.ModelCalls != int64(calls.Load()) {
		t.Fatalf("a file over --max-chunks 1 is not a truncated result whose model_calls counts the real calls; the probe, not the docs, is wrong (exit %d):\n%s", code, out)
	}

	for _, path := range []string{"README.md", "docs/output.md", "docs/axi-audit.md", "docs/axi-catalog-entry.yaml", "integrations/claude-code/skill/SKILL.md"} {
		s := readRepoFile(t, path)
		for _, stale := range []string{
			"cuts each prompt",
			"only the first 30,000 bytes",
			"each prompt cut at 30,000 bytes",
			"cut their model input at a fixed limit",
			"30,000-byte input",
		} {
			if strings.Contains(s, stale) {
				t.Errorf("%s claims %q, but extract-relevant reads in chunks bounded by --max-chunks, not a 30,000-byte cut", path, stale)
			}
		}
		for _, want := range []string{"--max-chunks", "model_calls"} {
			if !strings.Contains(s, want) {
				t.Errorf("%s does not name %q, so a reader cannot learn the chunk bound and its cost from it", path, want)
			}
		}
	}

	var help, helpErr bytes.Buffer
	if code := run([]string{"extract-relevant", "--help"}, &help, &helpErr); code != 0 {
		t.Fatalf("extract-relevant --help exited %d: %s", code, helpErr.String())
	}
	if !strings.Contains(help.String(), "chunk") {
		t.Error("extract-relevant --help does not say the input is read in chunks")
	}
}

// standaloneOurRe is the docs-style guard of epic 15 T2: the house style
// speaks to the reader ("your"), never about the authors ("our"). The old
// ad-hoc check was `rg "our "`, which also matched "your " and "four " and
// forced unnatural prose ("not on PATH", "4 fields") into the docs. \bour\b
// matches only the standalone word; (?i) so a sentence-initial "Our" is
// caught too.
var standaloneOurRe = regexp.MustCompile(`(?i)\bour\b`)

// ourStyleViolations returns each line holding a standalone "our", numbered
// from 1, so a failure names the file and line to fix.
func ourStyleViolations(s string) []string {
	var bad []string
	for i, line := range strings.Split(s, "\n") {
		if standaloneOurRe.MatchString(line) {
			bad = append(bad, fmt.Sprintf("%d: %s", i+1, line))
		}
	}
	return bad
}

// TestDocsStyleGuardBothWays proves the guard itself, independent of the
// committed docs: it must flag a standalone "our" (any case, any position,
// beside punctuation) and must pass the words the old `rg "our "` check
// false-positived on — "your" and "four" — plus other words that merely
// contain the letters. Without this, a guard narrowed into matching nothing
// would still "pass" on clean docs.
func TestDocsStyleGuardBothWays(t *testing.T) {
	for _, bad := range []string{
		"our tool keeps the diff small",
		"Our tool keeps the diff small",
		"OUR tool keeps the diff small",
		"keep the diff small — our rule",
		"the rule (our own) holds",
		"our",
	} {
		if got := ourStyleViolations(bad); len(got) == 0 {
			t.Errorf("guard passed a standalone our: %q", bad)
		}
	}
	for _, good := range []string{
		"copy the binary onto your PATH",
		"rows default to four fields",
		"yours, hourly, colour, flour, pour, labour, four",
		"your four-colour output",
	} {
		if got := ourStyleViolations(good); len(got) != 0 {
			t.Errorf("guard flagged %q, which has no standalone our: %v", good, got)
		}
	}
}

// TestDocsAvoidStandaloneOur defends the house style on the real docs: no
// standalone "our" in README.md, CHANGELOG.md or any text file under docs/.
// Binary files (the demo GIF) are skipped by UTF-8 validity, so a new text
// file under docs/ is covered without maintaining an extension list.
func TestDocsAvoidStandaloneOur(t *testing.T) {
	for _, path := range []string{"README.md", "CHANGELOG.md"} {
		for _, v := range ourStyleViolations(readRepoFile(t, path)) {
			t.Errorf("%s:%s uses the standalone word our; speak to the reader (your) instead", path, v)
		}
	}
	root := filepath.Join("..", "..", "..", "docs")
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !utf8.Valid(b) {
			return nil // binary, e.g. docs/demo/llm-extract.gif
		}
		rel, _ := filepath.Rel(filepath.Join("..", "..", ".."), path)
		for _, v := range ourStyleViolations(string(b)) {
			t.Errorf("%s:%s uses the standalone word our; speak to the reader (your) instead", rel, v)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestDocsKeepNaturalProse pins the prose the old `rg "our "` check forced
// out (epic 15 T2): second-person "your PATH" / "your INSTALL_DIR" in the
// README and "four fields" (house style spells numbers under ten) in the
// audit and the catalog entry. It fails if a future edit dodges the style
// guard by mangling the prose again instead of writing it naturally.
func TestDocsKeepNaturalProse(t *testing.T) {
	readme := readRepoFile(t, "README.md")
	for _, want := range []string{"your `PATH`", "your `INSTALL_DIR`"} {
		if !strings.Contains(readme, want) {
			t.Errorf("README does not say %q; the second-person prose was restored in epic 15 T2 and must stay", want)
		}
	}
	for _, path := range []string{"docs/axi-audit.md", "docs/axi-catalog-entry.yaml"} {
		if s := readRepoFile(t, path); !strings.Contains(s, "four fields") {
			t.Errorf("%s does not say \"four fields\"; house style spells numbers under ten (epic 15 T2)", path)
		}
	}
}

// TestDocsDescribeFetchMarkdown defends epic 11's fetch --format markdown:
// the probe first proves the live behaviour (the body is Markdown, and the
// envelope carries source_bytes, title and byline), then fails on a doc that
// does not name the format or still says raw is the only one. A page that is
// not HTML is probed too, so the docs' exit-1 claim is checked against the
// code rather than restated.
func TestDocsDescribeFetchMarkdown(t *testing.T) {
	t.Setenv("FETCH_MAX_RETRIES", "0")
	p := serveMarkdownPage(t, "text/html", readFixture(t, mdFixture))
	code, doc, out := runDoc(t, "fetch", p.url, "--format", "markdown")
	if code != 0 || doc["format"] != "markdown" {
		t.Fatalf("--format markdown is not the live format; the probe, not the docs, is wrong (exit %d):\n%s", code, out)
	}
	for _, field := range []string{"source_bytes", "title", "byline"} {
		if _, ok := doc[field]; !ok {
			t.Fatalf("markdown envelope has no %q; the probe, not the docs, is wrong:\n%s", field, out)
		}
	}
	plain := serveMarkdownPage(t, "text/plain", []byte("not html"))
	if code, out, _ := runCLI(t, "fetch", plain.url, "--format", "markdown"); code != 1 || !strings.Contains(out, "--format markdown") {
		t.Fatalf("a non-HTML page is not an exit-1 error naming --format markdown; the probe, not the docs, is wrong (exit %d):\n%s", code, out)
	}

	for _, path := range []string{"README.md", "docs/output.md", "integrations/claude-code/skill/SKILL.md"} {
		s := readRepoFile(t, path)
		if !strings.Contains(s, "--format markdown") {
			t.Errorf("%s does not name --format markdown, so a reader cannot learn the format from it", path)
		}
		for _, stale := range []string{"`raw` only", "accepts only `raw`", "rejected until ported"} {
			if strings.Contains(s, stale) {
				t.Errorf("%s claims %q, but --format takes raw or markdown", path, stale)
			}
		}
	}
}

// TestDocsMatchMinimalErrorKeys defends epic 14's minimal error shape: under
// --json --min an error is one line with the abbreviated keys err and msg and
// no n, while TOON keeps error and message. The probes run first, so docs
// fails only while the code agrees with the contract it must state.
func TestDocsMatchMinimalErrorKeys(t *testing.T) {
	code, out, errb := runCLI(t, "extract-links", "--json", "--min", "--bogus")
	if code != 2 || errb != "" {
		t.Fatalf("extract-links --json --min --bogus exited %d (stderr %q), want 2 with empty stderr", code, errb)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("minimal JSON error is not one JSON document: %v\n%s", err, out)
	}
	if doc["err"] != true || doc["msg"] == "" {
		t.Fatalf("minimal JSON error has no err/msg; the probe, not the docs, is wrong:\n%s", out)
	}
	for _, k := range []string{"error", "message", "n"} {
		if _, ok := doc[k]; ok {
			t.Fatalf("minimal JSON error carries the key %q; the probe, not the docs, is wrong:\n%s", k, out)
		}
	}
	_, toon, _ := runCLI(t, "extract-links", "--bogus")
	if !strings.Contains(toon, "error: true") || !strings.Contains(toon, "message:") {
		t.Fatalf("TOON error lost its full keys; the probe, not the docs, is wrong:\n%s", toon)
	}

	docs := readRepoFile(t, "docs/output.md")
	for _, want := range []string{"`err`", "`msg`"} {
		if !strings.Contains(docs, want) {
			t.Errorf("docs/output.md never names %s, so a --min JSON caller cannot learn the error keys from it", want)
		}
	}
	if strings.Contains(docs, "`--json`: one `{\"error\": true, \"message\": ...}` document.") &&
		!strings.Contains(docs, "With `--min`") {
		t.Error("docs/output.md still gives {error, message} as the only --json error shape")
	}
}

// TestChangelogRecordsEveryEpicFix defends epic 14 T6: each of T1 to T4 has a
// Fixed entry in 2.2.0, the release that shipped them, and the file names no
// issue id or epic number, so a reader gets the change in user terms and no
// internal reference. The entries are looked up in 2.2.0 by name, not in the
// first non-empty entry, so a later Unreleased note does not fail this check.
func TestChangelogRecordsEveryEpicFix(t *testing.T) {
	log := readRepoFile(t, "CHANGELOG.md")
	for _, bad := range regexp.MustCompile(`\bEST-\d+\b|\bepic [0-9]+\b`).FindAllString(log, -1) {
		t.Errorf("CHANGELOG.md names %q; a changelog entry describes the change to a user, not the issue or epic behind it", bad)
	}

	const name = "2.2.0"
	entry := changelogVersionEntry(log, name)
	if entry == "" {
		t.Fatalf("CHANGELOG.md has no %s entry", name)
	}
	for _, want := range []struct{ change, probe string }{
		{"T1", "converts to no Markdown text"},
		{"T2", "--full` with `--output"},
		{"T3", "`err`"},
		{"T4", "mailto"},
	} {
		if !strings.Contains(entry, want.probe) {
			t.Errorf("%s does not record %s (no %q), so a reader cannot learn that change from the changelog", name, want.change, want.probe)
		}
	}
}

// changelogVersionEntry returns the body of the changelog entry whose heading
// names version, or "" when there is none.
func changelogVersionEntry(log, version string) string {
	headings := regexp.MustCompile(`(?m)^## \[([^]]+)\]`).FindAllStringSubmatchIndex(log, -1)
	for i, heading := range headings {
		if log[heading[2]:heading[3]] != version {
			continue
		}
		end := len(log)
		if i+1 < len(headings) {
			end = headings[i+1][0]
		}
		return log[heading[1]:end]
	}
	return ""
}

// activeChangelogEntry returns Unreleased while it has content, or the first
// dated version after release prep leaves Unreleased empty. Restricting the
// checks to this entry prevents an old release from hiding a missing new note.
func activeChangelogEntry(log string) (name, entry string) {
	headings := regexp.MustCompile(`(?m)^## \[([^]]+)\]`).FindAllStringSubmatchIndex(log, -1)
	for i, heading := range headings {
		name = log[heading[2]:heading[3]]
		start := heading[1]
		end := len(log)
		if i+1 < len(headings) {
			end = headings[i+1][0]
		}
		entry = log[start:end]
		if strings.TrimSpace(entry) != "" {
			return name, entry
		}
	}
	return "", ""
}

// TestActiveChangelogEntry defends release prep against both stale-section
// layouts: notes still under Unreleased and notes moved to a dated version.
func TestActiveChangelogEntry(t *testing.T) {
	for _, tc := range []struct{ name, log, wantName, wantBody string }{
		{"unreleased", "# Changelog\n## [Unreleased]\n\nnew fix\n## [1.0.0] - 2026-01-01\nold fix\n", "Unreleased", "new fix"},
		{"released", "# Changelog\n## [Unreleased]\n\n## [1.1.0] - 2026-01-02\nnew fix\n## [1.0.0] - 2026-01-01\nold fix\n", "1.1.0", "new fix"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name, entry := activeChangelogEntry(tc.log)
			if name != tc.wantName || !strings.Contains(entry, tc.wantBody) {
				t.Fatalf("activeChangelogEntry() = %q, %q; want %q containing %q", name, entry, tc.wantName, tc.wantBody)
			}
		})
	}
	if name, entry := activeChangelogEntry("# Changelog\n## [Unreleased]\n"); name != "" || entry != "" {
		t.Fatalf("empty changelog selected %q with body %q", name, entry)
	}
}

// TestDocsDescribeSchema defends epic 13's docs truth (T6): --schema is
// documented where a reader meets it — README.md, docs/output.md, the Agent
// Skill and --help — and no doc calls an invalid answer data. The probes run
// first, so the docs fail only while the code holds the contract stated: a
// validated answer is data, an answer still invalid after the retry is exit 1
// with invalid_output and no data, and a schema whose root is not an object is
// exit 2. A doc that stays silent about --schema cannot pass.
func TestDocsDescribeSchema(t *testing.T) {
	path := writeTemp(t, "price.md", "the price is 42")
	m := newSchemaModel(t, `{"price": 42}`)

	code, out, _ := runCLI(t, "extract-relevant", "--path", path, "--context", "the price", "--schema", priceSchema, "--json")
	var r ExtractRelevantResult
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("a --schema run did not print JSON: %v\n%s", err, out)
	}
	if code != 0 || len(r.Data) == 0 {
		t.Fatalf("a validated --schema answer is not carried as data; the probe, not the docs, is wrong (exit %d):\n%s", code, out)
	}

	m.mu.Lock()
	m.answer = "the price is 42"
	m.mu.Unlock()
	code, out, _ = runCLI(t, "extract-relevant", "--path", path, "--context", "the price", "--schema", priceSchema, "--json")
	r = ExtractRelevantResult{}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("a failed --schema run did not print JSON: %v\n%s", err, out)
	}
	if code != 1 || r.InvalidOutput == "" || len(r.Data) != 0 {
		t.Fatalf("an answer invalid after one retry is not exit 1 with invalid_output and no data; the probe, not the docs, is wrong (exit %d):\n%s", code, out)
	}

	arraySchema := writeTemp(t, "array.schema.json", `[1, 2]`)
	if code, out, _ := runCLI(t, "extract-relevant", "--path", path, "--context", "c", "--schema", arraySchema); code != 2 {
		t.Fatalf("a schema whose root is an array is not a usage error (exit %d); the probe, not the docs, is wrong:\n%s", code, out)
	}

	for _, doc := range []string{"README.md", "docs/output.md", "integrations/claude-code/skill/SKILL.md"} {
		s := readRepoFile(t, doc)
		for _, want := range []string{"--schema", "invalid_output", "`data`"} {
			if !strings.Contains(s, want) {
				t.Errorf("%s does not name %s, so a reader cannot learn what --schema returns or how it fails", doc, want)
			}
		}
	}

	var help, helpErr bytes.Buffer
	if code := run([]string{"extract-relevant", "--help"}, &help, &helpErr); code != 0 {
		t.Fatalf("extract-relevant --help exited %d: %s", code, helpErr.String())
	}
	for _, want := range []string{"--schema", "response_format"} {
		if !strings.Contains(help.String(), want) {
			t.Errorf("extract-relevant --help does not name %s, so a caller cannot learn the flag from it", want)
		}
	}
}

// TestDocsDescribeRunWideResponseFormatFallback defends the run-wide 400
// fallback: after the first refusal, later requests omit response_format and
// the refused request stays uncounted. The live 400-then-retry probe runs
// first, then fails on either user-facing page that still says every request
// sends response_format or omits the run-wide and accounting rules.
func TestDocsDescribeRunWideResponseFormatFallback(t *testing.T) {
	m := newSchemaModel(t, `{"price":3}`)
	m.rejectFormat = true
	file := writeTemp(t, "page.txt", "The widget costs 3 dollars.")
	code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "price", "--schema", priceSchema, "--json")
	if code != 0 {
		t.Fatalf("400-then-fallback schema run exited %d:\n%s", code, out)
	}
	sent := m.sent()
	if len(sent) != 2 || len(sent[0].ResponseFormat) == 0 || len(sent[1].ResponseFormat) != 0 {
		t.Fatalf("requests do not show one refusal followed by a fallback without response_format; the probe, not the docs, is wrong: %+v", sent)
	}
	got := schemaRunResult(t, out)
	if got.ModelCalls == nil || *got.ModelCalls != 1 {
		t.Fatalf("model_calls = %v, want 1 with the refused request uncounted; the probe, not the docs, is wrong", got.ModelCalls)
	}

	for _, path := range []string{"README.md", "docs/output.md"} {
		s := readRepoFile(t, path)
		if strings.Contains(s, "Each request sends the schema with `response_format: json_schema`") {
			t.Errorf("%s still claims every request sends response_format, although the first 400 disables it for the rest of the run", path)
		}
		for _, want := range []string{"after the first 400", "validation retry", "later chunks", "not counted", "`model_calls`", "`bytes_sent`"} {
			if !strings.Contains(s, want) {
				t.Errorf("%s does not state %q for the run-wide response_format fallback", path, want)
			}
		}
	}
}

// TestDocsDescribePlainCostDirectoryFailuresAndRunDeadline defends epic 16
// T5: docs/output.md describes the plain cost line, the directory failure
// list and its five-file cap, and the whole-run deadline, and each statement
// matches the merged code. The probes run first, so the doc fails only while
// the code holds the contract stated.
func TestDocsDescribePlainCostDirectoryFailuresAndRunDeadline(t *testing.T) {
	m := newSchemaModel(t, "the passage")
	file := writeTemp(t, "page.txt", "a document")
	code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "x", "--plain")
	wantCost := fmt.Sprintf("model_calls: 1, bytes_sent: %d", wantPromptBytes(t, m))
	if code != 0 || !hasLine(out, wantCost) {
		t.Fatalf("--plain does not print the cost line %q; the probe, not the docs, is wrong (exit %d):\n%s", wantCost, code, out)
	}

	names := []string{"a.md", "b.md", "c.md", "d.md", "e.md", "f.md", "g.md"}
	failing := map[string]bool{}
	for _, n := range names {
		failing[n] = true
	}
	failingDirRecorder(t, failing)
	dir := t.TempDir()
	files := map[string]string{"good.md": "good body\n"}
	for _, n := range names {
		files[n] = paragraphDoc(600)
	}
	writeFiles(t, dir, files)
	code, out, _ = runCLI(t, "extract-relevant", "--path", dir, "--context", "c", "--json")
	got := decodeExtractResult(t, out)
	if code != 1 || !strings.Contains(got.Error, "7 of 8 files failed") || !strings.Contains(got.Error, "and 2 more") {
		t.Fatalf("a directory run past five failed files does not cap the list with an 'and N more' note; the probe, not the docs, is wrong (exit %d): %q", code, got.Error)
	}

	if got := runDeadline(60, 2, 8); got != 18*time.Minute {
		t.Fatalf("runDeadline(60, 2, 8) = %v, want one --timeout per map and reduce call; the probe, not the docs, is wrong", got)
	}

	docs := readRepoFile(t, "docs/output.md")
	for _, want := range []string{
		"model_calls: <n>, bytes_sent: <n>",
		"capped at five files",
		"and N more",
		"files x (--max-chunks + 1)",
		"whole-run deadline",
	} {
		if !strings.Contains(docs, want) {
			t.Errorf("docs/output.md does not name %q, so a reader cannot learn what the code reports", want)
		}
	}
	if strings.Contains(docs, "three-line summary") {
		t.Error("docs/output.md still calls the -o --plain summary three lines, but it prints the cost line too")
	}
}

// TestDocsSayEmptyBodyIsNotABrowserProblem defends the docs' side of the
// empty-body refusal: the four surfaces described an empty or whitespace-only
// text body's refusal through the no-text reason, whose help step says a
// browser tool — advice that misleads, because the server sent nothing and no
// browser finds more. The probe first proves the live behaviour: an empty JSON
// body fails with its own reason and a check-the-URL help step naming
// `llm-extract fetch`, no browser advice and no model call, while an HTML page
// with no readable text keeps the browser reason and step, so a docs edit that
// over-corrects into "no browser anywhere" fails here too. Only then does the
// test fail on a surface — docs/output.md, the README Limits bullet, the
// committed SKILL.md, or the setupSkill constant — that still attributes a
// browser to the empty body or never names the empty body's reason.
func TestDocsSayEmptyBodyIsNotABrowserProblem(t *testing.T) {
	rec := newMapRecorder(t, func(string) (string, int) { return "a part", http.StatusOK })

	emptyJSON := serveBody(t, "application/json", []byte(""))
	code, out, _ := runCLI(t, "extract-relevant", "--path", emptyJSON, "--context", "c", "--json")
	if code != 1 {
		t.Fatalf("an empty JSON body exited %d, want 1; the probe, not the docs, is wrong:\n%s", code, out)
	}
	if got := decodeExtractResult(t, out); !strings.Contains(got.Error, "returned no content") {
		t.Fatalf("an empty JSON body failed with %q, want the empty-body reason; the probe, not the docs, is wrong", got.Error)
	}

	withAXI(t)
	_, out, _ = runCLI(t, "extract-relevant", "--path", emptyJSON, "--context", "c")
	toon, err := goaxi.Decode(strings.NewReader(out))
	if err != nil {
		t.Fatalf("not TOON: %v\n%s", err, out)
	}
	help := fmt.Sprint(toon.(map[string]any)["help"].([]any)...)
	if strings.Contains(help, "browser") {
		t.Fatalf("an empty body's help[] still advises a browser (%q); the probe, not the docs, is wrong", help)
	}
	if !strings.Contains(help, "llm-extract fetch") {
		t.Fatalf("an empty body's help[] does not name the raw-response step %q; the probe, not the docs, is wrong: %q", "llm-extract fetch", help)
	}
	if n := rec.calls.Load(); n != 0 {
		t.Fatalf("%d model calls for an empty body; the probe, not the docs, is wrong", n)
	}

	// Counter-probe: the HTML case keeps its browser advice, so the docs may
	// still say so and the test does not pass an over-correction.
	shell := serveBody(t, "text/html; charset=utf-8", []byte(`<html><head><title>App</title><script src="/app.js"></script></head><body><div id=root></div></body></html>`))
	_, out, _ = runCLI(t, "extract-relevant", "--path", shell, "--context", "c")
	toon, err = goaxi.Decode(strings.NewReader(out))
	if err != nil {
		t.Fatalf("not TOON: %v\n%s", err, out)
	}
	if help := fmt.Sprint(toon.(map[string]any)["help"].([]any)...); !strings.Contains(help, "browser tool") {
		t.Fatalf("a no-readable-text page's help[] lost its browser step (%q); the probe, not the docs, is wrong", help)
	}

	surfaces := map[string]string{
		"docs/output.md": readRepoFile(t, "docs/output.md"),
		"README.md":      readRepoFile(t, "README.md"),
		"integrations/claude-code/skill/SKILL.md": readRepoFile(t, "integrations/claude-code/skill/SKILL.md"),
		"setupSkill": setupSkill,
	}
	stale := map[string]string{
		"docs/output.md": "an empty or whitespace-only text body fails with the no-text reason",
		"README.md":      "and the no-text error's `help[]` step names a browser tool",
		"integrations/claude-code/skill/SKILL.md": "and the no-text error's `help` line names a browser tool",
		"setupSkill": "and the no-text error's `help` line names a browser tool",
	}
	for name, text := range surfaces {
		if !strings.Contains(text, "the server returned no content") {
			t.Errorf("%s never names the empty body's reason %q, so a reader cannot tell it apart from a no-readable-text page", name, "the server returned no content")
		}
		if strings.Contains(text, stale[name]) {
			t.Errorf("%s still describes the empty body's refusal through the no-text reason and its browser step (%q)", name, stale[name])
		}
	}
}

// TestDocsSayNonHTMLBodyIsAnErrorNotNoLinks defends the docs' side of the
// non-HTML refusal: "Empty results" left a PDF, an image or a JSON body
// reading as a page with no links — exit 0 and "no links found", a fact
// about the tool passed off as a fact about the page. The probes prove the
// live behaviour first: a JSON body is refused exit 1 with the content
// type, the refusal carries a help step naming `llm-extract fetch ...
// --output <file>`, and a linkless HTML page still exits 0 with
// "no links found", so a docs edit that over-corrects into "extract-links
// fails on an empty page" fails here too. Only then does the test fail on a
// docs/output.md whose "Empty results" section never names the refusal or
// whose exit-code table leaves it out of the exit 1 row.
func TestDocsSayNonHTMLBodyIsAnErrorNotNoLinks(t *testing.T) {
	jsonURL := serveBody(t, "application/json", []byte(`{"html":"<a href=\"/a\">a</a>"}`))
	code, out, _ := runCLI(t, "extract-links", "--url", jsonURL, "--json")
	if code != 1 {
		t.Fatalf("a JSON body exited %d, want 1; the probe, not the docs, is wrong:\n%s", code, out)
	}
	doc := schemaDoc(t, out, true)
	if got, _ := doc["error"].(string); !strings.Contains(got, `the body is not HTML: content type "application/json"`) {
		t.Fatalf("a JSON body failed with %v, want the non-HTML reason naming the content type; the probe, not the docs, is wrong", doc["error"])
	}

	_, out, _ = runCLI(t, "extract-links", "--url", jsonURL)
	toon := schemaDoc(t, out, false)
	help := fmt.Sprint(toon["help"].([]any)...)
	if !strings.Contains(help, "llm-extract fetch") || !strings.Contains(help, "--output") {
		t.Fatalf("a refused body's help[] does not name the raw-body step %q; the probe, not the docs, is wrong: %q", "llm-extract fetch ... --output <file>", help)
	}

	// Counter-probe: an HTML page with no links is still an empty result, so
	// the docs may keep "no links found" for a page that was parsed.
	linkless := pageServer(t, http.StatusOK, `<html><head><title>Docs</title></head><body></body></html>`)
	code, out, _ = runCLI(t, "extract-links", "--url", linkless.URL)
	if code != 0 || !strings.Contains(out, "no links found") {
		t.Fatalf("a linkless HTML page exited %d or lost its message; the probe, not the docs, is wrong:\n%s", code, out)
	}

	docs := readRepoFile(t, "docs/output.md")
	idx := strings.Index(docs, "## Empty results")
	if idx < 0 {
		t.Fatalf("docs/output.md has no \"Empty results\" section to check")
	}
	rest := docs[idx+len("## Empty results"):]
	end := strings.Index(rest, "\n## ")
	if end >= 0 {
		rest = rest[:end]
	}
	if !strings.Contains(rest, "the body is not HTML") {
		t.Error(`docs/output.md's "Empty results" section never names the non-HTML refusal ("the body is not HTML"), so a reader can still read a PDF as "no links found"`)
	}
	exit1Row := ""
	for _, line := range strings.Split(docs, "\n") {
		if strings.HasPrefix(line, "| 1 |") {
			exit1Row = line
		}
	}
	if !strings.Contains(exit1Row, "extract-links") {
		t.Error("docs/output.md's exit-code 1 row never names the extract-links non-HTML refusal, so the table under-reports what exits 1")
	}
}

// TestDocsDescribeLinkRankingOutputCut defends epic 44's docs truth: a link
// ranking cut at the model's output limit says so, in plain user terms, in
// CHANGELOG.md, docs/output.md and the README. The probes run first, so the
// docs fail only while the code holds the contract they state: a cut ranking
// reply that still parses is ranked and carries the cut note, and one that
// does not parse fails naming the output limit. A doc that stays silent about
// the cut, or still calls the notes output truncation the model commands do
// not have, fails.
func TestDocsDescribeLinkRankingOutputCut(t *testing.T) {
	const rankedCutNote = "the model's reply ended at the model's output limit; the ranking was cut"
	const failedCutNote = "the failed ranking's reply ended at the model's output limit; every link keeps its page-position score"

	// Probe 1: a cut reply that still parses ranks the links and says so.
	rec := newMapRecorder(t, func(string) (string, int) {
		return `{"rankings":[{"index":0,"score":10},{"index":1,"score":95}]}`, http.StatusOK
	})
	rec.finishReason = func(string) string { return "length" }
	code, out, _ := runCLI(t, "extract-links", "--url", linksPage(t), "--context", "documentation", "--json")
	var r ExtractLinksResult
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	if code != 0 || r.Truncated != rankedCutNote {
		t.Fatalf("a cut-but-parsable ranking reply did not rank and carry %q; the probe, not the docs, is wrong (exit %d):\n%s", rankedCutNote, code, out)
	}

	// Probe 2: a cut reply that does not parse fails naming the output limit,
	// keeps every link unranked and says so in the note.
	rec2 := newMapRecorder(t, func(string) (string, int) { return `{"rankings":[{"index":0,"score":95}`, http.StatusOK })
	rec2.finishReason = func(string) string { return "length" }
	code, out, _ = runCLI(t, "extract-links", "--url", linksPage(t), "--context", "documentation", "--json")
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	if code != 1 || !strings.Contains(r.Error, "output limit") || r.Truncated != failedCutNote {
		t.Fatalf("a cut-unparsable ranking reply did not fail naming the output limit and carry %q; the probe, not the docs, is wrong (exit %d):\n%s", failedCutNote, code, out)
	}

	for _, path := range []string{"CHANGELOG.md", "docs/output.md", "README.md"} {
		s := readRepoFile(t, path)
		for _, want := range []string{rankedCutNote, failedCutNote} {
			if !strings.Contains(s, want) {
				t.Errorf("%s does not carry the cut note %q, so a reader cannot learn from it that a ranking cut at the output limit says so", path, want)
			}
		}
		// The README's pinned Limits bullet keeps "not output truncation" — it
		// describes the input limits, which still hold — so the stale-claim check
		// is scoped to the other two files, where the phrase was reworded away.
		if path != "README.md" && strings.Contains(s, "not output truncation") {
			t.Errorf("%s still claims the notes are \"not output truncation\"; the reply cut is reported, so that claim is stale", path)
		}
	}
}
