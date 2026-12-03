package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeCLI writes a script that echoes its arguments (or fails), standing in
// for llm-extract so the argument mapping can be asserted.
func fakeCLI(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "llm-extract")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func text(t *testing.T, raw any) string {
	t.Helper()
	b, _ := json.Marshal(raw)
	return string(b)
}

// Defends the argument mapping: a tool argument that silently stops reaching
// the CLI would change what is fetched without any error. The head/full cases
// defend epic 10's pass-through: an MCP caller must be able to read past the
// default 4096-byte cut, and a false full must not add the flag. head+full is
// passed through unchanged; rejecting it is the CLI's job, not the server's.
func TestBuildMapsArguments(t *testing.T) {
	cases := []struct {
		tool string
		in   string
		want []string
	}{
		{"fetch", `{"url":"http://x","timeout":5,"retries":0,"user_agent":"ua"}`,
			[]string{"fetch", "--timeout", "5", "--retries", "0", "--user-agent", "ua", "--", "http://x"}},
		{"fetch", `{"url":"http://x","head":10}`,
			[]string{"fetch", "--head", "10", "--", "http://x"}},
		{"fetch", `{"url":"http://x","full":true}`,
			[]string{"fetch", "--full", "--", "http://x"}},
		{"fetch", `{"url":"http://x","full":false}`,
			[]string{"fetch", "--", "http://x"}},
		{"fetch", `{"url":"http://x","head":10,"full":true}`,
			[]string{"fetch", "--head", "10", "--full", "--", "http://x"}},
		// EST-8204 item 1: a cut or binary body tells the caller to run
		// again with --output <file>; an MCP caller must be able to.
		// Epic 11 T3: format passes through unchanged; the CLI rejects a
		// format it does not support.
		{"fetch", `{"url":"http://x","format":"markdown"}`,
			[]string{"fetch", "--format", "markdown", "--", "http://x"}},
		{"fetch", `{"url":"http://x","format":"markdown","head":100,"fields":"title,byline"}`,
			[]string{"fetch", "--format", "markdown", "--head", "100", "--fields", "title,byline", "--", "http://x"}},
		{"fetch", `{"url":"http://x","format":"text"}`,
			[]string{"fetch", "--format", "text", "--", "http://x"}},
		{"fetch", `{"url":"http://x","output":"/tmp/page.html","fields":"bytes,output"}`,
			[]string{"fetch", "--output", "/tmp/page.html", "--fields", "bytes,output", "--", "http://x"}},
		// EST-8337 item 1: the url is a positional, so one that looks like a
		// flag was parsed as one; after "--" it is only ever the url.
		{"fetch", `{"url":"--output=/tmp/pwned"}`,
			[]string{"fetch", "--", "--output=/tmp/pwned"}},
		{"extract_links", `{"url":"http://x","context":"c","timeout":3}`,
			[]string{"extract-links", "--url", "http://x", "--context", "c", "--timeout", "3"}},
		{"extract_relevant", `{"path":"p","context":"c","concurrency":4}`,
			[]string{"extract-relevant", "--path", "p", "--context", "c", "--concurrency", "4"}},
		// Epic 13 T5: schema passes through unchanged, inline JSON or file
		// path; the CLI decides which it is and validates it.
		{"extract_relevant", `{"path":"p","context":"c","schema":"{\"type\":\"object\"}"}`,
			[]string{"extract-relevant", "--path", "p", "--context", "c", "--schema", `{"type":"object"}`}},
		{"extract_relevant", `{"path":"p","context":"c","schema":"schema.json"}`,
			[]string{"extract-relevant", "--path", "p", "--context", "c", "--schema", "schema.json"}},
		// Epic 22 T1: a truncated result's help[] says to raise
		// --max-chunks, and an over-cap fetch says to raise --max-bytes;
		// an MCP caller must be able to take either step.
		{"extract_relevant", `{"path":"./f.md","context":"x","max_chunks":16}`,
			[]string{"extract-relevant", "--path", "./f.md", "--context", "x", "--max-chunks", "16"}},
		{"fetch", `{"url":"http://x","max_bytes":33554432}`,
			[]string{"fetch", "--max-bytes", "33554432", "--", "http://x"}},
	}
	for _, c := range cases {
		var a args
		if err := json.Unmarshal([]byte(c.in), &a); err != nil {
			t.Fatal(err)
		}
		for _, tl := range tools {
			if tl.name != c.tool {
				continue
			}
			got, err := tl.build(a)
			if err != nil || !reflect.DeepEqual(got, c.want) {
				t.Errorf("%s: got %v, %v; want %v", c.tool, got, err, c.want)
			}
		}
	}
}

