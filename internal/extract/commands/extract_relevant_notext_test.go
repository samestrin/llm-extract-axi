package commands

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	goaxi "github.com/samestrin/go-axi"
)

// Defends against paying a model to read nothing: a page whose HTML holds no
// readable text (a JavaScript shell) was converted to "" or to the bare
// "# <title>" line and sent to the model as a successful read. It must be an
// error that names the reason and the browser fix, with no model call, and
// still say which tier served the page.
func TestExtractRelevantURLWithNoTextIsAnError(t *testing.T) {
	pages := []struct {
		name, html, title string
	}{
		{"script only", `<html><head><script>window.app()</script></head><body><script src="/app.js"></script></body></html>`, ""},
		{"title over an empty root", `<html><head><title>App</title></head><body><div id=root></div></body></html>`, "App"},
		{"whitespace body", "<html><body><p>  \n\t </p></body></html>", ""},
		// A title over two lines once left its second line looking like text.
		{"title over two lines", "<html><head><title>My\n  App</title></head><body><div id=root></div></body></html>", "My App"},
	}
	for _, p := range pages {
		t.Run(p.name, func(t *testing.T) {
			page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = fmt.Fprint(w, p.html)
			}))
			t.Cleanup(page.Close)
			rec := newMapRecorder(t, func(string) (string, int) { return "a part", http.StatusOK })

			code, out, _ := runCLI(t, "extract-relevant", "--path", page.URL, "--context", "c", "--json")
			if code != 1 {
				t.Errorf("exit %d, want 1:\n%s", code, out)
			}
			got := decodeExtractResult(t, out)
			if !strings.Contains(got.Error, "no readable text") || !strings.Contains(got.Error, "browser") {
				t.Errorf("error = %q, want the reason and the browser fix", got.Error)
			}
			if p.title != "" && !strings.Contains(got.Error, p.title) {
				t.Errorf("error = %q, want it to keep the title %q", got.Error, p.title)
			}
			if got.Tier == "" {
				t.Error("the read succeeded but the tier field is empty")
			}
			if n := rec.calls.Load(); n != 0 {
				t.Errorf("%d model calls for a page with no text", n)
			}

			withAXI(t)
			_, out, _ = runCLI(t, "extract-relevant", "--path", page.URL, "--context", "c")
			toon, err := goaxi.Decode(strings.NewReader(out))
			if err != nil {
				t.Fatalf("not TOON: %v\n%s", err, out)
			}
			help, _ := toon.(map[string]any)["help"].([]any)
			if !strings.Contains(fmt.Sprint(help...), "browser tool") {
				t.Errorf("help[] has no browser step: %v", help)
			}
			if n := rec.calls.Load(); n != 0 {
				t.Errorf("%d model calls under --axi for a page with no text", n)
			}
		})
	}
}

// Defends against the check refusing a real page: text after the title, a
// heading with no title, a heading that repeats the title, and text only in
// bare <div>s under a title are all readable; a page that converts to
// nothing, whitespace or a lone title line is not.
func TestCheckReadableTextBothWays(t *testing.T) {
	readable := []string{
		`<html><head><title>Docs</title></head><body><p>install with brew</p></body></html>`,
		`<html><body><h1>Hello</h1></body></html>`,
		`<html><head><title>T</title></head><body><h1>T</h1></body></html>`,
		`<html><head><title>Docs</title></head><body><div>text in a bare div</div></body></html>`,
		`<html><body><div>text in a bare div</div></body></html>`,
		`<html><body><p>#</p></body></html>`,
	}
	for _, html := range readable {
		text, title, err := htmlToText(strings.NewReader(html))
		if err != nil {
			t.Fatal(err)
		}
		if err := checkReadableText(text, title); err != nil {
			t.Errorf("%s: refused as %v (text %q)", html, err, text)
		}
	}
	empty := []string{
		`<html><body></body></html>`,
		`<html><head><title> </title></head><body><p> </p></body></html>`,
		`<html><head><title>App</title></head><body><div id=root></div></body></html>`,
		`<html><head><title>App</title><script>x()</script></head><body><noscript>Enable JavaScript</noscript></body></html>`,
	}
	for _, html := range empty {
		text, title, err := htmlToText(strings.NewReader(html))
		if err != nil {
			t.Fatal(err)
		}
		if err := checkReadableText(text, title); !errors.Is(err, errNoReadableText) {
			t.Errorf("%s: err = %v, want errNoReadableText (text %q)", html, err, text)
		}
	}
}

// serveBody serves body under contentType, for a URL read of a non-HTML page.
func serveBody(t *testing.T, contentType string, body []byte) string {
	t.Helper()
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write(body)
	}))
	t.Cleanup(page.Close)
	return page.URL
}

