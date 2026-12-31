// Package mcpserver exposes the llm-extract CLI as MCP tools. It maps tool
// arguments to CLI arguments and returns what the CLI printed; every
// behaviour lives in the CLI.
package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// BinaryEnv overrides where the llm-extract binary is looked up.
const BinaryEnv = "LLM_EXTRACT_BIN"

const instructions = "llm-extract MCP fetches web pages and reduces files or pages to what an agent needs. It is a fallback for environments that cannot run the llm-extract CLI directly; the CLI is the primary interface. A failed fetch or model call is returned as an error, never as an empty result."

// executable is os.Executable, replaceable so a test can point discovery at a temp dir.
var executable = os.Executable

// FindBinary locates llm-extract: $LLM_EXTRACT_BIN, then next to this
// executable, then on PATH.
func FindBinary() (string, error) {
	if p := os.Getenv(BinaryEnv); p != "" {
		if _, err := os.Stat(p); err != nil {
			return "", fmt.Errorf("%s=%s: %w", BinaryEnv, p, err)
		}
		return p, nil
	}
	name := "llm-extract"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if exe, err := executable(); err == nil {
		sibling := filepath.Join(filepath.Dir(exe), name)
		if _, err := os.Stat(sibling); err == nil {
			return sibling, nil
		}
	}
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	return "", errors.New("llm-extract binary not found: install it next to llm-extract-mcp, put it on PATH, or set " + BinaryEnv)
}

type tool struct {
	name, description string
	schema            map[string]any
	// build maps tool arguments to CLI arguments, or reports what is missing.
	build func(a args) ([]string, error)
}

type args map[string]any

func (a args) str(k string) string {
	s, _ := a[k].(string)
	return s
}

// num returns the integer value of k and whether it was supplied.
func (a args) num(k string) (int, bool) {
	f, ok := a[k].(float64)
	return int(f), ok
}

func prop(typ, desc string) map[string]any {
	return map[string]any{"type": typ, "description": desc}
}

func schema(required []string, props map[string]any) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func (a args) flagInt(out []string, k, flag string) []string {
	if n, ok := a.num(k); ok {
		out = append(out, flag, strconv.Itoa(n))
	}
	return out
}

// flagBool appends flag only when k is true; a false or absent boolean adds
// nothing, so the CLI's default stands.
func (a args) flagBool(out []string, k, flag string) []string {
	if b, _ := a[k].(bool); b {
		out = append(out, flag)
	}
	return out
}

func (a args) flagStr(out []string, k, flag string) []string {
	if s := a.str(k); s != "" {
		out = append(out, flag, s)
	}
	return out
}

func need(a args, keys ...string) error {
	var missing []string
	for _, k := range keys {
		if strings.TrimSpace(a.str(k)) == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required argument(s): %s", strings.Join(missing, ", "))
	}
	return nil
}