// Defends EST-8204 item 1: the fetch help[] lines and the CLI's binary-body
// hint name --output and --fields, so the tool must offer both, or an MCP
// caller is told to do something it has no way to do. Epic 11 T3 adds format:
// the markdown errors' help[] says to run without --format markdown.
func TestFetchToolOffersOutputAndFields(t *testing.T) {
	for _, tl := range tools {
		if tl.name != "fetch" {
			continue
		}
		props, _ := tl.schema["properties"].(map[string]any)
		for _, k := range []string{"output", "fields", "format"} {
			if _, ok := props[k]; !ok {
				t.Errorf("fetch tool has no %q argument", k)
			}
		}
		if !strings.Contains(tl.description, "output") {
			t.Errorf("fetch description does not mention output: %q", tl.description)
		}
		if !strings.Contains(tl.description, "markdown") {
			t.Errorf("fetch description does not mention markdown: %q", tl.description)
		}
		return
	}
	t.Fatal("no fetch tool")
}

// Defends Epic 22 T1: a truncated extract-relevant result's help[] names a
// run with a raised --max-chunks, so the tool must offer max_chunks and say
// so, or an MCP caller is told to take a step it has no way to take. The CLI
// also takes a URL as --path, which the path description must not hide.
func TestExtractRelevantToolOffersMaxChunks(t *testing.T) {
	for _, tl := range tools {
		if tl.name != "extract_relevant" {
			continue
		}
		props, _ := tl.schema["properties"].(map[string]any)
		if _, ok := props["max_chunks"]; !ok {
			t.Error("extract_relevant tool has no \"max_chunks\" argument")
		}
		if !strings.Contains(tl.description, "max_chunks") {
			t.Errorf("extract_relevant description does not mention max_chunks: %q", tl.description)
		}
		path, _ := props["path"].(map[string]any)
		if d, _ := path["description"].(string); !strings.Contains(d, "URL") {
			t.Errorf("extract_relevant path description does not mention a URL: %q", d)
		}
		return
	}
	t.Fatal("no extract_relevant tool")
}

// Defends Epic 22 T1: a fetch over the body cap fails with a help[] step to
// run again with a larger --max-bytes (fetch.go nextStep), so the tool must
// offer max_bytes, or an MCP caller cannot follow it.
func TestFetchToolOffersMaxBytes(t *testing.T) {
	for _, tl := range tools {
		if tl.name != "fetch" {
			continue
		}
		props, _ := tl.schema["properties"].(map[string]any)
		if _, ok := props["max_bytes"]; !ok {
			t.Error("fetch tool has no \"max_bytes\" argument")
		}
		return
	}
	t.Fatal("no fetch tool")
}

