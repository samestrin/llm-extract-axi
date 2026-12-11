package commands

import (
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
