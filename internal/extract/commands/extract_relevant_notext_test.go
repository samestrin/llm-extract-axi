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