// Defends Epic 22 T3: docs/output.md records, in the MCP paragraph, what T1
// implemented — fetch passes max_bytes to --max-bytes and extract_relevant
// passes max_chunks to --max-chunks, the steps a truncated or over-cap
// result names. The probes drive each tool's build first, so the doc fails
// only while the code holds the stated mapping.
func TestDocsRecordTheMCPMaxBoundsPassThrough(t *testing.T) {
	build := func(name, in string) []string {
		var a args
		if err := json.Unmarshal([]byte(in), &a); err != nil {
			t.Fatal(err)
		}
		for _, tl := range tools {
			if tl.name != name {
				continue
			}
			got, err := tl.build(a)
			if err != nil {
				t.Fatalf("%s build: %v", name, err)
			}
			return got
		}
		t.Fatalf("no %s tool", name)
		return nil
	}
	if got := build("fetch", `{"url":"http://x","max_bytes":33554432}`); !reflect.DeepEqual(got, []string{"fetch", "--max-bytes", "33554432", "--", "http://x"}) {
		t.Fatalf("fetch max_bytes does not reach --max-bytes; the probe, not the docs, is wrong: %v", got)
	}
	if got := build("extract_relevant", `{"path":"p","context":"c","max_chunks":16}`); !reflect.DeepEqual(got, []string{"extract-relevant", "--path", "p", "--context", "c", "--max-chunks", "16"}) {
		t.Fatalf("extract_relevant max_chunks does not reach --max-chunks; the probe, not the docs, is wrong: %v", got)
	}
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "output.md"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	i := strings.Index(s, "## Through llm-extract-mcp")
	if i < 0 {
		t.Fatal("docs/output.md has no Through llm-extract-mcp section")
	}
	for _, want := range []string{"`max_chunks` to `--max-chunks`", "`max_bytes` to `--max-bytes`"} {
		if !strings.Contains(s[i:], want) {
			t.Errorf("docs/output.md's MCP paragraph does not record that the tool passes %s", want)
		}
	}
}

// Defends Epic 13 T5: a call with schema must run the CLI with
// --schema <value>; a server that drops the argument would silently return
// free text where the caller asked for schema-shaped JSON.
func TestExtractRelevantForwardsSchema(t *testing.T) {
	bin := fakeCLI(t, `echo "$@"`)
	r := Run(context.Background(), bin, "extract_relevant",
		json.RawMessage(`{"path":"p","context":"c","schema":"{\"type\":\"object\"}"}`))
	if r.IsError {
		t.Fatalf("unexpected error: %s", text(t, r.Content))
	}
	if got := r.Content[0].(*mcp.TextContent).Text; !strings.Contains(got, `--schema {"type":"object"}`) {
		t.Errorf("CLI did not receive --schema <value>, got: %q", got)
	}

	// No schema argument means no --schema flag: the CLI default stands.
	r = Run(context.Background(), bin, "extract_relevant", json.RawMessage(`{"path":"p","context":"c"}`))
	if r.IsError {
		t.Fatalf("unexpected error: %s", text(t, r.Content))
	}
	if got := r.Content[0].(*mcp.TextContent).Text; strings.Contains(got, "--schema") {
		t.Errorf("absent schema added a flag: %q", got)
	}
}

// Defends Epic 13 T5: the tool must advertise the schema argument, or an MCP
// caller has no way to ask for structured output the CLI supports.
func TestExtractRelevantOffersSchema(t *testing.T) {
	for _, tl := range tools {
		if tl.name != "extract_relevant" {
			continue
		}
		props, _ := tl.schema["properties"].(map[string]any)
		if _, ok := props["schema"]; !ok {
			t.Error("extract_relevant tool has no \"schema\" argument")
		}
		if !strings.Contains(tl.description, "schema") {
			t.Errorf("extract_relevant description does not mention schema: %q", tl.description)
		}
		return
	}
	t.Fatal("no extract_relevant tool")
}

// Defends against running the CLI with a missing required argument.
func TestMissingRequiredArgumentIsError(t *testing.T) {
	r := Run(context.Background(), "/nonexistent", "extract_relevant", json.RawMessage(`{"path":"p"}`))
	if !r.IsError || !strings.Contains(text(t, r.Content), "context") {
		t.Errorf("want error naming context, got %+v", r)
	}
}

// Defends the unknown-tool and bad-JSON paths from reporting success.
func TestUnknownToolAndBadJSON(t *testing.T) {
	if r := Run(context.Background(), "x", "nope", nil); !r.IsError {
		t.Error("unknown tool was not an error")
	}
	if r := Run(context.Background(), "x", "fetch", json.RawMessage(`{`)); !r.IsError {
		t.Error("bad JSON was not an error")
	}
}