// Defends against paying a model to read bytes that are not text: a PDF, an
// image or a text/plain body that is not valid UTF-8 was read "as-is" and
// sent to the model. It must be an error naming the content type, with no
// model call and the tier still set.
func TestExtractRelevantURLWithNonTextBodyIsAnError(t *testing.T) {
	bodies := []struct {
		contentType string
		body        []byte
	}{
		{"application/pdf", []byte("%PDF-1.7\n%\xe2\xe3\xcf\xd3\nreadable words inside")},
		{"image/png", []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")},
		{"text/plain; charset=utf-8", []byte("half a rune \xff\xfe here")},
	}
	for _, b := range bodies {
		t.Run(b.contentType, func(t *testing.T) {
			url := serveBody(t, b.contentType, b.body)
			rec := newMapRecorder(t, func(string) (string, int) { return "a part", http.StatusOK })

			code, out, _ := runCLI(t, "extract-relevant", "--path", url, "--context", "c", "--json")
			if code != 1 {
				t.Errorf("exit %d, want 1:\n%s", code, out)
			}
			got := decodeExtractResult(t, out)
			if !strings.Contains(got.Error, "not text") || !strings.Contains(got.Error, fmt.Sprintf("%q", b.contentType)) {
				t.Errorf("error = %q, want it to say not text and name %q", got.Error, b.contentType)
			}
			if got.Tier == "" {
				t.Error("the read succeeded but the tier field is empty")
			}
			if n := rec.calls.Load(); n != 0 {
				t.Errorf("%d model calls for a %s body", n, b.contentType)
			}
		})
	}
}

// Defends against an empty text body reading as success: a zero-byte
// text/plain, JSON or Markdown page was reported as a successful read, and a
// whitespace-only one was sent to the model. Both must be the empty-body
// error, naming the content type, with no model call; a body with text still
// reaches the model.
func TestExtractRelevantURLWithEmptyTextBodyIsAnError(t *testing.T) {
	for _, ct := range []string{"text/plain", "application/json", "text/markdown"} {
		for _, body := range []string{"", " \n\t\r\n "} {
			t.Run(fmt.Sprintf("%s %q", ct, body), func(t *testing.T) {
				url := serveBody(t, ct, []byte(body))
				rec := newMapRecorder(t, func(string) (string, int) { return "a part", http.StatusOK })

				code, out, _ := runCLI(t, "extract-relevant", "--path", url, "--context", "c", "--json")
				if code != 1 {
					t.Errorf("exit %d, want 1:\n%s", code, out)
				}
				got := decodeExtractResult(t, out)
				if !strings.Contains(got.Error, "returned no content") || !strings.Contains(got.Error, fmt.Sprintf("%q", ct)) {
					t.Errorf("error = %q, want the empty-body reason and %q", got.Error, ct)
				}
				if got.Tier == "" {
					t.Error("the read succeeded but the tier field is empty")
				}
				if n := rec.calls.Load(); n != 0 {
					t.Errorf("%d model calls for an empty %s body", n, ct)
				}
			})
		}
		t.Run(ct+" with text", func(t *testing.T) {
			url := serveBody(t, ct, []byte(`{"install": "brew install llm-extract"}`))
			rec := newMapRecorder(t, func(string) (string, int) { return "a part", http.StatusOK })

			code, out, _ := runCLI(t, "extract-relevant", "--path", url, "--context", "c", "--json")
			if code != 0 {
				t.Errorf("exit %d, want 0:\n%s", code, out)
			}
			if got := decodeExtractResult(t, out); got.Error != "" {
				t.Errorf("error = %q for a body with text", got.Error)
			}
			if n := rec.calls.Load(); n == 0 {
				t.Errorf("no model call for a %s body with text", ct)
			}
		})
	}
}

// Defends against browser advice for an empty API body: an empty JSON or
// whitespace-only text/plain body was refused with the JavaScript-shell
// reason and a browser step, though the server sent nothing and no browser
// changes that. Those two get their own reason and a check-the-URL step; the
// two HTML pages keep the browser reason and step. None reaches the model.
func TestExtractRelevantEmptyBodyIsNotABrowserProblem(t *testing.T) {
	cases := []struct {
		name, contentType, body string
		wantErr, notErr         []string
		wantHelp, notHelp       string
	}{
		{"empty json", "application/json", "",
			[]string{"returned no content", `"application/json"`}, []string{"browser", "JavaScript", "readable text"},
			"llm-extract fetch <url>", "browser"},
		{"whitespace text/plain", "text/plain", " \n\t\r\n ",
			[]string{"returned no content", `"text/plain"`}, []string{"browser", "JavaScript", "readable text"},
			"llm-extract fetch <url>", "browser"},
		{"empty html", "text/html; charset=utf-8", "<html><body></body></html>",
			[]string{"no readable text", "browser tool"}, []string{"returned no content"},
			"Open the page with a browser tool", "llm-extract fetch"},
		{"js shell html", "text/html; charset=utf-8", `<html><head><title>App</title><script src="/app.js"></script></head><body><div id=root></div></body></html>`,
			[]string{"no readable text", "browser tool", `"App"`}, []string{"returned no content"},
			"Open the page with a browser tool", "llm-extract fetch"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			url := serveBody(t, c.contentType, []byte(c.body))
			rec := newMapRecorder(t, func(string) (string, int) { return "a part", http.StatusOK })

			code, out, _ := runCLI(t, "extract-relevant", "--path", url, "--context", "c", "--json")
			if code != 1 {
				t.Errorf("exit %d, want 1:\n%s", code, out)
			}
			got := decodeExtractResult(t, out)
			for _, w := range c.wantErr {
				if !strings.Contains(got.Error, w) {
					t.Errorf("error = %q, want %q in it", got.Error, w)
				}
			}
			for _, n := range c.notErr {
				if strings.Contains(got.Error, n) {
					t.Errorf("error = %q, want no %q in it", got.Error, n)
				}
			}

			withAXI(t)
			code, out, _ = runCLI(t, "extract-relevant", "--path", url, "--context", "c")
			if code != 1 {
				t.Errorf("--axi exit %d, want 1:\n%s", code, out)
			}
			toon, err := goaxi.Decode(strings.NewReader(out))
			if err != nil {
				t.Fatalf("not TOON: %v\n%s", err, out)
			}
			help, _ := toon.(map[string]any)["help"].([]any)
			steps := fmt.Sprint(help...)
			if !strings.Contains(steps, c.wantHelp) {
				t.Errorf("help[] = %v, want a step with %q", help, c.wantHelp)
			}
			if strings.Contains(steps, c.notHelp) {
				t.Errorf("help[] = %v, want no %q", help, c.notHelp)
			}
			if n := rec.calls.Load(); n != 0 {
				t.Errorf("%d model calls for a %s body that was refused", n, c.name)
			}
		})
	}
}

