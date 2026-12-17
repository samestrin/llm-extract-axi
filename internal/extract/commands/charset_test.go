package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	goaxi "github.com/samestrin/go-axi"
)

const charsetWant = "Café あ €"

// charsetPage builds an article whose title and link contain non-ASCII text.
// Numeric references keep characters that an encoding cannot represent out of
// the encoded bytes while leaving the same text for the HTML parser to read.
func charsetPage(label string, meta string) []byte {
	page := `<html><head>` + meta + `<title>` + charsetWant + `</title></head><body><article><h1>` + charsetWant + `</h1><p>` + strings.Repeat("A full paragraph gives the article enough readable prose for extraction. ", 4) + `</p><p><a href="/next">` + charsetWant + ` link</a></p></article></body></html>`
	if label == "utf-8" {
		return []byte(page)
	}
	page = strings.ReplaceAll(page, "あ", "&#12354;")
	page = strings.ReplaceAll(page, "€", "&#8364;")
	switch label {
	case "iso-8859-1":
		page = strings.ReplaceAll(page, "é", "\xe9")
	case "windows-1252":
		page = strings.ReplaceAll(page, "é", "\xe9")
		page = strings.ReplaceAll(page, "&#8364;", "\x80")
	case "shift_jis":
		page = strings.ReplaceAll(page, "é", "&#233;")
		page = strings.ReplaceAll(page, "&#12354;", "\x82\xa0")
	}
	return []byte(page)
}

func runCharsetCommand(t *testing.T, command, url string, jsonOutput bool, extraArgs ...string) (int, string) {
	t.Helper()
	var args []string
	switch command {
	case "fetch":
		args = []string{"fetch", url, "--format", "markdown"}
	case "extract-links":
		args = []string{"extract-links", "--url", url}
	case "extract-relevant":
		pointExtractRelevantAt(t, fakeLLM(t, func(prompt string) string { return prompt }))
		args = []string{"extract-relevant", "--path", url, "--context", "café"}
	default:
		t.Fatalf("unknown command %q", command)
	}
	args = append(args, extraArgs...)
	if jsonOutput {
		args = append(args, "--json")
	}
	code, out, stderr := runCLI(t, args...)
	if stderr != "" {
		t.Errorf("%s wrote stderr: %q", command, stderr)
	}
	return code, out
}

func assertCharsetText(t *testing.T, command, out string) {
	t.Helper()
	if !utf8.ValidString(out) {
		t.Fatalf("%s output is not UTF-8: %q", command, out)
	}
	switch command {
	case "fetch":
		var got FetchResult
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("fetch output is not JSON: %v\n%s", err, out)
		}
		if got.Title == nil || *got.Title != charsetWant {
			t.Errorf("title = %v, want %q", got.Title, charsetWant)
		}
		if got.Body == nil || !strings.Contains(*got.Body, charsetWant+" link") {
			t.Errorf("Markdown does not contain the decoded link text: %v", got.Body)
		}
	case "extract-links":
		var got ExtractLinksResult
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("extract-links output is not JSON: %v\n%s", err, out)
		}
		for _, link := range got.Links {
			if link.Text == charsetWant+" link" {
				return
			}
		}
		t.Errorf("no link has the decoded text %q: %+v", charsetWant+" link", got.Links)
	case "extract-relevant":
		got := decodeExtractResult(t, out)
		text := strings.Join(got.ExtractedParts, "\n")
		if strings.Contains(text, "<html>") {
			if !strings.Contains(text, "<title>Café") || !strings.Contains(text, "link</a>") {
				t.Errorf("raw HTML model input does not contain the decoded title and link text: %q", text)
			}
		} else if !strings.Contains(text, charsetWant) || !strings.Contains(text, charsetWant+" link") {
			t.Errorf("model input does not contain the decoded title and link text: %q", text)
		}
	}
}

// Defends Epic 38 AC1: all three URL readers use the declared encoding, with a
// first-1024-byte meta fallback and no conversion when nothing is declared.
func TestURLCommandsDecodeDeclaredCharsets(t *testing.T) {
	cases := []struct {
		name        string
		label       string
		contentType string
		meta        string
	}{
		{name: "iso-8859-1 header", label: "iso-8859-1", contentType: "text/html; charset=iso-8859-1"},
		{name: "windows-1252 header", label: "windows-1252", contentType: "text/html; charset=windows-1252"},
		{name: "shift_jis header", label: "shift_jis", contentType: "text/html; charset=shift_jis"},
		{name: "meta charset without header", label: "windows-1252", meta: `<meta charset="windows-1252">`},
		{name: "meta http-equiv without header", label: "iso-8859-1", meta: `<meta http-equiv="Content-Type" content="text/html; charset=iso-8859-1">`},
		{name: "http-equiv without charset before meta", label: "windows-1252", meta: `<meta http-equiv="Content-Type" content="text/html"><meta charset="windows-1252">`},
		{name: "header overrides unknown meta", label: "iso-8859-1", contentType: "text/html; charset=iso-8859-1", meta: `<meta charset="x-not-a-charset">`},
		{name: "UTF-8 without declaration", label: "utf-8"},
	}
	for _, tc := range cases {
		for _, command := range []string{"fetch", "extract-links", "extract-relevant"} {
			t.Run(tc.name+"/"+command, func(t *testing.T) {
				t.Setenv("FETCH_MAX_RETRIES", "0")
				t.Setenv("FETCH_PROXY_URL", "")
				t.Setenv("FETCH_FLARESOLVERR_URL", "")
				page := serveMarkdownPage(t, tc.contentType, charsetPage(tc.label, tc.meta))
				code, out := runCharsetCommand(t, command, page.url, true)
				if code != 0 {
					t.Fatalf("exit %d, want 0:\n%s", code, out)
				}
				assertCharsetText(t, command, out)
			})
		}
	}
}