// Defends the core rule: a non-zero CLI exit must surface as an error carrying
// stderr, never as an empty successful result.
func TestNonZeroExitIsError(t *testing.T) {
	bin := fakeCLI(t, "echo boom >&2; exit 1")
	r := Run(context.Background(), bin, "fetch", json.RawMessage(`{"url":"http://x"}`))
	if !r.IsError || !strings.Contains(text(t, r.Content), "boom") {
		t.Errorf("want error with stderr, got %+v", r)
	}
}

// Defends that stdout is returned verbatim on success.
func TestSuccessReturnsStdout(t *testing.T) {
	bin := fakeCLI(t, `echo "$@"`)
	r := Run(context.Background(), bin, "fetch", json.RawMessage(`{"url":"http://x"}`))
	if r.IsError || !strings.Contains(text(t, r.Content), "fetch -- http://x") {
		t.Errorf("unexpected result %+v", r)
	}
}

// Defends binary discovery: an override pointing nowhere must fail loudly
// rather than fall back to some other binary.
func TestFindBinary(t *testing.T) {
	t.Setenv(BinaryEnv, filepath.Join(t.TempDir(), "missing"))
	if _, err := FindBinary(); err == nil {
		t.Error("missing override was accepted")
	}
	bin := fakeCLI(t, "true")
	t.Setenv(BinaryEnv, bin)
	if got, err := FindBinary(); err != nil || got != bin {
		t.Errorf("got %q, %v", got, err)
	}
	t.Setenv(BinaryEnv, "")
	t.Setenv("PATH", t.TempDir())
	if _, err := FindBinary(); err == nil {
		t.Error("expected not-found error")
	}
}

func TestNewRegistersEveryTool(t *testing.T) {
	if New("x", "v") == nil || len(ToolNames()) != 3 {
		t.Error("server or tools missing")
	}
}

