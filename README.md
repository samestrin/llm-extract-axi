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
| `llm-extract fetch <url>` | Download a URL; print a TOON envelope with the first 4096 bytes of the body, or with `--format markdown` the main content of an HTML page as Markdown. Direct HTTP by default, with the llm-tools fallback ladder (`--via auto`, a rotating proxy, FlareSolverr) when a tier is configured |
| `llm-extract extract-links --url <url>` | Extract a page's links, ranked, each with text, score and section |
| `llm-extract extract-relevant --path <path> --context <text>` | Pull the parts of files, a directory or a URL relevant to the context, using a model; `--schema` returns validated JSON instead |
| `llm-extract prompt --prompt <text>` | Run one prompt through the model API with deterministic answer checks, retries and a cache; `--files`/`--glob` run a template once per file |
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
llm-extract prompt --prompt "Summarize the AXI principles in one line" --must-contain "AXI"
llm-extract prompt --template review.md --var file=@src/main.go --strip --retries 2
llm-extract prompt --template lint.md --files "src/*.go" --output-dir out --parallel 4
```

Every command takes `--help`. Output is TOON (the AXI token-dense format) by default on the home view, `fetch`, `extract-links`, `extract-relevant`, `prompt` and `setup`, with a `help[]` list of next steps (`fetch` carries one when its body is cut or not text, and a failed fetch carries one too). The global `--plain` flag prints human-readable text instead (`--axi=false` is the same); `--axi` is still accepted and selects the default. `--plain` with `--json` is a usage error (exit 2). A successful `fetch` prints a TOON envelope around the body's first 4096 bytes (`--head N` sets the cut, `--full` the whole body, `--plain` body bytes alone, `--output <file>` saves the whole body to a file and under `--plain` prints `Saved <n> bytes [HTTP <status> via <tier>, <format>] -> <file>` instead of the body). With `--format markdown` the body is the page's main content as Markdown, so `bytes`, `truncated`, `--head`, `--output` and `--plain` all describe the Markdown, and `source_bytes`, `title` and `byline` describe the fetched page. `completion` stays prose.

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

## Prompt and batch

`llm-extract prompt` runs a prompt through the same model API the other commands use, with the answer checked in code before it is accepted:

```bash
llm-extract prompt --prompt "Summarize the AXI principles in one line"
llm-extract prompt --file question.txt --instruction "answer in JSON" -o answer.md
llm-extract prompt --template review.md --var file=@src/main.go --strip --must-contain verdict --retries 2
llm-extract prompt --template lint.md --glob "docs/*.md" --output-dir out --output-pattern "{{name}}-out.md" --parallel 4 --skip-existing
```

One prompt comes from `--prompt` text, `--file` or `--template` (mutually exclusive). `[[var]]` placeholders in any of the three are filled from repeatable `--var key=value` or `key=@file` (the file's content is the value; `--strip` trims it); a placeholder nothing fills is a usage error before any model call, and a value is substituted verbatim, never rescanned, so a value's own `[[...]]` reaches the model as written. `--instruction` is the system prompt, `--output <file>` saves the answer, and `--timeout` bounds each attempt.

The answer is checked deterministically: `--min-length` (trimmed bytes), repeatable `--must-contain`, and the error-pattern check that refuses an answer whose first 500 bytes look like an error report (`ERROR:`, `FAILED:`, `Exception:`, a traceback, `panic:`, `fatal error:`); `--no-error-check` turns that one off. A failed check or model call is retried `--retries` times with `--retry-delay` seconds doubling between attempts. A check still failed after the last retry fails the run (exit 1) with the reason; it is never a silent pass.

`--cache` stores the answer under the user cache directory (`$XDG_CACHE_HOME/llm-extract/prompt` on Linux, never the repo), keyed by a hash of the model, system and user prompt. `--cache-ttl` (default 3600 s) bounds its age and `--refresh` bypasses it and overwrites the entry. A cached answer is checked again before it is returned, and a cache hit reports `cached: true` and `cache_age` with no `model_calls`.

Batch mode runs the template once per file: `--files` (repeatable, comma-separated, wildcards expanded) or `--glob`, with `--output-dir` (required) receiving each answer named by `--output-pattern` (`{{name}}`, `{{ext}}`, `{{filename}}`; default `{{filename}}`). Each file provides `CONTENT`, `FILENAME`, `FILEPATH`, `EXTENSION`, `DIRNAME`, `INDEX` and `TOTAL` beside the `--var` values, filled in one pass so a file's own `[[...]]` reaches the model as written. A wildcard `--files` entry or a `--glob` match that is a dotfile, an `*.env` file, or a credential-shaped name is skipped — a wildcard can match `.env` without anyone choosing it — and each skipped match is a `skipped` row naming the reason; a file named explicitly (no wildcard) is still read. `--parallel` bounds the concurrent files and `--skip-existing` skips files whose output already exists. The result is one list, per file: path, status (`success`, `skipped`, `failed`), output path and error. A failed file does not stop the others; the run exits 1 when any file failed.

## Configuration

The model client is configured entirely through environment variables:

| Name | Default | Meaning |
| --- | --- | --- |
| `OPENAI_API_KEY` / `ANTHROPIC_API_KEY` | unset | API key, required for `prompt`, `extract-relevant` and `extract-links --context`; `OPENAI_API_KEY` wins when both are set |
| `OPENAI_BASE_URL` | `https://api.openai.com/v1` | OpenAI-compatible model endpoint; required when the key is `ANTHROPIC_API_KEY` |
| `OPENAI_MODEL` | `gpt-4o-mini` | Model selection |
| `FETCH_MAX_BYTES` | `16777216` (16 MiB) | Maximum response body size; a larger body is an error |
| `FETCH_TIMEOUT` | `30` | Per-attempt timeout in seconds for `fetch` |
| `FETCH_MAX_RETRIES` | `2` | Retries on connection errors and 5xx for `fetch` |
| `FETCH_USER_AGENT` | unset | Override the request User-Agent for `fetch` |
| `FETCH_PROXY_URL` | unset | Rotating proxy gateway for `fetch` (IP-level blocks); e.g. `http://user:pass@host:port` |
| `FETCH_FLARESOLVERR_URL` | unset | FlareSolverr endpoint for `fetch` (Cloudflare/JS challenge pages); e.g. `http://localhost:8191` |
| `FETCH_FLARESOLVERR_PROXY_URL` | unset | Proxy for the FlareSolverr render only |
| `FETCH_FLARESOLVERR_NO_PROXY` | unset | Keep the FlareSolverr render direct (1/true/yes/on) |