// Defends article mode's second read of the page: JSON-LD is parsed from the
// same decoded UTF-8 bytes as the visible article, without another sniff.
func TestFetchArticleReadsDecodedJSONLD(t *testing.T) {
	head := `<meta charset="iso-8859-1"><script type="application/ld+json">{"@type":"Article","headline":"Café metadata","articleBody":"Metadata café body."}</script>`
	page := serveMarkdownPage(t, "text/html; charset=iso-8859-1", charsetPage("iso-8859-1", head))
	code, out, _ := runCLI(t, "fetch", page.url, "--format", "article", "--metadata-body", "--json")
	if code != 0 {
		t.Fatalf("exit %d, want 0:\n%s", code, out)
	}
	var got FetchResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	if got.Title == nil || *got.Title != "Café metadata" || got.Body == nil || *got.Body != "Metadata café body." {
		t.Errorf("decoded metadata is missing: %+v", got)
	}
}

// Defends the FlareSolverr boundary: its response string is already UTF-8, so
// a legacy meta label is checked but the rendered bytes are never decoded twice.
func TestURLCommandsDoNotConvertFlareSolverrBodyAgain(t *testing.T) {
	body := charsetPage("utf-8", `<meta charset="iso-8859-1">`)
	flare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"solution": map[string]any{
				"url": "https://target.invalid/", "status": 200, "response": string(body),
			},
		})
	}))
	t.Cleanup(flare.Close)
	for _, command := range []string{"fetch", "extract-links", "extract-relevant"} {
		t.Run(command, func(t *testing.T) {
			t.Setenv("FETCH_FLARESOLVERR_URL", flare.URL)
			t.Setenv("FETCH_PROXY_URL", "")
			t.Setenv("FETCH_MAX_RETRIES", "0")
			code, out := runCharsetCommand(t, command, "https://target.invalid/", true, "--via", "flaresolverr")
			if code != 0 {
				t.Fatalf("exit %d, want 0:\n%s", code, out)
			}
			assertCharsetText(t, command, out)
		})
	}
}

func unknownCharsetMessage(t *testing.T, command, out string) (string, []string) {
	t.Helper()
	value, err := goaxi.Decode(strings.NewReader(out))
	if err != nil {
		t.Fatalf("error output is not TOON: %v\n%s", err, out)
	}
	doc, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("error output is not an object: %#v", value)
	}
	key := "error"
	if command == "fetch" {
		key = "message"
	}
	message, _ := doc[key].(string)
	return message, strs(t, doc, "help")
}

// Defends Epic 38 AC2: an unknown label is an exit-1 refusal naming its label,
// declaration site and tier, with a recovery step, and never a UTF-8 guess or
// a paid extract-relevant model call.
func TestURLCommandsRefuseUnknownDeclaredCharset(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		meta        string
		where       string
	}{
		{name: "header", contentType: "text/html; charset=x-not-a-charset", where: "Content-Type"},
		{name: "meta", meta: `<meta charset="x-not-a-charset">`, where: "<meta>"},
	}
	for _, tc := range cases {
		for _, command := range []string{"fetch", "extract-links", "extract-relevant"} {
			t.Run(tc.name+"/"+command, func(t *testing.T) {
				t.Setenv("FETCH_MAX_RETRIES", "0")
				t.Setenv("FETCH_PROXY_URL", "")
				t.Setenv("FETCH_FLARESOLVERR_URL", "")
				page := serveMarkdownPage(t, tc.contentType, charsetPage("utf-8", tc.meta))
				var modelCalls atomic.Int64
				if command == "extract-relevant" {
					pointExtractRelevantAt(t, fakeLLM(t, func(string) string {
						modelCalls.Add(1)
						return "must not be called"
					}))
				}
				var args []string
				switch command {
				case "fetch":
					args = []string{"fetch", page.url, "--format", "markdown"}
				case "extract-links":
					args = []string{"extract-links", "--url", page.url}
				case "extract-relevant":
					args = []string{"extract-relevant", "--path", page.url, "--context", "café"}
				}
				code, out, stderr := runCLI(t, args...)
				if code != 1 || stderr != "" {
					t.Fatalf("exit %d, stderr %q; want exit 1 and empty stderr:\n%s", code, stderr, out)
				}
				message, help := unknownCharsetMessage(t, command, out)
				for _, want := range []string{"x-not-a-charset", tc.where, "direct"} {
					if !strings.Contains(message, want) {
						t.Errorf("message %q does not name %q", message, want)
					}
				}
				if !contains(help, "Save the body as received: llm-extract fetch <url> --output <file>") {
					t.Errorf("help = %q, want the fetch --output recovery step", help)
				}
				if modelCalls.Load() != 0 {
					t.Errorf("unknown charset reached the model %d time(s)", modelCalls.Load())
				}
			})
		}
	}
}

