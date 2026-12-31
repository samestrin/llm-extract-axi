# llm-extract-axi

llm-extract-axi is a single Go binary that gives an AI agent, or you, commands to fetch a web page and pull only what is needed from a large file or page, with [AXI](https://axi.md)-compliant output built for agents to parse.

[![test](https://github.com/samestrin/llm-extract-axi/actions/workflows/test.yml/badge.svg)](https://github.com/samestrin/llm-extract-axi/actions/workflows/test.yml)
[![release](https://img.shields.io/github/v/release/samestrin/llm-extract-axi)](https://github.com/samestrin/llm-extract-axi/releases)
[![license](https://img.shields.io/github/license/samestrin/llm-extract-axi)](LICENSE)

## Demo

<img src="docs/demo/llm-extract.gif" alt="llm-extract demo session" width="800">

A real session, recorded from [`docs/demo/llm-extract.tape`](docs/demo/llm-extract.tape) with VHS and committed as a GIF in this repository. It shows `llm-extract --version`, `extract-links --axi` and `extract-links --fields href,score --plain` against the fixture served on `127.0.0.1`. [`docs/demo/README.md`](docs/demo/README.md) gives the render command.

## Why

- Large pages and files do not fit an agent's context. `llm-extract` fetches the content and returns only the part that matters: the ranked links, or the passages relevant to a given context.
- It is the one tool in its family that may reach the network or spend money on a model, and it says which command does which before any call is made.
- A failed fetch or a failed model call is an error, never an empty result. A partial result says it is partial.
- `llm-extract` is the product. `llm-extract-mcp` is an MCP server that shells out to it, a fallback for environments that cannot run a CLI.

## Install

### Release binary

On Linux and macOS, one line, no sudo, no clone, no Go toolchain:

```bash
curl -fsSL https://raw.githubusercontent.com/samestrin/llm-extract-axi/main/install.sh | bash
```

This installs `llm-extract` and `llm-extract-mcp` into `$HOME/.local/bin` (set `INSTALL_DIR` to install elsewhere). The release assets are `llm-extract-<os>-<arch>` and `llm-extract-mcp-<os>-<arch>` for `darwin`/`linux` on `amd64`/`arm64`, plus `llm-extract-windows-amd64.exe` and `llm-extract-mcp-windows-amd64.exe` for Windows. The script downloads the release's `SHA256SUMS.txt` and verifies both binaries against it before either is installed; on an unsupported platform, a failed or stalled download, or a checksum mismatch it installs nothing and leaves an existing install untouched. Windows is not covered by the one-liner; install the `.exe` asset by hand as described below.

Pin a version instead of installing the latest release:

```bash
curl -fsSL https://raw.githubusercontent.com/samestrin/llm-extract-axi/main/install.sh | LLM_EXTRACT_VERSION=v2.2.0 bash
```

If `~/.local/bin` is not on your `PATH`, the installer says so and prints the `export` line to add.

To install by hand instead, download `llm-extract-<os>-<arch>` (or `llm-extract-windows-amd64.exe` on Windows) and `SHA256SUMS.txt` from the [latest release](https://github.com/samestrin/llm-extract-axi/releases/latest), verify with `sha256sum -c SHA256SUMS.txt --ignore-missing` (on macOS, `shasum -a 256 -c SHA256SUMS.txt --ignore-missing`), and copy the binary onto your `PATH`.

### go install

Requires Go 1.24 or later:

```bash
go install github.com/samestrin/llm-extract-axi/v2/cmd/llm-extract@latest
go install github.com/samestrin/llm-extract-axi/v2/cmd/llm-extract-mcp@latest
```

The binaries land in `$(go env GOPATH)/bin`. The module path ends in `/v2`; the old path without it stops at v1.1.0. The installed binary reports the installed release with `llm-extract --version` (for example `2.2.0`), read from the module version `go install` recorded.

### From source

```bash
git clone https://github.com/samestrin/llm-extract-axi.git
cd llm-extract-axi
make build                    # binaries land in ./build/
./build/llm-extract --version
```

### Agent setup (Claude Code, Codex, OpenCode)

Run `llm-extract setup` in a project (or with `--dir`) to register the tool with all three coding agents:

- **Claude Code**: a SessionStart hook in `.claude/settings.json` and an Agent Skill in `.claude/skills/llm-extract/SKILL.md`.
- **Codex**: a SessionStart hook in `.codex/hooks.json` (Codex hooks are enabled by default; no config edit is written).
- **OpenCode**: a plugin in `.opencode/plugins/llm-extract.js` that adds the home view to each session.

`--target` picks the agents (repeat it or give a comma list, for example `--target claude,codex`); the default is all three. Other settings are kept, a second run changes nothing, and running setup again after the binary moves points the hooks at the new path. `--dry-run` shows what would be written. It writes nothing outside the project directory, and refuses (exit 2) a `--dir` that is your home directory, where the hooks would run in every session, or that does not exist, and a `.claude`, `.codex` or `.opencode` (or a settings file) that is a symlink leading outside the project. A settings file keeps its keys in order, its numbers exactly and its indent. `SKILL.md` and the OpenCode plugin belong to setup: a hand edit to either is overwritten on the next run. The result is a TOON document listing `written[]` and `unchanged[]` (`--json` for JSON, `--plain` for one line per file).

Hook commands are quoted for POSIX sh (macOS and Linux), including paths with spaces or backslashes. Windows shells are not covered: cmd.exe and PowerShell do not read POSIX quoting, so an absolute-path hook may not run there. Keep `llm-extract` on `PATH` on Windows so the hook runs it by bare name.

The same skill is also published for the `skills` CLI:

```bash
npx skills add samestrin/llm-extract-axi --skill llm-extract
npx skills add samestrin/llm-extract-axi --skill llm-extract --agent claude-code -y   # no prompts
```

The skill only runs `llm-extract` by name, so install the binary first (above) and keep it on `PATH`.

### Upgrade

Re-run the install one-liner; it replaces the binaries only after the new download verifies. With Go, re-run the two `go install .../v2/cmd/...@latest` lines above; the old path without `/v2` stops at v1.1.0.

### Uninstall

Delete `llm-extract` and `llm-extract-mcp` from `$HOME/.local/bin` (or your `INSTALL_DIR`). To remove the agent integrations, delete the hook entries `setup` added to `.claude/settings.json` and `.codex/hooks.json`, the `.claude/skills/llm-extract/` directory and the `.opencode/plugins/llm-extract.js` file in the project.

## Quick start

```bash
curl -fsSL https://raw.githubusercontent.com/samestrin/llm-extract-axi/main/install.sh | bash
llm-extract fetch https://example.com
```

Real output (the `body` string trimmed here; every field is shown):

```
body: "<!doctype html><html lang=en><head><meta charset=utf-8>...<title>Example Domain</title>..."
bytes: 577
content_type: text/html; charset=utf-8
final_url: "https://example.com"
format: raw
status: 200
tier: direct
truncated: false
url: "https://example.com"
```

`body` holds the first 4096 bytes of the page, cut on a character boundary; `bytes` is the whole page's size and `truncated` says whether `body` holds less. On a large page, `help[]` names `--full` (the whole body) and `--output <file>` (save the raw bytes to a file).

To read a page's main content rather than its markup, ask for Markdown:

```bash
llm-extract fetch https://go.dev/doc/ --format markdown --plain
```

That is still one HTTP fetch with no model call: the body is the page's main content as Markdown, `bytes` and the cut describe the Markdown, `source_bytes` is the size of the fetched HTML, and `title`/`byline` come from the page. A page that is not HTML, or has no main content (for example one that builds it with JavaScript), exits 1 with that reason; it is never an empty body.

`--format article` adds what the page's schema.org JSON-LD says about the article: `title` and `byline` from its headline and authors, `free` (`isAccessibleForFree`), `published` (`datePublished`) and `metadata_body_bytes` (the size of its `articleBody`). The body stays the visible text (`source: visible`); `--metadata-body` uses the JSON-LD text instead (`source: metadata`). It reads only what the page served to this fetch, and it is not a way past paywalls.

Then ask for only what you need instead of the whole page:

```bash
llm-extract extract-links --url https://go.dev/doc/
llm-extract extract-relevant --path https://go.dev/doc/install --context "installation steps"
```

Ask for JSON that follows a schema instead of prose:

```bash
llm-extract extract-relevant --path ./product.md --context "price and release date" \
  --schema '{"type":"object","properties":{"price":{"type":"number"},"released":{"type":"string"}},"required":["price"]}'
```

`--schema` also takes the path of a file holding the schema (`--schema ./product.schema.json`). The validated answer is `data` in TOON and `--json`; `--plain` prints that JSON. See [Structured extraction](#structured-extraction) below.

## Usage

| Command | What it does |
| --- | --- |
| `llm-extract fetch <url>` | Download a URL; print a TOON envelope with the first 4096 bytes of the body, or with `--format markdown` the main content of an HTML page as Markdown (`--format article` adds the page's article metadata). Direct HTTP by default, with the llm-tools fallback ladder (`--via auto`, a rotating proxy, FlareSolverr) when a tier is configured |
| `llm-extract extract-links --url <url>` | Extract a page's links, ranked, each with text, score and section; the URL read routes through the fetch ladder and takes `--via` (`--no-fallback` for direct only), and the result's `tier` field says which tier served the page |
| `llm-extract extract-relevant --path <path> --context <text>` | Pull the parts of files, a directory or a URL relevant to the context, using a model; `--schema` returns validated JSON instead; a URL `--path` routes through the fetch ladder and takes `--via`, and the result's `tier` field says which tier served it |
| `llm-extract setup` | Register llm-extract with Claude Code, Codex and OpenCode in a project; `--target` picks the agents |

Running `llm-extract` with no arguments prints the reach table below, the path of the binary, a one-line description and the configuration a run would use (whether an API key is set, the model, the base URL, the fetch size cap). It makes no network or model call.

```bash
llm-extract fetch https://example.com --output page.html   # keep a large page out of context
llm-extract fetch https://example.com --full               # the whole body in the envelope
llm-extract fetch https://example.com --json               # the same envelope as JSON
llm-extract extract-links --url https://go.dev/doc/ --json
llm-extract extract-links --url https://go.dev/doc/ --context "modules"   # LLM ranks links by relevance
llm-extract extract-relevant --path ./src --context "API endpoint definitions"
llm-extract extract-relevant --path ./docs --context "configuration options" --concurrency 4 -o out.md
llm-extract extract-relevant --path ./big.md --context "error handling" --max-chunks 16   # read more of a large input
```

Every command takes `--help`. Output is TOON (the AXI token-dense format) by default on the home view, `fetch`, `extract-links`, `extract-relevant` and `setup`, with a `help[]` list of next steps (`fetch` carries one when its body is cut or not text, and a failed fetch carries one too). The global `--plain` flag prints human-readable text instead (`--axi=false` is the same); `--axi` is still accepted and selects the default. `--plain` with `--json` is a usage error (exit 2). A successful `fetch` prints a TOON envelope around the body's first 4096 bytes (`--head N` sets the cut, `--full` the whole body, `--plain` body bytes alone, `--output <file>` saves the whole body to a file and under `--plain` prints `Saved <n> bytes [HTTP <status> via <tier>, <format>] -> <file>` instead of the body). With `--format markdown` the body is the page's main content as Markdown, so `bytes`, `truncated`, `--head`, `--output` and `--plain` all describe the Markdown, and `source_bytes`, `title` and `byline` describe the fetched page. `completion` stays prose.

### Structured extraction

Add `--schema` to `extract-relevant` to get one JSON value that validates against a JSON Schema instead of prose:

```bash
# Inline schema
llm-extract extract-relevant --path ./product.md --context "price and release date" \
  --schema '{"type":"object","properties":{"price":{"type":"number"},"released":{"type":"string"}},"required":["price"]}'

# Or a schema file
llm-extract extract-relevant --path ./product.md --context "price and release date" --schema ./product.schema.json
```

The value is the schema itself when, trimmed, it starts with `{`, and the path of a file holding one otherwise. The schema is checked before any model call: a value that is not JSON, a root that is not an object, a `$ref` that is not local (`#...`), a schema the validator cannot use (draft 2020-12 only), or `--schema` with a directory `--path` is a usage error (exit 2). The schema is sent in every prompt and with `response_format: json_schema` until the endpoint answers 400 to a request carrying that field. That refused request is resent once without `response_format`; after the first 400, every later request in the run — the validation retry and later chunks included — omits it and uses the fallback prompt. The refused request is not counted in `model_calls` or `bytes_sent`.

The validated answer is `data` in TOON and `--json` (`d` in `--min`), and `--plain` prints that JSON. An answer that does not validate is asked for once more with the validation errors in the prompt; one still invalid after that retry fails the run (exit 1) with the errors in `error` and the answer as validated, with one surrounding code fence removed if it had one, in `invalid_output` (`io` in `--min`), never as `data`. For a chunked input the chunks' answers are merged in code, per top-level property — arrays joined in chunk order, any other value the first non-null — and a later value that differs is listed in `conflicts` (`cf` in `--min`); for a top-level property whose own schema sets `uniqueItems`, an item equal to one an earlier chunk gave is dropped and `message` names the property and its dropped count, and a property without `uniqueItems` keeps every item, an overlap duplicate included; the merged answer is validated again, and one that no longer validates fails the run with it in `invalid_output`. Validation is draft 2020-12 with `github.com/google/jsonschema-go`.

## Configuration

The model client is configured entirely through environment variables:

| Name | Default | Meaning |
| --- | --- | --- |
| `OPENAI_API_KEY` / `ANTHROPIC_API_KEY` | unset | API key, required for `extract-relevant` and `extract-links --context`; `OPENAI_API_KEY` wins when both are set |
| `OPENAI_BASE_URL` | `https://api.openai.com/v1` | OpenAI-compatible model endpoint; required when the key is `ANTHROPIC_API_KEY` |
| `OPENAI_MODEL` | `gpt-4o-mini` | Model selection |
| `FETCH_MAX_BYTES` | `16777216` (16 MiB) | Maximum response body size; a larger body is an error |
| `FETCH_TIMEOUT` | `30` | Per-attempt timeout in seconds for `fetch` |
| `FETCH_MAX_RETRIES` | `2` | Retries on connection errors and 5xx for `fetch` |
| `FETCH_USER_AGENT` | unset | Override the request User-Agent for `fetch` |
| `FETCH_PROXY_URL` | unset | Rotating proxy gateway for `fetch` and for the URL reads of `extract-links` and `extract-relevant` (IP-level blocks); e.g. `http://user:pass@host:port` |
| `FETCH_FLARESOLVERR_URL` | unset | FlareSolverr endpoint for `fetch` and for the URL reads of `extract-links` and `extract-relevant` (Cloudflare/JS challenge pages); e.g. `http://localhost:8191` |
| `FETCH_FLARESOLVERR_PROXY_URL` | unset | Proxy for the FlareSolverr render only |
| `FETCH_FLARESOLVERR_NO_PROXY` | unset | Keep the FlareSolverr render direct (1/true/yes/on) |

The client speaks the OpenAI-compatible chat completions API. An `ANTHROPIC_API_KEY` is never sent to the OpenAI default: with that key and no `OPENAI_BASE_URL`, `extract-relevant` stops before any model call with a usage error (exit 2) that names `OPENAI_BASE_URL`, and `extract-links --context` makes no model call and reports the same error beside its unranked links, also exit 2. A missing API key is the same class of error, exit 2, because retrying unchanged cannot help: always in `extract-relevant`, and in `extract-links --context` when the page has links to rank (a page with none needs no model and exits 0). Set `OPENAI_BASE_URL` to the OpenAI-compatible endpoint the key belongs to. The home view reports the same problem as `api_config_error`.

Every model call retries 429, 500, 502, 503 and 504 responses and transport errors — a timed-out attempt excepted: it is never retried, because the timeout is deterministic for a given prompt and re-sending repeats the whole prefill for no benefit — up to 3 retries, 4 requests in all. A 429 or 503 that carries a `Retry-After` header (delta-seconds or an HTTP-date) is waited for as the endpoint says, with one ceiling: a wait over the 30s cap, or one that cannot fit in the time left on the call's `--timeout` with room for the retry, stops the retries at once and fails naming the status and the value. A missing, malformed or already-past `Retry-After` falls back to the fixed 2s/4s/8s schedule. The per-call `--timeout` (`extract-relevant` default 60s, the `extract-links --context` ranking default 30s) bounds the whole retry loop, waits included, so an endpoint-requested wait counts against the call instead of silently extending it. A run that fails after every retry says what happened: the error names the number of requests sent, and when the last attempt carried a status, the status and the last `Retry-After` the endpoint gave, when it gave one — `max retries exceeded after 4 attempts (status 429, last Retry-After "1"): API error (429): ...`; when the last failure was a transport error the error carries no status part and wraps it — `max retries exceeded after 4 attempts: request failed: connection refused` — but still names the last `Retry-After` an earlier attempt gave — `max retries exceeded after 4 attempts (last Retry-After "2"): request failed: ...`. When a request was retried, both commands report `retries` — the run-wide count of requests sent beyond the first — in TOON and `--json` (`rt` under `--min`), `extract-relevant --plain` appending `, retries: <n>` to its cost line and `extract-links --plain` carrying `Retries: <n>` beside its model line; a run that retried nothing carries no `retries` field, never a zero.

On `fetch`, the flags `--max-bytes`, `--timeout`, `--retries`, `--user-agent`, `--proxy`, `--flaresolverr`, `--flaresolverr-proxy` and `--flaresolverr-no-proxy` override the matching variable. Routing is picked with `--via auto|direct|proxy|flaresolverr` (default `auto`; `--no-fallback` is an alias for `--via direct`): the direct HTTP GET is tried first, an IP-level block (403/429/5xx or a connection failure) is retried through the rotating proxy, and a Cloudflare/JS challenge page is rendered by FlareSolverr. With neither proxy nor FlareSolverr configured, a fetch is exactly the plain direct GET. `--via proxy` or `--via flaresolverr` with no URL is a usage error (exit 2) naming the missing variable or flag. The envelope's `tier` field says which tier served the page. Proxy credentials (`user:pass` in a proxy URL) are never printed: any `user:pass` in a URL in an output, error or log line is masked, and for the FlareSolverr render the credentials are sent to FlareSolverr as separate username and password fields, because a browser rejects a proxy URL that carries them.

## Output and exit codes

Output modes: TOON by default, `--plain` for human-readable text, `--json` for structured output, and `--min` for a token-optimized form. Every error is printed on stdout in the active format — a TOON `error`/`message`/`help[]` document by default, one JSON document under `--json`, an `Error: ...` line under `--plain` (an error carried inside a result, such as a failed `--context` ranking printed beside its links, is that result's `ERROR: ...` line) — and stderr stays empty; a failed `fetch` included. A successful run that finds nothing exits 0 with `total: 0` and a `message`; a failed run carries `error` and exits non-zero (a failed `extract-links --context` ranking keeps its links and `total` beside the `error`). A result built from an input the model read only in part carries a `truncated` note. A link ranking cut at the model's output limit says so too: a cut reply that still parses is used to rank the links, and the result carries the `truncated` note `the model's reply ended at the model's output limit; the ranking was cut`; one that does not parse fails naming the cut, keeping every found link, unranked, with its page-position score and the note `the failed ranking's reply ended at the model's output limit; every link keeps its page-position score`. Both notes are carried in TOON, `--json`, `--min` (`tr`) and `--plain`. When a model call answered, the structured output reports `model` and `bytes_sent`; `extract-relevant` also reports `model_calls`, the requests sent to the model, failed ones and retries included — a chunked run costs one per chunk sent, plus one merge call when a reduce pass runs. Both model commands report `prompt_tokens` and `completion_tokens` (`pt` and `ct` under `--min`) when every reply received reported both counts, and include them beside the plain cost or model line. These totals cover replies received, not requests that got no reply because of an HTTP error, timeout or transport error; both fields are omitted when no reply arrived or any reply lacked usage. With `extract-relevant -o FILE` the extraction goes to the file: `--plain` prints a short summary, while the default TOON and `--json` print one structured document without the passages.

| Exit code | Meaning |
| --- | --- |
| 0 | Success |
| 1 | The command ran and failed (a failed fetch or model call, a `--format markdown` or `article` page that is not HTML or has no main content, or a partial result) |
| 2 | The invocation itself is malformed (an unknown command or flag, a flag missing its argument, a missing `extract-relevant --path`, a rejected flag value such as `fetch --format text`, `fetch --head 0`, `--max-bytes 0`, `--timeout 0`, `--head` with `--full` or with `--output`, `--full` with `--output`, an `extract-relevant -o` path that cannot be written, an unusable `--schema` (not JSON, a non-object root, a non-local `$ref`, another draft) or `--schema` with a directory `--path`, a `setup --dir` that is missing or is home, `--fields` with `--plain` or an unknown `--fields` name, or a URL that is not http or https, the wrong number of arguments such as `fetch` with no URL, `completion` with no shell or an unknown one, `--plain` with `--json`), or the model-key configuration is unusable (no API key, or an `ANTHROPIC_API_KEY` with no `OPENAI_BASE_URL`) in `extract-relevant` or `extract-links --context`; [docs/output.md](docs/output.md#exit-codes) has the full list |

See [docs/output.md](docs/output.md) for the full behavior: partial results, how errors are printed on stdout in each format, and what `llm-extract-mcp` does with a failed run.

## Performance

Generated by [`benchmarks/perf.sh`](benchmarks/perf.sh) from [`benchmarks/results-performance.json`](benchmarks/results-performance.json). The script measures a release binary offline, with the pages served on `127.0.0.1`, and writes `results-performance.json` and `results-performance.md`; the table below is copied from that `.md` by hand, and a test fails when it disagrees with the JSON. The table is re-timed when a release changes what it times (start-up, or `extract-links` reading a page), so its Version line can name an older build than the latest release; it names the build that was measured.

- **Version:** llm-extract 2.2.0
- **Date:** 2026-12-03
- **Machine:** Intel(R) Xeon(R) W-2295 CPU @ 3.00GHz, 36 threads, 141.2 GiB RAM, Debian GNU/Linux 13 (trixie) (amd64), kernel 7.0.0-38-generic
- **Method:** 3 warmup and 20 timed runs per case, one after another; timing: wall-clock per process, from start to exit; pages served on 127.0.0.1

| Case | Command | Input | Runs | Median | Mean | Min | Max |
|---|---|---:|---:|---:|---:|---:|---:|
| Cold start | `llm-extract --version` | - | 20 | 2.5 ms | 2.6 ms | 2.4 ms | 3.1 ms |
| Typical command | `llm-extract extract-links --url http://127.0.0.1/docs/getting-started/ --axi` | 15.4 KB | 20 | 4.9 ms | 4.9 ms | 4.7 ms | 5.4 ms |
| Large input | `llm-extract extract-links --url http://127.0.0.1/docs/large/ --axi` | 5.0 MB | 20 | 522.3 ms | 528.6 ms | 479.5 ms | 601.9 ms |

The separate token benchmark answers what an agent reads instead: across the 8 readable fixtures with main content, `fetch --format markdown` prints 9642 raw HTML tokens vs 2555 Markdown tokens (3.8x). The table is [benchmarks/results-tokens.md](benchmarks/results-tokens.md), generated by `make bench-tokens` from [benchmarks/results-tokens.json](benchmarks/results-tokens.json); [benchmarks/README.md](benchmarks/README.md) says how both benchmarks are run and how tokens are counted.

## How it works

`extract-relevant` and `extract-links` are lifted from `llm-data` and behave as they did there. `fetch` is ported from `llm-tools`, including its fallback ladder (direct HTTP, rotating proxy, FlareSolverr).

This is the one tool in the family that may go to the network or spend money on a model, and it says which:

| Command | Network | Model |
| --- | --- | --- |
| `fetch` | Always — fetches the URL | Never |
| `extract-links` | Always — fetches the URL, through the fetch ladder when a proxy or FlareSolverr is configured | Only with `--context` (LLM link ranking) |
| `extract-relevant` | Only when `--path` is a URL — through the fetch ladder when a proxy or FlareSolverr is configured | Always — `--context` is required |
| `setup` | Never | Never |

See [VISION.md](VISION.md) for what the tool is for and what it is not.

## Limits

- `fetch` uses the fallback ladder only when a tier is configured (`--via`, `FETCH_PROXY_URL`, `FETCH_FLARESOLVERR_URL`): with neither set there is no proxy or browser tier, so a page behind a JavaScript or Cloudflare challenge fails with the reason instead of returning the challenge page.
- `extract-relevant --path <url>` and `extract-links --url` read through the same fetch ladder as `fetch`: when a tier is configured (`FETCH_PROXY_URL` or `FETCH_FLARESOLVERR_URL`), the configured proxy or FlareSolverr endpoint receives the page URL for these two commands too — including any token in its query string — and an IP-level block or a challenge page is retried or rendered there; with neither set the read is a plain direct GET.
- `extract-relevant --path <url>` and `extract-links --url` take `--via auto|direct|proxy|flaresolverr` (default `auto`; `--no-fallback` is an alias for `--via direct`), checked before any fetch or model call: an unknown mode is a usage error (exit 2), and a forced tier reads `FETCH_PROXY_URL` or `FETCH_FLARESOLVERR_URL` only — these two commands have no `--proxy` or `--flaresolverr` flags — so `--via proxy` or `--via flaresolverr` with no URL is a usage error (exit 2) naming the missing variable. On `extract-relevant`, `--via` or `--no-fallback` with a `--path` that is not a URL is a usage error (exit 2). The result's `tier` field names the tier that served the page (`direct`, `proxy` or `flaresolverr`) in TOON, `--json` and `--min`: a run that fetched the page and then failed in the model keeps it, a failed fetch has none, and a local `--path` omits it. `--plain` prints no tier.
- `extract-relevant --path <url>` sends only text to the model: an HTML page with no readable text (empty, whitespace-only, or only its own title line — a JavaScript-built page, most often), an empty or whitespace-only text body, or a non-text body (a PDF, an image) is an exit-1 error before any model call, naming the reason — the page title for a no-readable-text page, the content type for a non-text or empty body — with a `help[]` step that matches the reason: a no-readable-text page's step names a browser tool, while an empty or whitespace-only text body — the server returned no content — names checking the URL and `llm-extract fetch <url>`, because the server sent nothing and no browser would find more. The fetch succeeded, so the refusal result still carries the `tier` field; `extract-links --url` makes no such check.
- `--format` takes `raw` (the default, the body as received), `markdown` (the main content of an HTML page as Markdown, no model) or `article` (that Markdown plus the page's JSON-LD article metadata; `--metadata-body` swaps in the JSON-LD text); `text` is rejected (exit 2). `--format markdown` needs an HTML page with main content: a page that is not HTML, or one with no main content (such as a login wall or a page built by JavaScript), exits 1 with the reason instead of printing an empty body.
- A response body larger than the size cap (`FETCH_MAX_BYTES`, default 16 MiB) is an error, not a truncated page.
- The model reads a bounded input: `extract-relevant` reads each input in chunks that each fit one 30,000-byte prompt with its context header, and `--max-chunks` (default 8) bounds how many chunks of each input are sent — one model call per chunk, counted in `model_calls`. Content past the bound is not read; the result carries a `truncated` note and a `help[]` step naming a raised `--max-chunks`. `extract-links --context` sends the model only the first `--max-links` links (default 100) in a prompt cut at 25,000 bytes, also with a `truncated` note and a `help[]` step naming a raised `--max-links`. These are input limits on what the model reads, not output truncation; the model commands have no `--full`.
- A successful `fetch` prints a TOON envelope: `bytes` (the whole-body size), `truncated`, and the body's first 4096 bytes, cut on a character boundary. Under `--format markdown`, `body` is the page's main content as Markdown; `bytes` and `truncated` describe the Markdown, `source_bytes` is the fetched HTML's size, and `title` and `byline` come from the page. `--head N` sets the cut, `--full` prints the whole body, `--plain` prints body bytes alone (a cut puts a one-line size hint on stderr; with `--output` it prints the `Saved <n> bytes ...` line instead), `--json` prints the same capped document as JSON, `--fields` selects envelope fields, and `--output <file>` saves the whole body to a file. A body that is not UTF-8 text (an image, a PDF) is never printed: `body` is empty, `truncated` is true, and `help[]` points to `--output`. A text body that declares another charset (`iso-8859-1`, `shift_jis`) and is not valid UTF-8 is refused the same way, and `help[]` names the charset; for an HTML page in a known charset it adds `--format markdown`, which reads the page decoded. A failed `fetch` prints its error on stdout in the active format, so `fetch URL > file` can hold an error document after a failure — check the exit status.
- `help[]` next steps appear by default (TOON) on the home view, on `fetch` when the body is cut or not text and on a failed fetch, on `setup`, and on `extract-links` and `extract-relevant` results and errors; `--json` output carries no `help[]` and `--plain` is prose.
- An `extract-relevant` directory run skips dotfiles and dot directories (`.env`, `.npmrc`, `.aws/`), `*.env` files, and files named like credentials — `credentials*`, `secret*`, `*token*`, `*.key`, `*.pem`, and service-account files (`*service-account*`, `*service_account*`, `*serviceaccount*`), case ignored — so secrets are not sent to a model; name one as `--path` to read it. `--path` has no default. It reads only regular files whose real path is inside `--path`: a symlink out of it, a FIFO or a device is skipped. A hard link inside `--path` to a file outside it is read: it is the same file under a second name, and no path check can detect it. A FIFO or device named as `--path` is an error, and so is one named by `-o`. The rules go by file name: every other file's contents are sent as they are (a token pasted into `notes.txt` is sent), and `.gitignore` is not read. The result counts every skipped file by reason in `skipped`.
- `extract-relevant` does not send an empty or a binary local file to the model, and never reports either as "no relevant content found": a zero-byte or whitespace-only file named by `--path` is an exit-1 error naming it as empty, and a file with a NUL byte in its first 8 KiB is an exit-1 error naming it as binary — invalid UTF-8 alone is not binary, because local files have no charset step. In a directory run both are skipped before any model call and counted in `skipped` (`empty`, `binary`); a directory whose only files were empty or binary says so in its `help[]` step — every file was empty, every file was binary, or both — instead of suggesting a broader context; any other skip reason keeps the generic step.
- `extract-relevant --schema` asks for JSON instead of passages. The schema is inline when the value starts with `{`, else a file path. It is checked before any model call, and a value that is not JSON, a root that is not an object, a `$ref` that is not local, another `$schema` draft, or `--schema` with a directory `--path` is a usage error (exit 2); a schema too large to share one prompt with content is refused too. An answer still invalid after one retry fails the run (exit 1) with `invalid_output`, never data. For a chunked input the answers merge in code, differing values are reported in `conflicts` rather than chosen silently, and an item an earlier chunk already gave is dropped only for a top-level property whose schema sets `uniqueItems` (each property and its dropped count named in `message`), kept for every other property.
- `setup` registers Claude Code, Codex and OpenCode; there is no session-end hook, because the tool keeps no session state.
- The AXI exceptions behind these limits, with their reasons, are recorded in [docs/axi-audit.md](docs/axi-audit.md).

## Documentation

- [docs/output.md](docs/output.md) — output modes, failure and partial-result behavior, exit codes
- [docs/axi-audit.md](docs/axi-audit.md) — principle-by-principle AXI conformance
- [benchmarks/README.md](benchmarks/README.md) — the token and performance benchmarks and how to rerun them
- [docs/demo/README.md](docs/demo/README.md) — the demo tape, how to render the GIF, and how the replay check works
- [VISION.md](VISION.md) — what the tool is for and what it is not
- [AGENTS.md](AGENTS.md) — house rules for changing this repository

## Development

```bash
make build       # build every binary into ./build/
make test        # build, then go test ./...
make test-race   # build, then the race detector — CI runs this
make lint        # go vet, gofmt -s and golangci-lint
make cover-gate  # build, measure coverage, fail below 80%
make hooks       # opt in to the pre-commit hook
```

Development requires Node 24.11.1, the version pinned by `actions/setup-node` in `.github/workflows/test.yml`.

The test targets build first because the end-to-end tests run the real binary. CI fails below 80% coverage.

## Support

Support is best effort. Report bugs and request features as [GitHub issues](https://github.com/samestrin/llm-extract-axi/issues); there is no SLA and no guaranteed response time, and the project is maintained in spare time. Pull requests are welcome.

## Changelog

See [CHANGELOG.md](CHANGELOG.md).

## License

MIT — see [LICENSE](LICENSE).