var tools = []tool{
	{
		name:        "fetch",
		description: "Fetch a URL and return a TOON envelope: url, status, content_type, bytes (the whole body size), tier (which tier served the page: direct, proxy or flaresolverr), truncated, and body (the first 4096 bytes, cut on a character boundary). Use head to set the cut or full for the whole body; output saves the whole body (including a non-text body, which the envelope leaves empty) to a file path and leaves body out; fields selects envelope fields. With format=markdown the body is the main content of an HTML page as Markdown, made without a model: bytes and truncated then describe the Markdown, source_bytes the fetched HTML, and title and byline come from the page; a page that is not HTML or has no main content is an error, never an empty body. format=article is markdown plus the page's schema.org JSON-LD: title and byline prefer its headline and authors, free is isAccessibleForFree, published is datePublished, metadata_body_bytes is the size of its articleBody, and source says which text the body holds (visible by default; metadata_body uses the JSON-LD text). A challenge page or failed fetch is an error, not an empty result; a body over the size cap is an error whose help[] step can be followed with max_bytes. Routing: by default a fallback ladder (direct HTTP, then a rotating proxy on IP-level blocks, then FlareSolverr on Cloudflare/JS challenge pages) driven by the via, proxy and flaresolverr arguments and the FETCH_PROXY_URL / FETCH_FLARESOLVERR_URL variables; no_fallback forces a direct-only fetch. Proxy credentials in a proxy URL are never printed; for the FlareSolverr render they are sent to FlareSolverr as separate username and password fields.",
		schema: schema([]string{"url"}, map[string]any{
			"url":                   prop("string", "URL to fetch"),
			"timeout":               prop("integer", "Per-attempt timeout in seconds"),
			"retries":               prop("integer", "Retries on connection errors and 5xx"),
			"user_agent":            prop("string", "Override the request User-Agent"),
			"head":                  prop("integer", "Return the first N bytes of the body instead of 4096; 1 or more, and not together with full"),
			"full":                  prop("boolean", "Return the whole body; not together with head or output"),
			"output":                prop("string", "Save the whole body to this file path (absolute, or relative to the server's working directory); the envelope then leaves body out; not together with head or full"),
			"fields":                prop("string", "Comma-separated envelope fields to return, e.g. bytes,truncated,output"),
			"format":                prop("string", "raw (the body as received, the default), markdown (the main content of an HTML page as Markdown) or article (markdown plus the page's article metadata)"),
			"metadata_body":         prop("boolean", "With format=article, use the page's JSON-LD article text as the body instead of the visible text"),
			"max_bytes":             prop("integer", "Maximum response body size in bytes; a larger body is an error (default 16 MiB)"),
			"via":                   prop("string", "Routing: auto=full fallback ladder (default), or force a single tier (direct/proxy/flaresolverr)"),
			"no_fallback":           prop("boolean", "Direct fetch only (alias for via=direct)"),
			"proxy":                 prop("string", "Rotating proxy URL (overrides FETCH_PROXY_URL); credentials are never printed"),
			"flaresolverr":          prop("string", "FlareSolverr endpoint (overrides FETCH_FLARESOLVERR_URL)"),
			"flaresolverr_proxy":    prop("string", "Proxy for the FlareSolverr render only; credentials in the URL are forwarded to FlareSolverr (overrides FETCH_FLARESOLVERR_PROXY_URL)"),
			"flaresolverr_no_proxy": prop("boolean", "Keep the FlareSolverr render direct even when a proxy is configured (FlareSolverr otherwise egresses through the proxy, which defeats IP blocks on sites like Reddit but uses more proxy bandwidth)"),
		}),
		build: func(a args) ([]string, error) {
			if err := need(a, "url"); err != nil {
				return nil, err
			}
			out := []string{"fetch"}
			out = a.flagInt(out, "timeout", "--timeout")
			out = a.flagInt(out, "retries", "--retries")
			out = a.flagStr(out, "user_agent", "--user-agent")
			// max_bytes is the step a body over the cap names; the CLI
			// rejects a value below 1.
			out = a.flagInt(out, "max_bytes", "--max-bytes")
			// format, head, full, output and fields pass through unchanged;
			// the CLI rejects a bad format, a bad cut, a bad field or a bad
			// combination, so the server holds no logic of its own.
			out = a.flagStr(out, "format", "--format")
			out = a.flagInt(out, "head", "--head")
			out = a.flagBool(out, "full", "--full")
			out = a.flagBool(out, "metadata_body", "--metadata-body")
			out = a.flagStr(out, "output", "--output")
			out = a.flagStr(out, "fields", "--fields")
			// Routing passthrough: the CLI validates via and the forced-tier
			// URLs itself, so the server holds no logic of its own.
			out = a.flagStr(out, "via", "--via")
			out = a.flagStr(out, "proxy", "--proxy")
			out = a.flagStr(out, "flaresolverr", "--flaresolverr")
			out = a.flagStr(out, "flaresolverr_proxy", "--flaresolverr-proxy")
			out = a.flagBool(out, "no_fallback", "--no-fallback")
			out = a.flagBool(out, "flaresolverr_no_proxy", "--flaresolverr-no-proxy")
			// The url is a positional, so it goes last and after "--": a url
			// such as --output=... would otherwise be parsed as a flag.
			return append(out, "--", a.str("url")), nil
		},
	},
	{
		name:        "extract_links",
		description: "Extract links from a URL; with context, rank them by relevance using a model. A truncated result's help[] step to raise --max-links can be followed with max_links.",
		schema: schema([]string{"url"}, map[string]any{
			"url":       prop("string", "URL to extract links from"),
			"context":   prop("string", "What the links are wanted for (enables model ranking)"),
			"timeout":   prop("integer", "HTTP timeout in seconds"),
			"max_links": prop("integer", "Maximum links sent for ranking with context (default 100), within the 25,000-byte prompt cap"),
			"via":       prop("string", "Routing: auto=full fallback ladder (default), or force a single tier (direct/proxy/flaresolverr)"),
		}),
		build: func(a args) ([]string, error) {
			if err := need(a, "url"); err != nil {
				return nil, err
			}
			out := []string{"extract-links", "--url", a.str("url")}
			// A blank context passes through too, unlike flagStr: the CLI
			// refuses it, and dropping it would rank without a model.
			if c, ok := a["context"].(string); ok {
				out = append(out, "--context", c)
			}
			out = a.flagInt(out, "max_links", "--max-links")
			out = a.flagStr(out, "via", "--via")
			return a.flagInt(out, "timeout", "--timeout"), nil
		},
	},
	{
		name:        "extract_relevant",
		description: "Reduce a file or directory to the content relevant to a context, using a model. With schema, the tool asks the model for JSON that follows that JSON Schema; a file path is required then, not a directory. A result that read only part of its input says it is truncated, and its help[] step to raise --max-chunks can be followed with max_chunks.",
		schema: schema([]string{"path", "context"}, map[string]any{
			"path":        prop("string", "File, directory or URL to process"),
			"context":     prop("string", "What content to extract"),
			"schema":      prop("string", "JSON Schema the answer must follow: inline JSON (starts with {) or a file path; not with a directory path"),
			"concurrency": prop("integer", "Concurrent API calls for directory processing"),
			"timeout":     prop("integer", "API call timeout in seconds"),
			"max_chunks":  prop("integer", "Maximum chunks sent to the model per input file, page or URL (default 8); raise it to read past a truncated result"),
			"via":         prop("string", "URL routing: auto=full fallback ladder (default), or force a single tier (direct/proxy/flaresolverr)"),
		}),
		build: func(a args) ([]string, error) {
			if err := need(a, "path", "context"); err != nil {
				return nil, err
			}
			out := []string{"extract-relevant", "--path", a.str("path"), "--context", a.str("context")}
			// schema passes through unchanged; the CLI decides inline JSON
			// vs file path and rejects a bad schema or a directory path, so
			// the server holds no logic of its own.
			out = a.flagStr(out, "schema", "--schema")
			out = a.flagInt(out, "concurrency", "--concurrency")
			// max_chunks passes through unchanged; the CLI rejects a bad value.
			out = a.flagInt(out, "max_chunks", "--max-chunks")
			out = a.flagStr(out, "via", "--via")
			return a.flagInt(out, "timeout", "--timeout"), nil
		},
	},
}