The client speaks the OpenAI-compatible chat completions API. An `ANTHROPIC_API_KEY` is never sent to the OpenAI default: with that key and no `OPENAI_BASE_URL`, `extract-relevant` stops before any model call with a usage error (exit 2) that names `OPENAI_BASE_URL`, and `extract-links --context` makes no model call and reports the same error beside its unranked links, also exit 2; `prompt` stops the same way. A missing API key is the same class of error, exit 2, because retrying unchanged cannot help: always in `extract-relevant` and `prompt`, and in `extract-links --context` when the page has links to rank (a page with none needs no model and exits 0). Set `OPENAI_BASE_URL` to the OpenAI-compatible endpoint the key belongs to. The home view reports the same problem as `api_config_error`.

On `fetch`, the flags `--max-bytes`, `--timeout`, `--retries`, `--user-agent`, `--proxy`, `--flaresolverr`, `--flaresolverr-proxy` and `--flaresolverr-no-proxy` override the matching variable. Routing is picked with `--via auto|direct|proxy|flaresolverr` (default `auto`; `--no-fallback` is an alias for `--via direct`): the direct HTTP GET is tried first, an IP-level block (403/429/5xx or a connection failure) is retried through the rotating proxy, and a Cloudflare/JS challenge page is rendered by FlareSolverr. With neither proxy nor FlareSolverr configured, a fetch is exactly the plain direct GET. `--via proxy` or `--via flaresolverr` with no URL is a usage error (exit 2) naming the missing variable or flag. The envelope's `tier` field says which tier served the page. Proxy credentials (`user:pass` in a proxy URL) are never printed: any `user:pass` in a URL in an output, error or log line is masked, and for the FlareSolverr render the credentials are sent to FlareSolverr as separate username and password fields, because a browser rejects a proxy URL that carries them.