// emptyBodyForm is one output form of extract-relevant for the empty-body
// error: its flags, how to decode it, the key the error sits under, and
// whether help[] belongs in it.
type emptyBodyForm struct {
	name     string
	args     []string
	axi      bool
	asJSON   bool
	plain    bool
	errKey   string
	wantHelp bool
}

var emptyBodyForms = []emptyBodyForm{
	{name: "toon", errKey: "error", wantHelp: true},
	{name: "axi", axi: true, errKey: "error", wantHelp: true},
	{name: "toon-min", args: []string{"--min"}, errKey: "e", wantHelp: true},
	{name: "json", args: []string{"--json"}, asJSON: true, errKey: "error"},
	{name: "json-min", args: []string{"--json", "--min"}, asJSON: true, errKey: "e"},
	{name: "plain", args: []string{"--plain"}, plain: true},
}

// Defends Epic 36 T2: the empty-body error reaches every output form. TOON
// and --min carry it with the check-the-URL help[] step; --json carries it
// with no help[]; --plain prints it as the ERROR line with no step; and every
// structured form keeps the tier that served the failed read (plan 33). A
// form that dropped the message, the tier or the step, or leaked the browser
// advice back in, would pass T1's --json-and-TOON test unnoticed. --plain
// carries no tier for any result, so it is checked for the message alone.
func TestExtractRelevantEmptyBodyEveryOutputForm(t *testing.T) {
	t.Setenv("FETCH_PROXY_URL", "")
	t.Setenv("FETCH_FLARESOLVERR_URL", "")
	bodies := []struct{ contentType, body string }{
		{"application/json", ""},
		{"text/plain", " \n\t\r\n "},
	}
	for _, b := range bodies {
		for _, f := range emptyBodyForms {
			t.Run(b.contentType+"/"+f.name, func(t *testing.T) {
				url := serveBody(t, b.contentType, []byte(b.body))
				rec := newMapRecorder(t, func(string) (string, int) { return "a part", http.StatusOK })
				if f.axi {
					withAXI(t)
				}
				wantErr := fmt.Sprintf("the server returned no content (content type: %q)", b.contentType)

				args := append([]string{"extract-relevant", "--path", url, "--context", "c"}, f.args...)
				code, out, errOut := runCLI(t, args...)
				if code != 1 {
					t.Errorf("exit %d, want 1: out=%s err=%s", code, out, errOut)
				}
				if n := rec.calls.Load(); n != 0 {
					t.Errorf("%d model calls for an empty body", n)
				}
				if strings.Contains(out, "browser") || strings.Contains(out, "JavaScript") {
					t.Errorf("an empty body still gets browser advice:\n%s", out)
				}
				if f.plain {
					if out != "ERROR: "+wantErr+"\n" {
						t.Errorf("--plain = %q, want only the ERROR line", out)
					}
					return
				}
				doc := schemaDoc(t, out, f.asJSON)
				if got := doc[f.errKey]; got != wantErr {
					t.Errorf("%s = %v, want %q\n%s", f.errKey, got, wantErr, out)
				}
				if got := doc["tier"]; got != "direct" {
					t.Errorf("tier = %v, want direct on the failed read\n%s", got, out)
				}
				h, hasHelp := doc["help"].([]any)
				if !f.wantHelp {
					if _, ok := doc["help"]; ok {
						t.Errorf("--json carries help[]: %s", out)
					}
					return
				}
				if !hasHelp || len(h) == 0 {
					t.Fatalf("help = %v, want the check-the-URL step\n%s", doc["help"], out)
				}
				if step, _ := h[0].(string); !strings.Contains(step, "Check the URL") || !strings.Contains(step, "llm-extract fetch <url>") {
					t.Errorf("help[0] = %q, want the check-the-URL step naming llm-extract fetch <url>", step)
				}
			})
		}
	}
}
