package commands

import (
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

type tierOutputFormat struct {
	name    string
	args    []string
	asJSON  bool
	minimal bool
}

var tierOutputFormats = []tierOutputFormat{
	{name: "toon"},
	{name: "json", args: []string{"--json"}, asJSON: true},
	{name: "min", args: []string{"--min"}, minimal: true},
	{name: "json-min", args: []string{"--json", "--min"}, asJSON: true, minimal: true},
}

// Defends reporting the tier that actually served a URL: after direct is
// blocked and the proxy answers, every structured encoding names proxy beside
// the URL, including the field-by-field minimal results.
func TestExtractCommandsReportProxyTierInStructuredFormats(t *testing.T) {
	for _, command := range []string{"extract-relevant", "extract-links"} {
		for _, format := range tierOutputFormats {
			t.Run(command+"/"+format.name, func(t *testing.T) {
				var directHits, proxyHits atomic.Int32
				direct := countingRemoteServer(t, &directHits, http.StatusForbidden, "blocked")
				proxy := countingRemoteServer(t, &proxyHits, http.StatusOK, remoteTestPage)
				t.Setenv("FETCH_PROXY_URL", proxy.URL)
				t.Setenv("FETCH_FLARESOLVERR_URL", "")
				t.Setenv("FETCH_MAX_RETRIES", "0")
				pointExtractRelevantAt(t, fakeLLM(t, func(string) string { return "kept" }))

				args := []string{command}
				if command == "extract-relevant" {
					args = append(args, "--path", direct.URL, "--context", "installation")
				} else {
					args = append(args, "--url", direct.URL)
				}
				args = append(args, format.args...)
				code, out, stderr := runCLI(t, args...)
				if code != 0 {
					t.Fatalf("exit %d, want 0; stdout=%q stderr=%q", code, out, stderr)
				}
				doc := schemaDoc(t, out, format.asJSON)
				if got := doc["tier"]; got != "proxy" {
					t.Errorf("tier = %v, want proxy; payload=%s", got, out)
				}
				urlKey := "url"
				if format.minimal {
					urlKey = "u"
				}
				if got := doc[urlKey]; got != direct.URL {
					t.Errorf("%s = %v, want %s", urlKey, got, direct.URL)
				}
				if directHits.Load() == 0 || proxyHits.Load() != 1 {
					t.Errorf("direct hits = %d, proxy hits = %d; want a blocked direct attempt and one proxy response", directHits.Load(), proxyHits.Load())
				}
			})
		}
	}
}

// Defends tier reporting on a partial result: the page was fetched before the
// model failed, so both commands still name the direct tier beside the error.
func TestExtractCommandsKeepTierAfterModelFailure(t *testing.T) {
	for _, command := range []string{"extract-relevant", "extract-links"} {
		for _, format := range tierOutputFormats {
			t.Run(command+"/"+format.name, func(t *testing.T) {
				t.Setenv("FETCH_PROXY_URL", "")
				t.Setenv("FETCH_FLARESOLVERR_URL", "")
				page := remotePageServer(t, http.StatusOK, remoteTestPage)
				failingLLM(t, http.StatusInternalServerError)

				args := []string{command, "--context", "installation"}
				if command == "extract-relevant" {
					args = append(args, "--path", page.URL)
				} else {
					args = append(args, "--url", page.URL)
				}
				args = append(args, format.args...)
				code, out, _ := runCLI(t, args...)
				if code == 0 {
					t.Fatalf("a model failure exited 0: %s", out)
				}
				doc := schemaDoc(t, out, format.asJSON)
				if got := doc["tier"]; got != "direct" {
					t.Errorf("tier = %v, want direct on the partial result; payload=%s", got, out)
				}
				errorKey := "error"
				if format.minimal {
					errorKey = "e"
				}
				if got := doc[errorKey]; got == "" || got == nil {
					t.Errorf("partial result has no model error under %q: %s", errorKey, out)
				}
			})
		}
	}
}

// Defends the local-input boundary: a file never went through a fetch tier, so
// no structured encoding invents one and --plain stays free of tier output.
func TestExtractRelevantLocalPathOmitsTier(t *testing.T) {
	formats := append([]tierOutputFormat{}, tierOutputFormats...)
	formats = append(formats, tierOutputFormat{name: "plain", args: []string{"--plain"}})
	for _, input := range []string{"file", "directory"} {
		for _, format := range formats {
			t.Run(input+"/"+format.name, func(t *testing.T) {
				pointExtractRelevantAt(t, fakeLLM(t, func(string) string { return "kept" }))
				path := writeTemp(t, "page.txt", "local body")
				if input == "directory" {
					path = filepath.Dir(path)
				}
				args := []string{"extract-relevant", "--path", path, "--context", "body"}
				args = append(args, format.args...)
				code, out, _ := runCLI(t, args...)
				if code != 0 {
					t.Fatalf("exit %d, want 0: %s", code, out)
				}
				if format.name == "plain" {
					if strings.Contains(out, "tier") {
						t.Errorf("--plain gained tier output: %s", out)
					}
					return
				}
				doc := schemaDoc(t, out, format.asJSON)
				if tier, ok := doc["tier"]; ok {
					t.Errorf("local result tier = %v, want the field omitted; payload=%s", tier, out)
				}
			})
		}
	}
}

// Defends the failed-fetch boundary: an attempted tier did not serve a page,
// so neither command reports one in its error result.
func TestExtractCommandsFailedFetchOmitsTier(t *testing.T) {
	for _, command := range []string{"extract-relevant", "extract-links"} {
		t.Run(command, func(t *testing.T) {
			t.Setenv("FETCH_PROXY_URL", "")
			t.Setenv("FETCH_FLARESOLVERR_URL", "")
			pointExtractRelevantAt(t, fakeLLM(t, func(string) string { return "unused" }))
			args := []string{command, "--json"}
			if command == "extract-relevant" {
				args = append(args, "--path", notFoundPage(t), "--context", "anything")
			} else {
				args = append(args, "--url", notFoundPage(t))
			}
			code, out, _ := runCLI(t, args...)
			if code == 0 {
				t.Fatalf("a failed fetch exited 0: %s", out)
			}
			doc := schemaDoc(t, out, true)
			if tier, ok := doc["tier"]; ok {
				t.Errorf("failed fetch tier = %v, want the field omitted; payload=%s", tier, out)
			}
		})
	}
}