## Output and exit codes

Output modes: TOON by default, `--plain` for human-readable text, `--json` for structured output, and `--min` for a token-optimized form. Every error is printed on stdout in the active format — a TOON `error`/`message`/`help[]` document by default, one JSON document under `--json`, an `Error: ...` line under `--plain` (an error carried inside a result, such as a failed `--context` ranking printed beside its links, is that result's `ERROR: ...` line) — and stderr stays empty; a failed `fetch` included. A successful run that finds nothing exits 0 with `total: 0` and a `message`; a failed run carries `error` and exits non-zero (a failed `extract-links --context` ranking keeps its links and `total` beside the `error`). A result built from an input the model read only in part carries a `truncated` note. When a model call answered, the structured output reports `model` and `bytes_sent`; `extract-relevant` also reports `model_calls`, the requests sent to the model, failed ones and retries included — a chunked run costs one per chunk sent, plus one merge call when a reduce pass runs. With `extract-relevant -o FILE` the extraction goes to the file: `--plain` prints a short summary, while the default TOON and `--json` print one structured document without the passages.

| Exit code | Meaning |
| --- | --- |
| 0 | Success |
| 1 | The command ran and failed (a failed fetch or model call, a `prompt` answer check still failed after the last retry, a `--format markdown` page that is not HTML or has no main content, or a partial result) |
| 2 | The invocation itself is malformed (an unknown command or flag, a flag missing its argument, a missing `extract-relevant --path`, a `prompt` run with no prompt source or two of them, a `--var` without `=` or with an unreadable `@file`, an unfilled `[[var]]` placeholder in a prompt source, a batch without `--output-dir`, `--output` with `--files`/`--glob`, a `prompt --timeout`/`--parallel`/`--cache-ttl` below 1 or a negative `--retries`/`--retry-delay`/`--min-length`, a rejected flag value such as `fetch --format text`, `fetch --head 0`, `--max-bytes 0`, `--timeout 0`, `--head` with `--full` or with `--output`, `--full` with `--output`, an `extract-relevant -o` path that cannot be written, an unusable `--schema` (not JSON, a non-object root, a non-local `$ref`, another draft) or `--schema` with a directory `--path`, a `setup --dir` that is missing or is home, `--fields` with `--plain` or an unknown `--fields` name, or a URL that is not http or https, the wrong number of arguments such as `fetch` with no URL, `completion` with no shell or an unknown one, `--plain` with `--json`), or the model-key configuration is unusable (no API key, or an `ANTHROPIC_API_KEY` with no `OPENAI_BASE_URL`) in `prompt`, `extract-relevant` or `extract-links --context`; [docs/output.md](docs/output.md#exit-codes) has the full list |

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

`extract-relevant` and `extract-links` are lifted from `llm-data` and behave as they did there. `fetch` is ported from `llm-tools`, including its fallback ladder (direct HTTP, rotating proxy, FlareSolverr). `prompt` merges `llm-tools`' `prompt` and `foreach` into one command, speaking the model API directly instead of shelling out to a CLI.

This is the one tool in the family that may go to the network or spend money on a model, and it says which:

| Command | Network | Model |
| --- | --- | --- |
| `fetch` | Always — fetches the URL | Never |
| `extract-links` | Always — fetches the URL | Only with `--context` (LLM link ranking) |
| `extract-relevant` | Only when `--path` is a URL | Always — `--context` is required |
| `prompt` | Never | Always — a prompt source is required |
| `setup` | Never | Never |

See [VISION.md](VISION.md) for what the tool is for and what it is not.

## Limits

- `fetch` uses the fallback ladder only when a tier is configured (`--via`, `FETCH_PROXY_URL`, `FETCH_FLARESOLVERR_URL`): with neither set there is no proxy or browser tier, so a page behind a JavaScript or Cloudflare challenge fails with the reason instead of returning the challenge page.
- `--format` takes `raw` (the default, the body as received) or `markdown` (the main content of an HTML page as Markdown, no model); `text` is rejected (exit 2). `--format markdown` needs an HTML page with main content: a page that is not HTML, or one with no main content (such as a login wall or a page built by JavaScript), exits 1 with the reason instead of printing an empty body.
- A response body larger than the size cap (`FETCH_MAX_BYTES`, default 16 MiB) is an error, not a truncated page.
- The model reads a bounded input: `extract-relevant` reads each input in chunks that each fit one 30,000-byte prompt with its context header, and `--max-chunks` (default 8) bounds how many chunks of each input are sent — one model call per chunk, counted in `model_calls`. Content past the bound is not read; the result carries a `truncated` note and a `help[]` step naming a raised `--max-chunks`. `extract-links --context` ranks only the first 100 links in a prompt cut at 25,000 bytes, also with a `truncated` note. These are input limits on what the model reads, not output truncation; the model commands have no `--full`.
- A successful `fetch` prints a TOON envelope: `bytes` (the whole-body size), `truncated`, and the body's first 4096 bytes, cut on a character boundary. Under `--format markdown`, `body` is the page's main content as Markdown; `bytes` and `truncated` describe the Markdown, `source_bytes` is the fetched HTML's size, and `title` and `byline` come from the page. `--head N` sets the cut, `--full` prints the whole body, `--plain` prints body bytes alone (a cut puts a one-line size hint on stderr; with `--output` it prints the `Saved <n> bytes ...` line instead), `--json` prints the same capped document as JSON, `--fields` selects envelope fields, and `--output <file>` saves the whole body to a file. A body that is not UTF-8 text (an image, a PDF) is never printed: `body` is empty, `truncated` is true, and `help[]` points to `--output`. A failed `fetch` prints its error on stdout in the active format, so `fetch URL > file` can hold an error document after a failure — check the exit status.
- `help[]` next steps appear by default (TOON) on the home view, on `fetch` when the body is cut or not text and on a failed fetch, on `setup`, and on `extract-links`, `extract-relevant` and `prompt` results and errors; `--json` output carries no `help[]` and `--plain` is prose.
- `prompt` spends money on every run unless it answers from the cache: one model request per attempt, retried attempts included, counted in `model_calls` and `bytes_sent`. The cache lives under the user cache directory, never the repo, and a batch run writes its answers to `--output-dir`, never beside the input files.
- An `extract-relevant` directory run skips dotfiles and dot directories (`.env`, `.npmrc`, `.aws/`), `*.env` files, and files named like credentials — `credentials*`, `secret*`, `*token*`, `*.key`, `*.pem`, and service-account files (`*service-account*`, `*service_account*`, `*serviceaccount*`), case ignored — so secrets are not sent to a model; name one as `--path` to read it. `prompt` batch wildcards and globs skip the same names the same way, each skip a `skipped` row with the reason (a file named explicitly in `--files` is still read). `--path` has no default. It reads only regular files whose real path is inside `--path`: a symlink out of it, a FIFO or a device is skipped. A hard link inside `--path` to a file outside it is read: it is the same file under a second name, and no path check can detect it. A FIFO or device named as `--path` is an error, and so is one named by `-o`. The rules go by file name: every other file's contents are sent as they are (a token pasted into `notes.txt` is sent), and `.gitignore` is not read. The result counts every skipped file by reason in `skipped`.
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