// Defends the refusal order for binary bodies: a PDF's charset declaration is
// irrelevant, so all three URL readers reach their usual not-HTML or not-text
// error instead of misreporting an unknown charset.
func TestURLCommandsRefuseNonTextBeforeCharsetLookup(t *testing.T) {
	declarations := []struct {
		name        string
		contentType string
		body        string
	}{
		{name: "header", contentType: "application/pdf; charset=foo", body: "%PDF-1.7\n"},
		{name: "meta", contentType: "application/pdf", body: "%PDF-1.7\n<meta charset=\"foo\">"},
	}
	for _, declaration := range declarations {
		for _, command := range []string{"fetch", "extract-links", "extract-relevant"} {
			t.Run(declaration.name+"/"+command, func(t *testing.T) {
				t.Setenv("FETCH_MAX_RETRIES", "0")
				t.Setenv("FETCH_PROXY_URL", "")
				t.Setenv("FETCH_FLARESOLVERR_URL", "")
				page := serveMarkdownPage(t, declaration.contentType, []byte(declaration.body))
				var modelCalls atomic.Int64
				var args []string
				switch command {
				case "fetch":
					args = []string{"fetch", page.url, "--format", "markdown"}
				case "extract-links":
					args = []string{"extract-links", "--url", page.url}
				case "extract-relevant":
					pointExtractRelevantAt(t, fakeLLM(t, func(string) string {
						modelCalls.Add(1)
						return "must not be called"
					}))
					args = []string{"extract-relevant", "--path", page.url, "--context", "text"}
				}
				code, out, stderr := runCLI(t, args...)
				if code != 1 || stderr != "" {
					t.Fatalf("exit %d, stderr %q; want exit 1 and empty stderr:\n%s", code, stderr, out)
				}
				message, _ := unknownCharsetMessage(t, command, out)
				wantRefusal := errNotHTML.Error()
				if command == "extract-links" {
					wantRefusal = errNotHTMLLinks.Error()
				}
				if command == "extract-relevant" {
					wantRefusal = errNotTextBody.Error()
				}
				if !strings.Contains(message, wantRefusal) || !strings.Contains(message, declaration.contentType) {
					t.Errorf("message = %q, want the %s refusal naming %q", message, wantRefusal, declaration.contentType)
				}
				if strings.Contains(message, "unknown charset") {
					t.Errorf("binary body was misreported as a charset error: %q", message)
				}
				if modelCalls.Load() != 0 {
					t.Errorf("refused PDF reached the model %d time(s)", modelCalls.Load())
				}
			})
		}
	}
}

// Defends the unknown-label rule on an already-rendered body too: skipping
// conversion for FlareSolverr must not skip validation of its declaration.
func TestFlareSolverrUnknownCharsetIsAnError(t *testing.T) {
	body := charsetPage("utf-8", `<meta charset="x-not-a-charset">`)
	flare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"solution": map[string]any{
				"url": "https://target.invalid/", "status": 200, "response": string(body),
			},
		})
	}))
	t.Cleanup(flare.Close)
	t.Setenv("FETCH_MAX_RETRIES", "0")
	code, out, _ := runCLI(t, "fetch", "https://target.invalid/", "--format", "markdown", "--via", "flaresolverr", "--flaresolverr", flare.URL)
	if code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out)
	}
	message, help := unknownCharsetMessage(t, "fetch", out)
	for _, want := range []string{"x-not-a-charset", "<meta>", "flaresolverr"} {
		if !strings.Contains(message, want) {
			t.Errorf("message %q does not name %q", message, want)
		}
	}
	if !contains(help, "Save the body as received: llm-extract fetch <url> --output <file>") {
		t.Errorf("help = %q, want the fetch --output recovery step", help)
	}
}

// Defends the prescan bound: a meta declaration beyond the first 1024 bytes is
// not allowed to control conversion, so this UTF-8 page stays unchanged.
func TestCharsetMetaAfterPrescanIsIgnored(t *testing.T) {
	padding := strings.Repeat(" ", 1024)
	page := []byte(`<html><head>` + padding + `<meta charset="x-not-a-charset"><title>Café</title></head><body><article><p>` + strings.Repeat("Readable article prose. ", 20) + `</p></article></body></html>`)
	if !utf8.Valid(page) {
		t.Fatal("test page is not UTF-8")
	}
	served := serveMarkdownPage(t, "", page)
	code, out := runCharsetCommand(t, "fetch", served.url, true)
	if code != 0 || !strings.Contains(out, "Café") {
		t.Errorf("meta beyond byte 1024 affected the read: exit %d\n%s", code, out)
	}
}