// Defends the documented discovery order: a binary beside the server wins, and
// PATH is the last resort. Removing either branch must turn this red.
func TestFindBinarySiblingAndPath(t *testing.T) {
	t.Setenv(BinaryEnv, "")
	dir := t.TempDir()
	name := "llm-extract"
	sibling := filepath.Join(dir, name)
	if err := os.WriteFile(sibling, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := executable
	t.Cleanup(func() { executable = old })
	executable = func() (string, error) { return filepath.Join(dir, "llm-extract-mcp"), nil }
	t.Setenv("PATH", t.TempDir())
	if got, err := FindBinary(); err != nil || got != sibling {
		t.Errorf("sibling: got %q, %v; want %q", got, err, sibling)
	}

	pathDir := t.TempDir()
	onPath := filepath.Join(pathDir, name)
	if err := os.WriteFile(onPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	executable = func() (string, error) { return filepath.Join(t.TempDir(), "llm-extract-mcp"), nil }
	t.Setenv("PATH", pathDir)
	if got, err := FindBinary(); err != nil || got != onPath {
		t.Errorf("PATH: got %q, %v; want %q", got, err, onPath)
	}
}

// Defends the required-argument guard on every tool: a missing key must be an
// error naming it, not a CLI run with an empty value.
func TestMissingRequiredArgumentsAllTools(t *testing.T) {
	cases := []struct{ tool, in, key string }{
		{"fetch", `{}`, "url"},
		{"extract_links", `{}`, "url"},
		{"extract_relevant", `{}`, "path"},
		{"extract_relevant", `{"path":"p"}`, "context"},
	}
	for _, c := range cases {
		r := Run(context.Background(), "/nonexistent", c.tool, json.RawMessage(c.in))
		if !r.IsError || !strings.Contains(text(t, r.Content), c.key) {
			t.Errorf("%s %s: want error naming %q, got %+v", c.tool, c.in, c.key, r)
		}
	}
}

// Defends the partial stdout rule: when the CLI writes content to stdout before
// exiting non-zero (a partial result), the MCP error result must carry that stdout
// so an MCP caller sees what the CLI produced, not only the error on stderr.
func TestNonZeroExitIncludesPartialStdout(t *testing.T) {
	bin := fakeCLI(t, `echo "partial content here"; echo "something went wrong" >&2; exit 1`)
	r := Run(context.Background(), bin, "extract_links", json.RawMessage(`{"url":"http://x"}`))
	got := text(t, r.Content)
	if !r.IsError {
		t.Fatal("non-zero exit must be an error")
	}
	if !strings.Contains(got, "partial content here") {
		t.Errorf("error result must include partial stdout, got: %s", got)
	}
	if !strings.Contains(got, "something went wrong") {
		t.Errorf("error result must include stderr, got: %s", got)
	}
}

// Defends the error text when the CLI dies without writing to stderr: it must
// still name the subcommand and carry a reason.
func TestNonZeroExitWithEmptyStderr(t *testing.T) {
	bin := fakeCLI(t, "exit 1")
	r := Run(context.Background(), bin, "fetch", json.RawMessage(`{"url":"http://x"}`))
	got := text(t, r.Content)
	if !r.IsError || !strings.Contains(got, "llm-extract fetch failed: exit status 1") {
		t.Errorf("got %+v %s", r, got)
	}
}

// buildCLI compiles the real llm-extract into a temp dir, so the MCP tests
// below see what the shipped CLI prints rather than what a fake script echoes.
func buildCLI(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "llm-extract")
	out, err := exec.Command("go", "build", "-o", bin, "github.com/samestrin/llm-extract-axi/v2/cmd/llm-extract").CombinedOutput()
	if err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

// mcpLinksPage serves a page with two links, or a 404 when status says so.
func mcpLinksPage(t *testing.T, status int) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`<html><body><h1><a href="/start">Start here</a></h1><p><a href="/more">More</a></p></body></html>`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// Defends what an MCP caller receives now that TOON is the CLI's default: the
// server injects no --plain and adds no logic, so a tool result is the CLI's
// TOON, help[] included, and a failure carries the TOON error document after
// the exit status. A server that starts rewriting the output, or a CLI whose
// default drifts, changes these strings.
func TestRunReturnsTheCLIsTOON(t *testing.T) {
	bin := buildCLI(t)
	t.Setenv("FETCH_MAX_RETRIES", "0")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")

	ok := mcpLinksPage(t, http.StatusOK)
	r := Run(context.Background(), bin, "extract_links", json.RawMessage(`{"url":"`+ok+`"}`))
	if r.IsError {
		t.Fatalf("success came back as an error: %s", text(t, r.Content))
	}
	wantOK := strings.ReplaceAll(`help[1]: "Read the top link: llm-extract extract-relevant --path <links[0].href> --context '<what you need>'"
links[2]{href,score,section,text}:
  "{{U}}/start",100,Start here,Start here
  "{{U}}/more",40,Start here,More
total: 2
url: "{{U}}"
`, "{{U}}", ok)
	if got := r.Content[0].(*mcp.TextContent).Text; got != wantOK {
		t.Errorf("success text:\n got %q\nwant %q", got, wantOK)
	}

	missing := mcpLinksPage(t, http.StatusNotFound)
	r = Run(context.Background(), bin, "extract_links", json.RawMessage(`{"url":"`+missing+`"}`))
	if !r.IsError {
		t.Fatalf("a 404 came back as success: %s", text(t, r.Content))
	}
	wantFail := strings.ReplaceAll(`llm-extract extract-links failed: exit status 1
error: "HTTP error: 404 Not Found"
help[2]: "Check the URL is reachable, or raise --timeout, then run the command again",Run 'llm-extract extract-links --help' for usage
url: "{{U}}"`, "{{U}}", missing)
	if got := r.Content[0].(*mcp.TextContent).Text; got != wantFail {
		t.Errorf("failure text:\n got %q\nwant %q", got, wantFail)
	}
}