// ToolNames lists the registered tools.
func ToolNames() []string {
	names := make([]string, len(tools))
	for i, t := range tools {
		names[i] = t.name
	}
	return names
}

func errResult(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: msg}}}
}

// Run executes the CLI at bin for the named tool. A non-zero exit is an error
// result carrying stderr, so a failure is never returned as content.
func Run(ctx context.Context, bin, name string, raw json.RawMessage) *mcp.CallToolResult {
	var t *tool
	for i := range tools {
		if tools[i].name == name {
			t = &tools[i]
		}
	}
	if t == nil {
		return errResult("unknown tool: " + name)
	}
	var a args
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return errResult("Error parsing arguments: " + err.Error())
		}
	}
	cliArgs, err := t.build(a)
	if err != nil {
		return errResult("Error: " + err.Error())
	}
	cmd := exec.CommandContext(ctx, bin, cliArgs...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		if out := strings.TrimSpace(stdout.String()); out != "" {
			msg = msg + "\n" + out
		}
		return errResult(fmt.Sprintf("llm-extract %s failed: %s", cliArgs[0], msg))
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: stdout.String()}}}
}

// New builds the server with every tool registered against the CLI at bin.
func New(bin, version string) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "llm-extract-mcp", Version: version},
		&mcp.ServerOptions{Instructions: instructions})
	for _, t := range tools {
		name := t.name
		s.AddTool(&mcp.Tool{Name: name, Description: t.description, InputSchema: t.schema},
			func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return Run(ctx, bin, name, req.Params.Arguments), nil
			})
	}
	return s
}
